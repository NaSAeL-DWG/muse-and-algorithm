package node

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func formalInput(base string) FormalJobInput {
	return FormalJobInput{ActivityID: "activity-formal", Source: "AI", Prompt: "校园里的植物花园", FinalPrompt: "A botanical garden", ContentVersion: 1, Generation: ProviderConfig{Provider: "OPENAI", BaseURL: base, APIKeys: []string{"fixed-generation-key"}, Model: "real-image-model", Size: "1024x1024", TimeoutMS: 2000, MaxRetries: 0, AllowHTTP: true, ConfigVersion: 12}, Moderation: ModerationConfig{ProviderConfig: ProviderConfig{Provider: "OPENAI_COMPAT", BaseURL: base, APIKeys: []string{"fixed-review-key"}, Model: "real-vision-model", TimeoutMS: 1000, MaxRetries: 0, AllowHTTP: true, ConfigVersion: 23}, Enabled: true, APIStyle: "CHAT_COMPLETIONS", ResponseFormat: "JSON_SCHEMA", Policy: "校园公共活动规则", PolicyVersion: "salon-v2", StageTimeoutMS: 5000}}
}

func uploadFormalAsset(t *testing.T, s *Service, id, kind, activity string, raw []byte) RemoteAsset {
	t.Helper()
	request := httptest.NewRequest(http.MethodPut, "/internal/v1/assets/"+id+"/content?kind="+kind+"&activityId="+url.QueryEscape(activity), bytes.NewReader(raw))
	request.Header.Set("Authorization", "Bearer "+s.cfg.Token)
	response := httptest.NewRecorder()
	s.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusCreated && response.Code != http.StatusOK {
		t.Fatalf("素材上传失败: %d %s", response.Code, response.Body.String())
	}
	var asset RemoteAsset
	if err := json.Unmarshal(response.Body.Bytes(), &asset); err != nil {
		t.Fatal(err)
	}
	return asset
}

