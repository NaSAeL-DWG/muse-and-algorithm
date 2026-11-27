package trial

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testConfig(directory, workerURL string) Config {
	return Config{Addr: "127.0.0.1:0", DataDir: directory, WebDir: filepath.Join(directory, "web"), WorkerURL: workerURL,
		AdminToken: "trial-admin-abcdefghijklmnopqrstuvwxyz", NodeToken: "trial-node-abcdefghijklmnopqrstuvwxyz", MasterKey: bytes.Repeat([]byte{7}, 32)}
}

func testApp(t *testing.T, worker http.Handler) *App {
	t.Helper()
	if worker == nil {
		worker = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/internal/health/ready" {
				writeJSON(w, 200, WorkerHealth{OK: true, StorageMode: "mock", GenerationMode: "mock"})
				return
			}
			writeJSON(w, 404, errNotFound)
		})
	}
	server := httptest.NewServer(worker)
	t.Cleanup(server.Close)
	app, err := New(testConfig(t.TempDir(), server.URL))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	return app
}

func requestHTTP(handler http.Handler, method, target string, value any, token, key string) *httptest.ResponseRecorder {
	var body io.Reader
	if value != nil {
		body = strings.NewReader(encode(value))
	}
	request := httptest.NewRequest(method, target, body)
	if value != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func createJob(t *testing.T, app *App, key string) storedJob {
	t.Helper()
	job, err := app.store.create(context.Background(), CreateRequest{Prompt: "校园星空"}, key, []byte("disabled"), false)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := app.store.get(context.Background(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

func quotaState(t *testing.T, app *App) Quota {
	t.Helper()
	quota, _, _, err := app.store.snapshot(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	return quota
}

func setLimit(t *testing.T, app *App, limit int64) {
	t.Helper()
	quota := quotaState(t, app)
	if _, err := app.store.setQuota(context.Background(), &limit, quota.Version, false); err != nil {
		t.Fatal(err)
	}
}

func fixtureManifest(id string) *Manifest {
	manifest := &Manifest{Bucket: "trial-bucket", Region: "ap-guangzhou"}
	for _, variant := range []string{"original", "display", "thumbnail"} {
		manifest.Objects = append(manifest.Objects, Object{Variant: variant, Key: "activities/trial/artworks/" + id + "/" + variant + ".png", SHA256: strings.Repeat("a", 64), Bytes: 512, MIME: "image/png", Width: 64, Height: 64})
	}
	return manifest
}

func remoteResult(job storedJob, phase string, version int64) RemoteJob {
	return RemoteJob{ID: job.ID, ContentHash: job.ContentHash, Source: job.Source, Phase: phase, ResultVersion: version, CreatedAt: job.CreatedAt, UpdatedAt: job.UpdatedAt}
}

func publish(t *testing.T, app *App, job storedJob) {
	t.Helper()
	remote := remoteResult(job, "COMPLETED", 1)
	remote.Manifest = fixtureManifest(job.ID)
	remote.Review = &Review{Verdict: "SKIPPED", Reason: "图片后审关闭"}
	if err := app.store.applyRemote(context.Background(), job.ID, remote); err != nil {
		t.Fatal(err)
	}
}

func TestHTTPQuotaConcurrencyAndIdempotency(t *testing.T) {
	app := testApp(t, nil)
	handler := app.Handler()
	initial := quotaState(t, app)
	if initial.Limit != nil || initial.Remaining != nil || initial.Available != nil || initial.Version != 1 {
		t.Fatalf("默认额度应为无限制：%+v", initial)
	}
	response := requestHTTP(handler, "PUT", "/api/admin/quota", map[string]any{"limit": 1, "expectedVersion": 1}, app.config.AdminToken, "")
	if response.Code != 200 {
		t.Fatal(response.Body.String())
	}
	const count = 24
	type outcome struct {
		job  Job
		code int
		key  string
	}
	results := make(chan outcome, count)
	var running sync.WaitGroup
	for i := range count {
		running.Add(1)
		go func(index int) {
			defer running.Done()
			key := fmt.Sprintf("parallel-%d", index)
			response := requestHTTP(handler, "POST", "/api/jobs", CreateRequest{Prompt: "校园星空"}, app.config.AdminToken, key)
			var job Job
			_ = json.Unmarshal(response.Body.Bytes(), &job)
			results <- outcome{job, response.Code, key}
		}(i)
	}
	running.Wait()
	close(results)
	aiCount, fallbackCount := 0, 0
	for result := range results {
		if result.code != 202 {
			t.Fatalf("提交HTTP=%d", result.code)
		}
		if result.job.Source == "AI" {
			aiCount++
		} else {
			fallbackCount++
			if result.job.Notice != NoticeReserved {
				t.Fatalf("预占回退提示错误：%s", result.job.Notice)
			}
		}
		replay := requestHTTP(handler, "POST", "/api/jobs", CreateRequest{Prompt: "校园星空"}, app.config.AdminToken, result.key)
		var replayed Job
		_ = json.Unmarshal(replay.Body.Bytes(), &replayed)
		if replay.Code != 202 || replayed.ID != result.job.ID || replayed.Source != result.job.Source {
			t.Fatal("重放未保留原任务与来源")
		}
		conflict := requestHTTP(handler, "POST", "/api/jobs", CreateRequest{Prompt: "另一朵花"}, app.config.AdminToken, result.key)
		if conflict.Code != 409 {
			t.Fatal("同键不同内容应冲突")
		}
	}
	quota := quotaState(t, app)
	if aiCount != 1 || fallbackCount != count-1 || quota.Reserved != 1 || *quota.Remaining != 1 || *quota.Available != 0 {
		t.Fatalf("并发预占错误：AI=%d FALLBACK=%d quota=%+v", aiCount, fallbackCount, quota)
	}
	for _, target := range []string{"/api/admin/status", "/api/jobs/missing"} {
		if response := requestHTTP(handler, "GET", target, nil, "", ""); response.Code != 401 {
			t.Fatalf("管理任务状态接口未鉴权：%s", target)
		}
	}
	status := requestHTTP(handler, "GET", "/api/admin/status", nil, app.config.AdminToken, "")
	if status.Code != 200 || !strings.Contains(status.Body.String(), `"visible":true`) || !strings.Contains(status.Body.String(), `"storageMode":"mock"`) {
		t.Fatalf("管理状态缺少节点模式或可见性：%s", status.Body.String())
	}
	gallery := requestHTTP(handler, "GET", "/api/artworks", nil, "", "")
	if gallery.Code != 200 || strings.Contains(gallery.Body.String(), "quota") || strings.Contains(gallery.Body.String(), "reserved") {
		t.Fatalf("公开馆藏泄漏配额：%s", gallery.Body.String())
	}
}

func TestManifestConsumptionAndQuotaEditing(t *testing.T) {
	ctx := context.Background()
	app := testApp(t, nil)
	setLimit(t, app, 2)
	job := createJob(t, app, "first")
	stored := remoteResult(job, "STORED", 1)
	stored.Manifest = fixtureManifest(job.ID)
	for range 3 {
		if err := app.store.applyRemote(ctx, job.ID, stored); err != nil {
			t.Fatal(err)
		}
	}
	quota := quotaState(t, app)
	if *quota.Remaining != 1 || quota.Reserved != 0 {
		t.Fatalf("清单重复接纳重复消费：%+v", quota)
	}
	same, err := app.store.setQuota(ctx, quota.Limit, quota.Version, false)
	if err != nil || *same.Remaining != 1 || same.Version != quota.Version {
		t.Fatal("相同额度保存应保持余额和版本")
	}
	denied := stored
	denied.Phase, denied.ResultVersion, denied.Review = "COMPLETED", 2, &Review{Verdict: "DENIED", Reason: "内容不符合活动规则"}
	if err := app.store.applyRemote(ctx, job.ID, denied); err != nil {
		t.Fatal(err)
	}
	deniedJob, _ := app.store.get(ctx, job.ID)
	if deniedJob.Status != "DENIED" || *quotaState(t, app).Remaining != 1 {
		t.Fatal("后审拒绝应保留既有消费")
	}
	second := createJob(t, app, "second")
	failed := remoteResult(second, "FAILED", 1)
	failed.Manifest = fixtureManifest(second.ID)
	failed.Error = &APIError{"COS_REVIEW_FAILED", "图片已存储，审核服务HTTP 503，requestId=trial-123"}
	if err := app.store.applyRemote(ctx, second.ID, failed); err != nil {
		t.Fatal(err)
	}
	failedJob, _ := app.store.get(ctx, second.ID)
	if failedJob.QuotaState != "CONSUMED" || failedJob.Error.Code != "COS_REVIEW_FAILED" {
		t.Fatalf("带清单失败应消费且保留安全详情：%+v", failedJob)
	}
	fallback := createJob(t, app, "third")
	if fallback.Source != "FALLBACK" || fallback.Notice != NoticeExhausted {
		t.Fatal("耗尽回退未固定")
	}
	publish(t, app, fallback)
	quota = quotaState(t, app)
	if *quota.Remaining != 0 || quota.Reserved != 0 {
		t.Fatal("图库任务应保持余额")
	}
	reset, err := app.store.setQuota(ctx, nil, quota.Version, true)
	if err != nil || *reset.Remaining != 2 || reset.Version != quota.Version+1 {
		t.Fatal("显式重置应补满并增加管理版本")
	}
	if _, err := app.store.setQuota(ctx, nil, quota.Version, false); err == nil {
		t.Fatal("过期管理版本应冲突")
	}
	reserved := createJob(t, app, "fourth")
	zero := int64(0)
	if _, err := app.store.setQuota(ctx, &zero, reset.Version, false); err == nil {
		t.Fatal("有限额度应覆盖在途预占")
	}
	if _, err := app.store.setQuota(ctx, nil, reset.Version, false); err != nil {
		t.Fatal(err)
	}
	if quotaState(t, app).Reserved != 1 || reserved.QuotaState != "RESERVED" {
		t.Fatal("切换无限制应保留预占")
	}
}

func TestUnknownSurvivesRestartAndExplicitFailureReleases(t *testing.T) {
	ctx := context.Background()
	app := testApp(t, nil)
	setLimit(t, app, 1)
	job := createJob(t, app, "unknown")
	unknown := remoteResult(job, "UNKNOWN", 1)
	if err := app.store.applyRemote(ctx, job.ID, unknown); err != nil {
		t.Fatal(err)
	}
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(app.config)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	quota := quotaState(t, restarted)
	job, _ = restarted.store.get(ctx, job.ID)
	if job.Status != "UNKNOWN" || job.QuotaState != "RESERVED" || quota.Reserved != 1 || *quota.Remaining != 1 {
		t.Fatal("重启应保留未知任务及预占")
	}
	failed := remoteResult(job, "FAILED", 2)
	if err := restarted.store.applyRemote(ctx, job.ID, failed); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		_ = restarted.store.applyRemote(ctx, job.ID, failed)
	}
	quota = quotaState(t, restarted)
	if quota.Reserved != 0 || *quota.Remaining != 1 {
		t.Fatal("明确失败应只释放预占")
	}
	if next := createJob(t, restarted, "next"); next.Source != "AI" {
		t.Fatal("释放后应恢复API来源")
	}
}

func TestManifestValidationPreservesReservation(t *testing.T) {
	cases := map[string]func(*RemoteJob){
		"missing-variant":   func(r *RemoteJob) { r.Manifest.Objects = r.Manifest.Objects[:2] },
		"duplicate-variant": func(r *RemoteJob) { r.Manifest.Objects[1].Variant = "original" },
		"invalid-hash":      func(r *RemoteJob) { r.Manifest.Objects[0].SHA256 = "invalid" },
		"path-url":          func(r *RemoteJob) { r.Manifest.Objects[0].Key = "https://objects.test/a.png?signature=secret" },
		"path-traversal":    func(r *RemoteJob) { r.Manifest.Objects[0].Key = "a/../b.png" },
		"zero-bytes":        func(r *RemoteJob) { r.Manifest.Objects[0].Bytes = 0 },
		"pixel-limit":       func(r *RemoteJob) { r.Manifest.Objects[0].Width, r.Manifest.Objects[0].Height = 20000, 20000 },
		"wrong-source":      func(r *RemoteJob) { r.Source = "FALLBACK" },
		"wrong-id":          func(r *RemoteJob) { r.ID = "another-id" },
		"wrong-digest":      func(r *RemoteJob) { r.ContentHash = strings.Repeat("b", 64) },
		"missing-review":    func(r *RemoteJob) { r.Phase = "COMPLETED" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			app := testApp(t, nil)
			setLimit(t, app, 1)
			job := createJob(t, app, "invalid")
			remote := remoteResult(job, "STORED", 1)
			remote.Manifest = fixtureManifest(job.ID)
			mutate(&remote)
			if err := app.store.applyRemote(context.Background(), job.ID, remote); err == nil {
				t.Fatal("非法清单或身份应被拒绝")
			}
			_ = app.store.pollFailed(context.Background(), job.ID, true)
			quota := quotaState(t, app)
			stored, _ := app.store.get(context.Background(), job.ID)
			if quota.Reserved != 1 || *quota.Remaining != 1 || stored.Status != "UNKNOWN" || stored.Manifest != nil {
				t.Fatal("无效结果应保留预占和私有任务")
			}
		})
	}
}

func TestResultVersionAndManifestIdentity(t *testing.T) {
	ctx := context.Background()
	app := testApp(t, nil)
	job := createJob(t, app, "versions")
	remote := remoteResult(job, "STORED", 2)
	remote.Manifest = fixtureManifest(job.ID)
	if err := app.store.applyRemote(ctx, job.ID, remote); err != nil {
		t.Fatal(err)
	}
	older := remoteResult(job, "QUEUED", 1)
	if err := app.store.applyRemote(ctx, job.ID, older); err != nil {
		t.Fatal(err)
	}
	stored, _ := app.store.get(ctx, job.ID)
	if stored.Phase != "STORED" {
		t.Fatal("旧版本不得覆盖已接纳清单")
	}
	changed := remote
	changed.Phase = "REVIEWING"
	if err := app.store.applyRemote(ctx, job.ID, changed); err == nil {
		t.Fatal("同版本不同结果应冲突")
	}
	changed.ResultVersion = 3
	changed.Manifest = fixtureManifest(job.ID)
	changed.Manifest.Objects[0].SHA256 = strings.Repeat("b", 64)
	if err := app.store.applyRemote(ctx, job.ID, changed); err == nil {
		t.Fatal("已接纳的对象身份应保持不可变")
	}
}

func TestPublicLinksWithdrawalVisibilityAndSigningRace(t *testing.T) {
	var linkCalls atomic.Int32
	var block atomic.Bool
	started, resume := make(chan struct{}, 1), make(chan struct{})
	worker := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		linkCalls.Add(1)
		if r.Header.Get("Authorization") != "Bearer trial-node-abcdefghijklmnopqrstuvwxyz" {
			t.Error("国内节点调用缺少内部凭据")
		}
		if block.Load() {
			started <- struct{}{}
			<-resume
		}
		writeJSON(w, 200, Links{ExpiresAt: time.Now().UTC().Add(5 * time.Minute).Format(time.RFC3339), URLs: map[string]string{
			"original": "http://objects.test/original.png?sig=ephemeral", "display": "http://objects.test/display.png?sig=ephemeral", "thumbnail": "http://objects.test/thumbnail.png?sig=ephemeral",
		}})
	})
	app := testApp(t, worker)
	handler := app.Handler()
	job := createJob(t, app, "published")
	publish(t, app, job)
	linksPath := "/api/artworks/" + job.ID + "/links"
	if response := requestHTTP(handler, "GET", linksPath, nil, "", ""); response.Code != 200 || !strings.Contains(response.Body.String(), "ephemeral") {
		t.Fatalf("已发布作品应返回链接：%s", response.Body.String())
	}
	gallery := requestHTTP(handler, "GET", "/api/artworks", nil, "", "")
	if gallery.Code != 200 || strings.Contains(gallery.Body.String(), "manifest") || strings.Contains(gallery.Body.String(), "review") || strings.Contains(gallery.Body.String(), "error") || strings.Contains(gallery.Body.String(), "ephemeral") {
		t.Fatalf("公开作品只应含展示字段：%s", gallery.Body.String())
	}
	withdrawPath := "/api/admin/jobs/" + job.ID + "/withdraw"
	withdraw := requestHTTP(handler, "POST", withdrawPath, map[string]string{"reason": "活动内容调整"}, app.config.AdminToken, "")
	if withdraw.Code != 200 || !strings.Contains(withdraw.Body.String(), "活动内容调整") {
		t.Fatal("撤展应保留当前原因")
	}
	if response := requestHTTP(handler, "GET", linksPath, nil, "", ""); response.Code != 404 || linkCalls.Load() != 1 {
		t.Fatal("撤展后应在签名前拒绝访问")
	}
	restorePath := "/api/admin/jobs/" + job.ID + "/restore"
	restored := requestHTTP(handler, "POST", restorePath, map[string]any{}, app.config.AdminToken, "")
	if restored.Code != 200 || strings.Contains(restored.Body.String(), "withdrawalReason") {
		t.Fatal("恢复应移除撤展原因")
	}
	if response := requestHTTP(handler, "PUT", "/api/admin/visibility", map[string]bool{"visible": false}, app.config.AdminToken, ""); response.Code != 200 {
		t.Fatal(response.Body.String())
	}
	if response := requestHTTP(handler, "GET", linksPath, nil, "", ""); response.Code != 404 {
		t.Fatal("隐藏活动应拒绝链接")
	}
	if response := requestHTTP(handler, "GET", "/api/artworks", nil, "", ""); strings.Contains(response.Body.String(), job.ID) {
		t.Fatal("隐藏活动应返回空馆藏")
	}
	_ = app.store.setVisibility(context.Background(), true)
	block.Store(true)
	finished := make(chan *httptest.ResponseRecorder, 1)
	go func() { finished <- requestHTTP(handler, "GET", linksPath, nil, "", "") }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("等待签发请求超时")
	}
	if response := requestHTTP(handler, "POST", withdrawPath, map[string]string{"reason": "再次撤展"}, app.config.AdminToken, ""); response.Code != 200 {
		t.Fatal(response.Body.String())
	}
	close(resume)
	response := <-finished
	if response.Code != 404 || strings.Contains(response.Body.String(), "ephemeral") {
		t.Fatal("签发期间发生撤展时不得交还链接")
	}
	var persisted string
	if err := app.store.db.QueryRow(`SELECT payload FROM jobs WHERE id=?`, job.ID).Scan(&persisted); err != nil || strings.Contains(persisted, "ephemeral") {
		t.Fatal("签名链接不得持久化")
	}
}