func TestFormalFixedProviderPoolReviewAndVersionedPoster(t *testing.T) {
	var generations, reviews atomic.Int32
	var denied atomic.Bool
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input map[string]any
		_ = json.NewDecoder(r.Body).Decode(&input)
		switch r.URL.Path {
		case "/images/generations":
			generations.Add(1)
			if r.Header.Get("Authorization") != "Bearer fixed-generation-key" || input["model"] != "real-image-model" || input["size"] != "1024x1024" {
				t.Error("生成未沿用固定配置")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]string{"b64_json": base64.StdEncoding.EncodeToString(tinyPNG())}}})
		case "/chat/completions":
			reviews.Add(1)
			if r.Header.Get("Authorization") != "Bearer fixed-review-key" || input["model"] != "real-vision-model" || input["response_format"].(map[string]any)["type"] != "json_schema" {
				t.Error("后审未沿用固定配置")
			}
			verdict, categories := "PASS", []string{}
			if denied.Load() {
				verdict, categories = "DENIED", []string{"other"}
			}
			content, _ := json.Marshal(map[string]any{"verdict": verdict, "categories": categories, "reason": "校园艺术检查结论"})
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]string{"content": string(content)}}}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer provider.Close()
	s := newTestService(t, posterConfig(t))
	s.generateOverride = func(context.Context, Snapshot, Request) ([]byte, error) {
		t.Error("正式请求被替换成模拟图")
		return nil, nil
	}
	objects := httptest.NewServer(s.ObjectHandler())
	defer objects.Close()
	s.cfg.Snapshot.ObjectPublicURL = objects.URL
	input := formalInput(provider.URL)
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/v1/jobs/formal-image", input), http.StatusAccepted)
	changed := input
	changed.Generation.Model = "changed-model"
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/v1/jobs/formal-image", changed), http.StatusConflict)
	s.cfg.Snapshot.GenerationMode = "mock"
	s.cfg.Snapshot.HuaweiKey = "changed-environment-key"
	s.Start(context.Background())
	job := awaitJob(t, s, "formal-image", func(job Job) bool { return job.Phase == "COMPLETED" })
	if job.AssetID != "formal-image" || job.Manifest == nil || len(job.Manifest.Objects) != 3 || job.Review == nil || job.Review.Verdict != "PASS" || job.Review.Attempts != 1 || len(job.Review.AttemptRecords) != 1 || job.Review.AttemptRecords[0].Verdict != "PASS" || generations.Load() != 1 {
		t.Fatalf("正式任务事实错误: %+v", job)
	}
	var requestRaw, encrypted []byte
	if err := s.store.db.QueryRow(`SELECT request_json,encrypted_config FROM jobs WHERE id='formal-image'`).Scan(&requestRaw, &encrypted); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(requestRaw, []byte("fixed-generation-key")) || bytes.Contains(encrypted, []byte("fixed-generation-key")) {
		t.Fatal("固定凭据以明文持久化")
	}
	pool := uploadFormalAsset(t, s, "pool-fixed", "POOL", "", tinyPNG())
	if pool.Status != "READY" || len(pool.Manifest.Objects) != 3 || pool.ActivityID != "" {
		t.Fatal("全局素材导入错误")
	}
	fallback := input
	fallback.Source = "FALLBACK"
	fallback.PoolAssetID = pool.ID
	fallback.Generation = ProviderConfig{}
	fallback.Moderation.Enabled = false
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/v1/jobs/formal-fallback", fallback), http.StatusAccepted)
	fallbackJob := awaitJob(t, s, "formal-fallback", func(job Job) bool { return job.Phase == "COMPLETED" })
	if fallbackJob.Manifest.Objects[0].SHA256 != pool.SHA256 || generations.Load() != 1 {
		t.Fatal("图库任务调用了生图或改变原图")
	}
	denied.Store(true)
	reviewInput := FormalReviewInput{AssetID: "formal-image", ContentVersion: 1, Moderation: input.Moderation}
	reviewInput.Moderation.Enabled = false
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/v1/reviews/review-fixed", reviewInput), http.StatusAccepted)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		review, err := s.store.getRemoteReview(context.Background(), "review-fixed")
		if err == nil && review.Result.Status == "COMPLETED" {
			if review.Result.Review.Verdict != "DENIED" {
				t.Fatal("显式复审未执行图片检查")
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/v1/reviews/review-fixed", reviewInput), http.StatusAccepted)
	stored, err := s.store.getRemoteReview(context.Background(), "review-fixed")
	if err != nil || stored.Result.Status != "COMPLETED" || reviews.Load() != 2 {
		t.Fatalf("复审幂等错误: %+v %v calls=%d", stored, err, reviews.Load())
	}
	after, _ := s.store.get(context.Background(), "formal-image")
	if !reflect.DeepEqual(job, after.Job) {
		t.Fatal("独立复审覆盖原任务事实")
	}
	posterInput := FormalPosterInput{AssetID: "formal-image", ContentVersion: 1, ActivityID: input.ActivityID, ActivityName: "校园数字艺术沙龙", Title: "植物与光", Nickname: "小缪斯", Inscription: "光穿过花园，算法保留想象。", Prompt: input.Prompt, CollectionNumber: "ART-001", Source: "AI", QRAssetID: pool.ID, QRVersion: "1"}
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/v1/posters/poster-formal-one", posterInput), http.StatusAccepted)
	poster := awaitPoster(t, s, "poster-formal-one", "READY")
	if poster.Object.Width != 1080 || poster.Object.Height < 1000 || poster.AssetID != "formal-image" {
		t.Fatalf("正式海报版式错误: %+v", poster)
	}
	changedPoster := posterInput
	changedPoster.QRVersion = "2"
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/v1/posters/poster-formal-one", changedPoster), http.StatusConflict)
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/v1/posters/poster-formal-two", changedPoster), http.StatusAccepted)
	awaitPoster(t, s, "poster-formal-two", "READY")
	w := requestHTTP(s, http.MethodPost, "/internal/v1/assets/formal-image/links", map[string]any{"variant": "original", "download": true, "filename": "校园作品.png"})
	requireStatus(t, w, http.StatusOK)
	var link PosterLinks
	_ = json.Unmarshal(w.Body.Bytes(), &link)
	response, err := http.Get(link.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if !strings.Contains(response.Header.Get("Content-Disposition"), "filename*") {
		t.Fatal("中文下载文件名未签名")
	}
	u, _ := url.Parse(link.URL)
	query := u.Query()
	query.Set("response-content-disposition", "inline")
	u.RawQuery = query.Encode()
	response, err = http.Get(u.String())
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatal("下载用途被篡改后签名仍有效")
	}
	if generations.Load() != 1 {
		t.Fatal("海报或复审重复生图")
	}
}

func TestFormalRetriesKeysAndUnknownDownloadRecovery(t *testing.T) {
	var generationCalls, downloadCalls atomic.Int32
	var downloadable atomic.Bool
	var base string
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/result.png" {
			downloadCalls.Add(1)
			if !downloadable.Load() {
				w.WriteHeader(503)
				return
			}
			_, _ = w.Write(tinyPNG())
			return
		}
		generationCalls.Add(1)
		if r.Header.Get("Authorization") == "Bearer rejected-first-key" {
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"error":{"code":"auth","message":"invalid key"}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]string{"url": base + "/result.png"}}})
	}))
	defer provider.Close()
	base = provider.URL
	s := newTestService(t, posterConfig(t))
	input := formalInput(base)
	input.Generation.APIKeys = []string{"rejected-first-key", "accepted-second-key"}
	input.Generation.MaxRetries = 1
	input.Moderation.Enabled = false
	s.Start(context.Background())
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/v1/jobs/unknown-download", input), http.StatusAccepted)
	job := awaitJob(t, s, "unknown-download", func(job Job) bool { return job.Phase == "UNKNOWN" })
	if generationCalls.Load() != 2 || downloadCalls.Load() != 1 || job.Manifest != nil {
		t.Fatalf("Key池或UNKNOWN边界错误: calls=%d/%d %+v", generationCalls.Load(), downloadCalls.Load(), job)
	}
	state, err := s.store.execution("job:unknown-download")
	if err != nil || state.Generation.Attempts != 2 || state.Generation.ResultURL == "" {
		t.Fatal("已有结果与重试预算未保存")
	}
	var encrypted []byte
	if err = s.store.db.QueryRow(`SELECT encrypted_state FROM execution_states WHERE id='job:unknown-download'`).Scan(&encrypted); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encrypted, []byte(base)) {
		t.Fatal("供应商结果URL明文持久化")
	}
	downloadable.Store(true)
	requireStatus(t, requestHTTP(s, http.MethodPost, "/internal/v1/jobs/unknown-download/recover", map[string]string{"action": "RETRY_DOWNLOAD"}), http.StatusAccepted)
	awaitJob(t, s, "unknown-download", func(job Job) bool { return job.Phase == "COMPLETED" })
	if generationCalls.Load() != 2 || downloadCalls.Load() != 2 {
		t.Fatal("UNKNOWN恢复重复绘图")
	}
}

func TestFormalKnownRetryRestartAndReviewRecovery(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "images") {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]string{"b64_json": base64.StdEncoding.EncodeToString(tinyPNG())}}})
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"{\"verdict\":\"PASS\",\"categories\":[],\"reason\":\"允许\"}"}}]}`))
	}))
	defer provider.Close()
	cfg := posterConfig(t)
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	input := formalInput(provider.URL)
	input.Generation.MaxRetries = 1
	input.Moderation.Enabled = false
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/v1/jobs/retry-restart", input), http.StatusAccepted)
	if _, err = s.store.claim(context.Background()); err != nil {
		t.Fatal(err)
	}
	state := &executionState{Generation: executionBudget{Attempts: 1, Deadline: time.Now().Add(5 * time.Second), Next: time.Now().Add(50 * time.Millisecond), InFlight: false}}
	if err = s.store.saveExecution("job:retry-restart", state); err != nil {
		t.Fatal(err)
	}
	pool := uploadFormalAsset(t, s, "review-recover-pool", "POOL", "", tinyPNG())
	if _, err = s.store.createRemoteReview(context.Background(), "review-restart", FormalReviewInput{AssetID: pool.ID, ContentVersion: 1, Moderation: input.Moderation}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.store.claimRemoteReview(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	restarted := newTestService(t, cfg)
	r, err := restarted.store.get(context.Background(), "retry-restart")
	if err != nil || r.Job.Phase != "QUEUED" {
		t.Fatalf("确定未受理重试恢复错误: %+v %v", r, err)
	}
	review, err := restarted.store.getRemoteReview(context.Background(), "review-restart")
	if err != nil || review.Result.Status != "QUEUED" || review.Claimed {
		t.Fatal("复审未恢复为可领取")
	}
	restarted.Start(context.Background())
	awaitJob(t, restarted, "retry-restart", func(job Job) bool { return job.Phase == "COMPLETED" })
	actual, _ := restarted.store.execution("job:retry-restart")
	if actual.Generation.Attempts != 2 {
		t.Fatal("重启清空了生成重试预算")
	}
}

func TestFormalDiagnosticsAndTaskPreserveRedactedDetails(t *testing.T) {
	rawPrompt := "仅用于验证的参与者私密提示"
	finalPrompt := "仅用于验证的完整私密绘图描述"
	encodedImage := strings.Repeat("QUJD", 40)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Prompt string `json:"prompt"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		message := "model unavailable; key=fixed-generation-key Bearer hidden-token https://host.invalid/image?signature=signed-secret data:image/png;base64," + encodedImage + " prompt=" + request.Prompt
		if request.Prompt == finalPrompt {
			message += " raw=" + rawPrompt
		}
		w.Header().Set("X-Request-ID", "diagnostic-request")
		w.WriteHeader(400)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "unsupported_model", "type": "invalid_request", "message": message}})
	}))
	defer provider.Close()
	s := newTestService(t, testConfig(t))
	input := formalInput(provider.URL)
	input.Prompt = rawPrompt
	input.FinalPrompt = finalPrompt
	input.Moderation.Enabled = false
	w := requestHTTP(s, http.MethodPost, "/internal/v1/diagnostics", map[string]any{"kind": "GENERATION", "generation": input.Generation})
	requireStatus(t, w, http.StatusConflict)
	var problem Error
	if err := json.Unmarshal(w.Body.Bytes(), &problem); err != nil {
		t.Fatal(err)
	}
	if problem.Details == nil || problem.Details.Status != 400 || problem.Details.Code != "unsupported_model" || problem.Details.RequestID != "diagnostic-request" || !strings.Contains(problem.Details.SourceMessage, "model unavailable") {
		t.Fatalf("后台源错误诊断缺失: %s", w.Body.String())
	}
	for _, secret := range []string{"fixed-generation-key", "hidden-token", "signed-secret", encodedImage} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatal("后台诊断泄漏凭据", secret)
		}
	}
	s.Start(context.Background())
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/v1/jobs/task-safe-details", input), http.StatusAccepted)
	job := awaitJob(t, s, "task-safe-details", func(job Job) bool { return job.Phase == "FAILED" })
	if job.Error == nil || job.Error.Details == nil || job.Error.Details.Status != 400 || job.Error.Details.Code != "unsupported_model" || job.Error.Details.RequestID != "diagnostic-request" || !strings.Contains(job.Error.Details.SourceMessage, "model unavailable") {
		t.Fatal("内部任务错误应保留已脱敏供应商诊断")
	}
	errorJSON, err := json.Marshal(job.Error)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"fixed-generation-key", "hidden-token", "signed-secret", encodedImage, rawPrompt, finalPrompt} {
		if strings.Contains(string(errorJSON), secret) {
			t.Fatal("内部任务错误泄漏敏感内容", secret)
		}
	}
}