func TestCoordinatorRecoversAcceptedTimeoutWithoutResubmission(t *testing.T) {
	var mutex sync.Mutex
	var saved *RemoteJob
	var puts atomic.Int32
	worker := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mutex.Lock()
		defer mutex.Unlock()
		id := strings.TrimPrefix(r.URL.Path, "/internal/jobs/")
		if r.Method == "PUT" {
			puts.Add(1)
			var input Submission
			_ = json.NewDecoder(r.Body).Decode(&input)
			if input.ContentHash != contentHash(input.ActivityID, input.Source, input.Prompt, input.FinalPrompt) {
				t.Error("调度摘要不符合节点契约")
			}
			saved = &RemoteJob{ID: id, Source: input.Source, ContentHash: input.ContentHash, Phase: "COMPLETED", ResultVersion: 2,
				Manifest: fixtureManifest(id), Review: &Review{Verdict: "PASS", Reason: "符合规则"}, CreatedAt: nowString(), UpdatedAt: nowString()}
			// 模拟国内节点已落库但主节点未拿到受理响应。
			writeJSON(w, 503, APIError{"TEMPORARY", "受理响应中断"})
			return
		}
		if saved == nil {
			writeJSON(w, 404, errNotFound)
			return
		}
		writeJSON(w, 200, saved)
	})
	app := testApp(t, worker)
	setLimit(t, app, 1)
	job := createJob(t, app, "timeout")
	app.process(context.Background(), job)
	if puts.Load() != 1 || quotaState(t, app).Reserved != 1 {
		t.Fatal("受理响应中断应保留预占")
	}
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(app.config)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	job, _ = restarted.store.get(context.Background(), job.ID)
	for range 3 {
		restarted.process(context.Background(), job)
	}
	stored, _ := restarted.store.get(context.Background(), job.ID)
	quota := quotaState(t, restarted)
	if puts.Load() != 1 || stored.Status != "PUBLISHED" || quota.Reserved != 0 || *quota.Remaining != 0 {
		t.Fatalf("恢复查询应复用结果并只消费一次：puts=%d status=%s quota=%+v", puts.Load(), stored.Status, quota)
	}
}

func TestKnownUnknownTaskNeverResubmitsWhenWorkerLosesRecord(t *testing.T) {
	var puts atomic.Int32
	app := testApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" {
			puts.Add(1)
		}
		writeJSON(w, 404, errNotFound)
	}))
	setLimit(t, app, 1)
	job := createJob(t, app, "remote-unknown")
	if err := app.store.applyRemote(context.Background(), job.ID, remoteResult(job, "UNKNOWN", 1)); err != nil {
		t.Fatal(err)
	}
	job, _ = app.store.get(context.Background(), job.ID)
	app.process(context.Background(), job)
	quota := quotaState(t, app)
	if puts.Load() != 0 || quota.Reserved != 1 || *quota.Remaining != 1 {
		t.Fatal("已受理的未知任务失去国内记录时应保留并核实，保持原预占")
	}
}

func TestPrecheckSnapshotOnlyUsesOriginalPromptAndSurvivesRestart(t *testing.T) {
	var calls atomic.Int32
	moderation := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var input struct {
			Model    string `json:"model"`
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&input)
		if r.URL.Path != "/chat/completions" || input.Model != "fixed-review-model" || r.Header.Get("Authorization") != "Bearer test-moderation-secret-value" || len(input.Messages) != 2 || input.Messages[1].Content != "原始校园提示词" {
			t.Errorf("文字前审未使用持久化的原提示词及连接快照：%+v", input)
		}
		writeJSON(w, 200, map[string]any{"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]any{"content": encode(Review{"DENIED", "内容不符合规则"})}}}})
	}))
	defer moderation.Close()
	app := testApp(t, nil)
	setLimit(t, app, 1)
	app.config.Precheck = PrecheckConfig{Enabled: true, BaseURL: moderation.URL, APIKey: "test-moderation-secret-value", Model: "fixed-review-model"}
	response := requestHTTP(app.Handler(), "POST", "/api/jobs", CreateRequest{Prompt: "原始校园提示词", StylePrompt: "画风模板不是用户提示词"}, app.config.AdminToken, "snapshot")
	if response.Code != 202 {
		t.Fatal(response.Body.String())
	}
	var accepted Job
	_ = json.Unmarshal(response.Body.Bytes(), &accepted)
	var sealed []byte
	_ = app.store.db.QueryRow(`SELECT precheck_snapshot FROM jobs WHERE id=?`, accepted.ID).Scan(&sealed)
	if bytes.Contains(sealed, []byte("test-moderation-secret-value")) || strings.Contains(response.Body.String(), "test-moderation-secret-value") {
		t.Fatal("审核凭据应加密持久化且保持服务端私有")
	}
	_ = app.Close()
	config := app.config
	config.Precheck = PrecheckConfig{} // 重启后的新任务开关关闭，旧任务依然执行固定快照。
	restarted, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	job, _ := restarted.store.get(context.Background(), accepted.ID)
	restarted.process(context.Background(), job)
	job, _ = restarted.store.get(context.Background(), accepted.ID)
	quota := quotaState(t, restarted)
	if calls.Load() != 1 || job.Status != "DENIED" || job.PrecheckState != "DENIED" || quota.Reserved != 0 || *quota.Remaining != 1 || job.RemoteVersion != 0 {
		t.Fatalf("前审拒绝应终止且释放预占：%+v", job)
	}
}