func TestFormalURLImportRejectsPrivateAndUnexpectedRedirect(t *testing.T) {
	s := newTestService(t, testConfig(t))
	for _, address := range []string{"http://127.0.0.1/image.png", "https://127.0.0.1/image.png", "file:///etc/passwd", "https://user:pass@public.invalid/image.png"} {
		requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/v1/assets/qr-private/url", map[string]any{"url": address, "kind": "QR", "activityId": "activity", "allowedHosts": []string{"127.0.0.1", "public.invalid"}}), http.StatusConflict)
	}
	var targetCalls atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { targetCalls.Add(1); _, _ = w.Write(tinyPNG()) }))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	u, _ := url.Parse(redirect.URL)
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/v1/assets/qr-redirect/url", map[string]any{"url": redirect.URL, "kind": "QR", "activityId": "activity", "allowHttp": true, "allowedHosts": []string{u.Host}}), http.StatusConflict)
	if targetCalls.Load() != 0 {
		t.Fatal("下载跟随未授权重定向")
	}
	var seen int64
	reader := io.LimitReader(strings.NewReader(strings.Repeat("x", maxImageBytes+1)), maxImageBytes+1)
	raw, _ := io.ReadAll(reader)
	seen = int64(len(raw))
	if seen <= maxImageBytes {
		t.Fatal("测试输入长度错误")
	}
	request := httptest.NewRequest(http.MethodPut, "/internal/v1/assets/oversized/content?kind=POOL", bytes.NewReader(raw))
	request.Header.Set("Authorization", "Bearer "+s.cfg.Token)
	response := httptest.NewRecorder()
	s.Handler().ServeHTTP(response, request)
	requireStatus(t, response, http.StatusBadRequest)
}

func TestFormalBusinessIDsWithFractionalTimestamps(t *testing.T) {
	s := newTestService(t, posterConfig(t))
	activityID := "activity_20261024140535.123456789_abc"
	poolID := "pool_20261024140535.123456789_abc"
	jobID := "job_20261024140535.123456789_abc"
	pool := uploadFormalAsset(t, s, poolID, "POOL", "", tinyPNG())
	input := FormalJobInput{ActivityID: activityID, Source: "FALLBACK", Prompt: "植物与光", FinalPrompt: "植物与光", ContentVersion: 1, PoolAssetID: pool.ID}
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/v1/jobs/"+jobID, input), http.StatusAccepted)
	s.Start(context.Background())
	job := awaitJob(t, s, jobID, func(job Job) bool { return job.Phase == "COMPLETED" })
	if !strings.Contains(job.Manifest.Objects[0].Key, activityID+"/artworks/"+jobID) {
		t.Fatal("正式业务ID在对象key中改变")
	}
	requireStatus(t, requestHTTP(s, http.MethodPost, "/internal/v1/assets/"+jobID+"/links", map[string]any{"variant": "display"}), http.StatusOK)
	for _, id := range []string{".", "..", ".hidden", "trailing.", "a/b", "a\\b", "a:drive", "%2e%2e", strings.Repeat("a", 81)} {
		if validID(id) {
			t.Fatalf("非法或越界ID通过校验: %q", id)
		}
	}
}

func TestFormalReviewAttemptRecordsPersistActualFailures(t *testing.T) {
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("X-Request-ID", "attempt-first")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"message":"temporary error"}}`))
			return
		}
		w.Header().Set("X-Request-ID", "attempt-second")
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"{\"verdict\":\"PASS\",\"categories\":[],\"reason\":\"允许\"}"}}]}`))
	}))
	defer provider.Close()
	s := newTestService(t, testConfig(t))
	input := formalInput(provider.URL).Moderation
	input.MaxRetries = 1
	input.RetryDelaysMS = []int{1}
	decision, err := s.reviewFormal(context.Background(), "review:attempt-facts", input, tinyPNG())
	if err != nil || decision.Attempts != 2 || len(decision.AttemptRecords) != 2 {
		t.Fatalf("审核尝试事实不完整: %+v %v", decision, err)
	}
	first, second := decision.AttemptRecords[0], decision.AttemptRecords[1]
	if first.AttemptNumber != 1 || first.ProviderRequestID != "attempt-first" || first.ErrorCode != "UPSTREAM_ERROR" || first.Verdict != "" || first.CreatedAt.IsZero() || second.AttemptNumber != 2 || second.ProviderRequestID != "attempt-second" || second.Verdict != "PASS" || second.ErrorCode != "" {
		t.Fatalf("审核尝试记录与真实结果不符: %+v", decision.AttemptRecords)
	}
	stored, err := s.store.execution("review:attempt-facts")
	if err != nil || !reflect.DeepEqual(stored.Moderation.Records, decision.AttemptRecords) {
		t.Fatalf("审核尝试没有持久化: %v", err)
	}
}

func TestFormalPosterChineseFont(t *testing.T) {
	file := os.Getenv("TRIAL_TEST_POSTER_FONT")
	if file == "" {
		t.Skip("设置TRIAL_TEST_POSTER_FONT后验证正式中文海报")
	}
	parsed, err := loadPosterFont(file)
	if err != nil {
		t.Fatal(err)
	}
	art, _, err := decodeImage(mockImage("FORMAL POSTER VISUAL VERIFICATION"))
	if err != nil {
		t.Fatal(err)
	}
	qr, _, _ := decodeImage(tinyPNG())
	raw, width, height, err := renderFormalPoster(art, qr, FormalPosterInput{Title: "植物与算法：校园中的温柔想象", Nickname: "缪斯同学", Prompt: "阳光穿过银杏与玻璃，植物标本和温柔的算法在此相遇。让灵感在校园继续生长。", CollectionNumber: "art_20261024140535.123456789_example", ActivityName: "缪斯与算法 · 校园数字艺术沙龙", Source: "FALLBACK"}, parsed)
	if err != nil || width != 1080 || height < 1000 {
		t.Fatalf("正式海报真实字体排版失败: %d×%d %v", width, height, err)
	}
	if output := os.Getenv("TRIAL_TEST_FORMAL_POSTER_OUTPUT"); output != "" {
		if err = writeDurable(output, raw); err != nil {
			t.Fatal(err)
		}
	}
}