func TestPrecheckRetryBudgetAndMissingSnapshotKey(t *testing.T) {
	var calls atomic.Int32
	moderation := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		writeJSON(w, 500, APIError{"TEMPORARY", "暂不可用"})
	}))
	defer moderation.Close()
	app := testApp(t, nil)
	setLimit(t, app, 1)
	app.config.Precheck = PrecheckConfig{Enabled: true, BaseURL: moderation.URL, APIKey: "independent-precheck-secret", Model: "review-model"}
	snapshot, err := sealPrecheck(app.config)
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := app.store.create(context.Background(), CreateRequest{Prompt: "校园"}, "retry-budget", snapshot, true)
	if err != nil {
		t.Fatal(err)
	}
	for range 4 {
		job, _ := app.store.get(context.Background(), accepted.ID)
		app.process(context.Background(), job)
	}
	job, _ := app.store.get(context.Background(), accepted.ID)
	if calls.Load() != 4 || job.Status != "ERROR" || job.PrecheckAttempts != 4 || quotaState(t, app).Reserved != 0 {
		t.Fatal("前审错误应在固定次数内结束并释放配额")
	}
	_, err = app.store.create(context.Background(), CreateRequest{Prompt: "校园"}, "key-check", snapshot, true)
	if err != nil {
		t.Fatal(err)
	}
	_ = app.Close()
	config := app.config
	config.Precheck = PrecheckConfig{}
	config.MasterKey = nil
	if restarted, err := New(config); err == nil {
		_ = restarted.Close()
		t.Fatal("待处理前审任务缺少原密钥时应报告配置错误")
	}
}

func TestMetadataOnlyBoundaryAndNoRedirectCredentialLeak(t *testing.T) {
	var leaked atomic.Bool
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked.Store(r.Header.Get("Authorization") != "")
		writeJSON(w, 200, map[string]bool{"ok": true})
	}))
	defer redirectTarget.Close()
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, redirectTarget.URL, http.StatusTemporaryRedirect)
	}))
	defer worker.Close()
	app, err := New(testConfig(t.TempDir(), worker.URL))
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	if health := app.workerHealth(context.Background()); health.OK || leaked.Load() {
		t.Fatal("内部客户端不得跟随重定向或泄漏节点凭据")
	}
	handler := app.Handler()
	upload := httptest.NewRequest("POST", "/api/jobs", bytes.NewReader([]byte{0x89, 'P', 'N', 'G'}))
	upload.Header.Set("Content-Type", "image/png")
	upload.Header.Set("Authorization", "Bearer "+app.config.AdminToken)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, upload)
	if response.Code != 415 {
		t.Fatal("主节点应在读取正文前拒绝图片类型")
	}
	for _, target := range []string{"/api/upload", "/api/media/proxy", "/internal/jobs/anything"} {
		if response := requestHTTP(handler, "POST", target, map[string]any{}, app.config.AdminToken, ""); response.Code != 404 {
			t.Fatalf("主节点不应有图片上传或代理入口：%s", target)
		}
	}
	tooLarge := requestHTTP(handler, "POST", "/api/jobs", CreateRequest{Prompt: strings.Repeat("a", 20<<10)}, app.config.AdminToken, "large")
	if tooLarge.Code != 400 {
		t.Fatal("JSON请求应有字节上限")
	}
	if err := os.MkdirAll(app.config.WebDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app.config.WebDir, "index.html"), []byte("<!doctype html><title>独立测试台</title>"), 0600); err != nil {
		t.Fatal(err)
	}
	if response := requestHTTP(handler, "GET", "/", nil, "", ""); response.Code != 200 || !strings.Contains(response.Body.String(), "独立测试台") {
		t.Fatal("应从独立web目录提供测试台")
	}
	for _, unsafe := range []APIError{{"COS_ERROR", "Authorization: Bearer sensitive-token"}, {"COS_ERROR", "apiKey=private-key-value"}, {"COS_ERROR", "data:image/png;base64,abc"}} {
		if sanitized := safeWorkerError(&unsafe); strings.Contains(sanitized.Message, "sensitive") || strings.Contains(sanitized.Message, "private-key") || strings.Contains(sanitized.Message, "base64") {
			t.Fatal("错误消息脱敏未生效")
		}
	}
}
