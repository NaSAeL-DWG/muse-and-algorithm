package node

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/crc64"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testConfig(t *testing.T) Config {
	t.Helper()
	return Config{Addr: "127.0.0.1:0", DataDir: t.TempDir(), Token: "test-node-token-at-least-24-characters", MasterKey: bytes.Repeat([]byte{7}, 32), ObjectAddr: "127.0.0.1:0", CORSOrigin: "http://127.0.0.1:8091", LinkTTL: 300 * time.Second, Snapshot: Snapshot{GenerationMode: "mock", StorageMode: "mock", ObjectPublicURL: "http://127.0.0.1:8093", HuaweiKey: "secret-snapshot-test-key"}}
}

func TestLinkTTLLeavesBrowserRefreshWindow(t *testing.T) {
	cfg := testConfig(t)
	cfg.LinkTTL = 5 * time.Second
	if cfg.Validate() == nil {
		t.Fatal("过短签名无法满足测试台的图像加载窗口")
	}
	cfg.LinkTTL = 10 * time.Second
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

func newTestService(t *testing.T, cfg Config) *Service {
	t.Helper()
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func testRequest(prompt string) Request {
	r := Request{ActivityID: "trial", Source: "AI", Prompt: prompt, FinalPrompt: "风格 <校园> & " + prompt}
	r.ContentHash = ContentHash(r)
	return r
}

func requestHTTP(s *Service, method, path string, body any) *httptest.ResponseRecorder {
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	r := httptest.NewRequest(method, path, bytes.NewReader(raw))
	r.Header.Set("Authorization", "Bearer "+s.cfg.Token)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func requireStatus(t *testing.T, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("HTTP %d, want %d: %s", w.Code, status, w.Body.String())
	}
}

func awaitJob(t *testing.T, s *Service, id string, predicate func(Job) bool) Job {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	var last Job
	for time.Now().Before(deadline) {
		r, err := s.store.get(context.Background(), id)
		if err == nil {
			last = r.Job
			if predicate(last) {
				return last
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("任务状态未达到预期: %+v", last)
	return last
}

func tinyPNG() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 32, 24))
	for y := 0; y < 24; y++ {
		for x := 0; x < 32; x++ {
			img.Set(x, y, color.RGBA{R: 50, G: 140, B: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func TestHTTPIdempotencyAndEncryptedSnapshot(t *testing.T) {
	s := newTestService(t, testConfig(t))
	r := testRequest("校园里的几何花园")
	w := requestHTTP(s, http.MethodPut, "/internal/jobs/idempotent", r)
	requireStatus(t, w, http.StatusAccepted)
	w2 := requestHTTP(s, http.MethodPut, "/internal/jobs/idempotent", r)
	requireStatus(t, w2, http.StatusAccepted)
	if w.Body.String() != w2.Body.String() {
		t.Fatal("重复受理改变任务")
	}
	changed := testRequest("另一个提示词")
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/jobs/idempotent", changed), http.StatusConflict)
	r.ContentHash = strings.Repeat("0", 64)
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/jobs/wrong-hash", r), http.StatusBadRequest)
	requireStatus(t, requestHTTP(s, http.MethodGet, "/internal/jobs/missing", nil), http.StatusNotFound)
	requireStatus(t, requestHTTP(s, http.MethodPost, "/internal/jobs/idempotent", nil), http.StatusMethodNotAllowed)
	requireStatus(t, requestHTTP(s, http.MethodPost, "/internal/jobs/idempotent/links", struct{}{}), http.StatusConflict)
	requireStatus(t, requestHTTP(s, http.MethodPost, "/internal/jobs/idempotent/retry-upload", struct{}{}), http.StatusConflict)
	rawRequest := httptest.NewRequest(http.MethodGet, "/internal/health/ready", nil)
	unauthorized := httptest.NewRecorder()
	s.Handler().ServeHTTP(unauthorized, rawRequest)
	requireStatus(t, unauthorized, http.StatusUnauthorized)
	var encrypted []byte
	if err := s.store.db.QueryRow(`SELECT encrypted_config FROM jobs WHERE id='idempotent'`).Scan(&encrypted); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encrypted, []byte(s.cfg.Snapshot.HuaweiKey)) || strings.Contains(w.Body.String(), s.cfg.Snapshot.HuaweiKey) {
		t.Fatal("配置秘密以明文持久化或输出")
	}
	decoded, err := decryptSnapshot(s.cfg.MasterKey, "idempotent", encrypted)
	if err != nil || decoded.HuaweiKey != s.cfg.Snapshot.HuaweiKey {
		t.Fatalf("配置快照无法恢复: %v", err)
	}
	if _, err = decryptSnapshot(s.cfg.MasterKey, "another-id", encrypted); err == nil {
		t.Fatal("配置密文可跨任务复用")
	}
}

func TestRecoveryGeneratingBecomesUnknown(t *testing.T) {
	cfg := testConfig(t)
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/jobs/interrupted", testRequest("中断")), http.StatusAccepted)
	if _, err = s.store.claim(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	restarted := newTestService(t, cfg)
	var calls atomic.Int32
	restarted.generateOverride = func(context.Context, Snapshot, Request) ([]byte, error) { calls.Add(1); return tinyPNG(), nil }
	restarted.Start(context.Background())
	job := awaitJob(t, restarted, "interrupted", func(j Job) bool { return j.Phase == "UNKNOWN" })
	if job.Error == nil || job.Error.Code != "GENERATION_UNKNOWN" {
		t.Fatalf("中断事实丢失: %+v", job)
	}
	time.Sleep(350 * time.Millisecond)
	if calls.Load() != 0 {
		t.Fatal("未知任务自动重新生图")
	}
	requireStatus(t, requestHTTP(restarted, http.MethodPost, "/internal/jobs/interrupted/retry-upload", struct{}{}), http.StatusConflict)
	wrong := cfg
	wrong.MasterKey = bytes.Repeat([]byte{8}, 32)
	if other, err := New(wrong); err == nil {
		_ = other.Close()
		t.Fatal("主密钥变更后仍能启动旧数据")
	}
}

type flakyStorage struct {
	base objectStorage
	fail atomic.Bool
	puts atomic.Int32
}

func (f *flakyStorage) Put(ctx context.Context, obj Object, raw []byte) error {
	f.puts.Add(1)
	if f.fail.Load() {
		return fmt.Errorf("此原始错误不可出现在响应中: secret-url")
	}
	return f.base.Put(ctx, obj, raw)
}
func (f *flakyStorage) Sign(ctx context.Context, obj Object, expires time.Time) (string, error) {
	return f.base.Sign(ctx, obj, expires)
}
func (f *flakyStorage) Get(ctx context.Context, obj Object) ([]byte, error) {
	return f.base.Get(ctx, obj)
}

func TestUploadRetryAndRestartReuseStagedImages(t *testing.T) {
	cfg := testConfig(t)
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var generations atomic.Int32
	s.generateOverride = func(context.Context, Snapshot, Request) ([]byte, error) { generations.Add(1); return tinyPNG(), nil }
	flaky := &flakyStorage{base: &mockStorage{root: filepath.Join(cfg.DataDir, "objects"), publicURL: cfg.Snapshot.ObjectPublicURL, key: cfg.MasterKey}}
	flaky.fail.Store(true)
	s.storageOverride = func(Snapshot) objectStorage { return flaky }
	s.Start(context.Background())
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/jobs/upload-retry", testRequest("只生成一次")), http.StatusAccepted)
	failed := awaitJob(t, s, "upload-retry", func(j Job) bool { return j.Phase == "UPLOADING" && j.Error != nil })
	if strings.Contains(failed.Error.Message, "secret-url") {
		t.Fatal("原始存储错误泄露")
	}
	flaky.fail.Store(false)
	requireStatus(t, requestHTTP(s, http.MethodPost, "/internal/jobs/upload-retry/retry-upload", struct{}{}), http.StatusAccepted)
	complete := awaitJob(t, s, "upload-retry", func(j Job) bool { return j.Phase == "COMPLETED" })
	if generations.Load() != 1 || complete.Manifest == nil || len(complete.Manifest.Objects) != 3 || complete.Review.Verdict != "SKIPPED" {
		t.Fatalf("上传重试改变生成事实: calls=%d job=%+v", generations.Load(), complete)
	}
	if _, err = os.Stat(filepath.Join(cfg.DataDir, "objects", "activities", "trial", "artworks", "upload-retry", "manifest.json")); err != nil {
		t.Fatal("独立结果清单未上传", err)
	}
	// 再构造一件上传失败任务，验证重启恢复仅复用已落盘图片。
	flaky.fail.Store(true)
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/jobs/restart-upload", testRequest("重启上传")), http.StatusAccepted)
	awaitJob(t, s, "restart-upload", func(j Job) bool { return j.Phase == "UPLOADING" && j.Error != nil })
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	restarted := newTestService(t, cfg)
	restarted.generateOverride = func(context.Context, Snapshot, Request) ([]byte, error) {
		generations.Add(1)
		return nil, fmt.Errorf("不应生图")
	}
	restarted.Start(context.Background())
	awaitJob(t, restarted, "restart-upload", func(j Job) bool { return j.Phase == "COMPLETED" })
	if generations.Load() != 2 {
		t.Fatalf("重启重复生图: %d", generations.Load())
	}
}

func TestLostStageAndConfigPreserveGeneratedFact(t *testing.T) {
	for _, scenario := range []string{"stage", "config"} {
		t.Run(scenario, func(t *testing.T) {
			s := newTestService(t, testConfig(t))
			requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/jobs/lost", testRequest("恢复边界")), http.StatusAccepted)
			r, err := s.store.claim(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			r.Job.Phase = "UPLOADING"
			if scenario == "config" {
				r.Stage = &Manifest{Bucket: "test", Objects: []Object{}}
				r.Encrypted = []byte("broken")
			}
			if err = s.store.save(r); err != nil {
				t.Fatal(err)
			}
			s.process(context.Background(), r)
			actual, err := s.store.get(context.Background(), "lost")
			if err != nil {
				t.Fatal(err)
			}
			if actual.Job.Phase != "UPLOADING" || actual.Job.Error == nil {
				t.Fatalf("已生成阶段被当成明确失败: %+v", actual.Job)
			}
		})
	}
}

func TestObjectSignatureExpiryAndExactCORS(t *testing.T) {
	s := newTestService(t, testConfig(t))
	server := httptest.NewServer(s.ObjectHandler())
	defer server.Close()
	s.cfg.Snapshot.ObjectPublicURL = server.URL
	s.generateOverride = func(context.Context, Snapshot, Request) ([]byte, error) { return tinyPNG(), nil }
	s.Start(context.Background())
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/jobs/direct", testRequest("直连对象")), http.StatusAccepted)
	job := awaitJob(t, s, "direct", func(j Job) bool { return j.Phase == "COMPLETED" })
	links, err := s.links(context.Background(), "direct")
	if err != nil {
		t.Fatal(err)
	}
	for variant, link := range links.URLs {
		r, err := http.NewRequest(http.MethodGet, link, nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Origin", s.cfg.CORSOrigin)
		response, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK || response.Header.Get("Access-Control-Allow-Origin") != s.cfg.CORSOrigin {
			t.Fatalf("%s直连或CORS失败: %d", variant, response.StatusCode)
		}
		if _, _, err = decodeImage(data); err != nil {
			t.Fatal(err)
		}
	}
	link := links.URLs["original"]
	for _, origin := range []string{"http://127.0.0.1:8091.evil.test", "http://localhost:8091"} {
		r, _ := http.NewRequest(http.MethodGet, link, nil)
		r.Header.Set("Origin", origin)
		response, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusForbidden {
			t.Fatal("非精确origin被允许")
		}
	}
	m := &mockStorage{root: filepath.Join(s.cfg.DataDir, "objects"), publicURL: server.URL, key: s.cfg.MasterKey}
	expired, _ := m.Sign(context.Background(), job.Manifest.Objects[0], time.Now().Add(-time.Second))
	for _, bad := range []string{expired, strings.Split(link, "?")[0], link + "tamper"} {
		response, err := http.Get(bad)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusForbidden {
			t.Fatalf("无效签名仍可读取: %d", response.StatusCode)
		}
	}
	preflight, _ := http.NewRequest(http.MethodOptions, link, nil)
	preflight.Header.Set("Origin", s.cfg.CORSOrigin)
	preflight.Header.Set("Access-Control-Request-Method", "GET")
	response, err := http.DefaultClient.Do(preflight)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNoContent || response.Header.Get("Access-Control-Allow-Origin") != s.cfg.CORSOrigin {
		t.Fatal("预检失败")
	}
}

func TestDecodeRequiresCompleteImage(t *testing.T) {
	raw := tinyPNG()
	if _, _, err := decodeImage(raw); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range [][]byte{nil, []byte("not-image"), raw[:len(raw)-12], raw[:40], append(raw, 0), bytes.Repeat([]byte{0}, maxImageBytes+1)} {
		if _, _, err := decodeImage(invalid); err == nil {
			t.Fatal("非法或不完整图片通过检查")
		}
	}
	img := image.NewRGBA(image.Rect(0, 0, 8193, 1))
	var oversized bytes.Buffer
	_ = png.Encode(&oversized, img)
	if _, _, err := decodeImage(oversized.Bytes()); err == nil {
		t.Fatal("尺寸上限失效")
	}
}

func TestHuaweiHTTPFailureAndUncertainResponses(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		body   string
		phase  string
	}{
		{"rejected", 400, `{"error":"secret raw body"}`, "FAILED"},
		{"server-error", 503, `secret raw body`, "UNKNOWN"},
		{"invalid-json", 200, `incomplete-json`, "UNKNOWN"},
		{"invalid-base64", 200, `{"data":[{"b64_json":"%%%"}]}`, "UNKNOWN"},
		{"invalid-image", 200, `{"data":[{"b64_json":"bm90LWFuLWltYWdl"}]}`, "UNKNOWN"},
		{"valid-b64", 200, `{"data":[{"b64_json":"` + base64.StdEncoding.EncodeToString(tinyPNG()) + `"}]}`, "COMPLETED"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.URL.Path != "/v1/images/generations" || r.Header.Get("Authorization") != "Bearer test-secret" {
					t.Error("请求协议错误")
				}
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				if body["response_format"] != "b64_json" || len(body) != 4 {
					t.Error("未请求Base64")
				}
				w.Header().Set("x-request-id", "safe-request-1")
				w.WriteHeader(test.status)
				_, _ = w.Write([]byte(test.body))
			}))
			defer upstream.Close()
			cfg := testConfig(t)
			cfg.Snapshot.GenerationMode = "huawei"
			cfg.Snapshot.HuaweiBaseURL = upstream.URL + "/v1"
			cfg.Snapshot.HuaweiKey = "test-secret"
			cfg.Snapshot.HuaweiModel = "qwen-image"
			cfg.Snapshot.HuaweiSize = "1024x1024"
			s := newTestService(t, cfg)
			s.Start(context.Background())
			requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/jobs/huawei", testRequest("华为测试")), http.StatusAccepted)
			job := awaitJob(t, s, "huawei", func(j Job) bool { return j.Phase == test.phase })
			if job.Error != nil && (strings.Contains(job.Error.Message, "secret raw body") || strings.Contains(job.Error.Message, "test-secret")) {
				t.Fatal("供应商秘密进入错误")
			}
			if test.status != 200 && job.Error != nil && (!strings.Contains(job.Error.Message, fmt.Sprintf("HTTP %d", test.status)) || !strings.Contains(job.Error.Message, "safe-request-1")) {
				t.Fatal("错误缺少安全诊断")
			}
			if calls.Load() != 1 {
				t.Fatalf("重复调用供应商: %d", calls.Load())
			}
		})
	}
}

func TestCredentialsNeverFollowRedirect(t *testing.T) {
	var received atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { received.Add(1); w.WriteHeader(200) }))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	_, status, err := callJSON(context.Background(), redirect.URL, "must-not-leak", map[string]string{"a": "b"}, 100)
	if err == nil || status != http.StatusTemporaryRedirect || received.Load() != 0 {
		t.Fatalf("凭据请求跟随重定向: status=%d received=%d err=%v", status, received.Load(), err)
	}
}

func TestCOSUploadOmitStorageClassAndVerifyHEAD(t *testing.T) {
	raw := tinyPNG()
	hash := sha256.Sum256(raw)
	obj := Object{Variant: "original", Key: "activities/trial/artworks/cos/original.png", SHA256: hex.EncodeToString(hash[:]), Bytes: int64(len(raw)), MIME: "image/png"}
	var puts, heads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			puts.Add(1)
			if r.Header.Get("x-cos-storage-class") != "" {
				t.Error("LHCOS上传设置了StorageClass")
			}
			if r.Header.Get("x-cos-meta-sha256") != obj.SHA256 {
				t.Error("SHA元数据缺失")
			}
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("x-cos-hash-crc64ecma", fmt.Sprint(crc64.Checksum(raw, crc64.MakeTable(crc64.ECMA))))
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method == http.MethodHead {
			heads.Add(1)
			w.Header().Set("Content-Length", fmt.Sprint(obj.Bytes))
			w.Header().Set("x-cos-meta-sha256", obj.SHA256)
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
	}))
	defer server.Close()
	storage := newCOSStorage(Snapshot{COSBucketURL: server.URL, COSSecretID: "test-id", COSSecretKey: "test-key"})
	if err := storage.Put(context.Background(), obj, raw); err != nil {
		if known, ok := err.(*Error); ok {
			t.Fatal(known.Code, known.Message)
		}
		t.Fatal(err)
	}
	if puts.Load() != 1 || heads.Load() != 1 {
		t.Fatalf("PUT/HEAD次数错误: %d/%d", puts.Load(), heads.Load())
	}
	link, err := storage.Sign(context.Background(), obj, time.Now().Add(time.Minute))
	if err != nil || !strings.Contains(link, "q-signature=") {
		t.Fatalf("COS签名失败: %v", err)
	}
}

func TestReviewKeepsStoredManifestAndSanitizesReason(t *testing.T) {
	for _, verdict := range []string{"PASS", "DENIED", "ERROR"} {
		t.Run(verdict, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/chat/completions" {
					t.Error("审核路径错误")
				}
				raw, _ := io.ReadAll(r.Body)
				if !bytes.Contains(raw, []byte("data:image/png;base64,")) {
					t.Error("审核缺少图片")
				}
				if verdict == "ERROR" {
					w.WriteHeader(503)
					return
				}
				content, _ := json.Marshal(Review{Verdict: verdict, Reason: "secret provider text"})
				_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": string(content)}}}})
			}))
			defer upstream.Close()
			cfg := testConfig(t)
			cfg.Snapshot.ReviewEnabled = true
			cfg.Snapshot.ReviewBaseURL = upstream.URL + "/v1"
			cfg.Snapshot.ReviewKey = "review-key"
			cfg.Snapshot.ReviewModel = "vision-model"
			s := newTestService(t, cfg)
			s.generateOverride = func(context.Context, Snapshot, Request) ([]byte, error) { return tinyPNG(), nil }
			s.Start(context.Background())
			requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/jobs/review", testRequest("图片审核")), http.StatusAccepted)
			job := awaitJob(t, s, "review", func(j Job) bool { return j.Phase == "COMPLETED" || j.Phase == "FAILED" })
			if job.Manifest == nil || job.Review == nil || job.Review.Verdict != verdict || strings.Contains(job.Review.Reason, "secret") {
				t.Fatalf("审核丢失对象事实或泄露原文: %+v", job)
			}
			if verdict == "ERROR" && job.Phase != "FAILED" {
				t.Fatal("审核错误未正确标记")
			}
		})
	}
}

func TestWorkerConcurrencyBoundedAtTwo(t *testing.T) {
	s := newTestService(t, testConfig(t))
	var active, maximum, calls atomic.Int32
	release := make(chan struct{})
	s.generateOverride = func(ctx context.Context, _ Snapshot, _ Request) ([]byte, error) {
		current := active.Add(1)
		calls.Add(1)
		for old := maximum.Load(); current > old && !maximum.CompareAndSwap(old, current); old = maximum.Load() {
		}
		defer active.Add(-1)
		select {
		case <-release:
			return tinyPNG(), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	s.Start(context.Background())
	for i := 0; i < 3; i++ {
		requireStatus(t, requestHTTP(s, http.MethodPut, fmt.Sprintf("/internal/jobs/bounded-%d", i), testRequest(fmt.Sprint(i))), http.StatusAccepted)
	}
	deadline := time.Now().Add(3 * time.Second)
	for calls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if calls.Load() != 2 {
		close(release)
		t.Fatalf("执行槽位异常: %d", calls.Load())
	}
	time.Sleep(100 * time.Millisecond)
	if calls.Load() != 2 || maximum.Load() != 2 {
		close(release)
		t.Fatal("超过2个并发生成")
	}
	close(release)
	awaitJob(t, s, "bounded-2", func(j Job) bool { return j.Phase == "COMPLETED" })
}

func TestRealFallbackRequiresPoolAndUsesActualImage(t *testing.T) {
	snapshot := Snapshot{GenerationMode: "huawei"}
	r := testRequest("图库")
	r.Source = "FALLBACK"
	if _, err := generate(context.Background(), snapshot, r); err == nil {
		t.Fatal("真实模式未配置图库仍生成测试图片")
	}
	snapshot.PoolDir = t.TempDir()
	raw := tinyPNG()
	if err := os.WriteFile(filepath.Join(snapshot.PoolDir, "real.png"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	actual, err := generate(context.Background(), snapshot, r)
	if err != nil || !bytes.Equal(actual, raw) {
		t.Fatalf("未使用指定实图: %v", err)
	}
}

func TestSwitchToCOSPreservesHistoricalMockObjectService(t *testing.T) {
	cfg := testConfig(t)
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !s.NeedsMockObjects() {
		t.Fatal("模拟模式未声明对象服务")
	}
	s.generateOverride = func(context.Context, Snapshot, Request) ([]byte, error) { return tinyPNG(), nil }
	s.Start(context.Background())
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/jobs/old-mock", testRequest("模拟模式旧作品")), http.StatusAccepted)
	awaitJob(t, s, "old-mock", func(j Job) bool { return j.Phase == "COMPLETED" })
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	cosCfg := cfg
	cosCfg.Snapshot.StorageMode = "cos"
	cosCfg.Snapshot.COSBucketURL = "https://bucket.example.test"
	cosCfg.Snapshot.COSBucket = "bucket-test"
	cosCfg.Snapshot.COSRegion = "ap-guangzhou"
	cosCfg.Snapshot.COSSecretID = "test-id"
	cosCfg.Snapshot.COSSecretKey = "test-key"
	restarted := newTestService(t, cosCfg)
	if !restarted.NeedsMockObjects() {
		t.Fatal("切换COS后关闭了历史模拟对象服务")
	}
	// 与cmd/server使用同一判断开监听，验证旧链接仍可由独立对象服务交付。
	objects := httptest.NewServer(restarted.ObjectHandler())
	defer objects.Close()
	links, err := restarted.links(context.Background(), "old-mock")
	if err != nil {
		t.Fatal(err)
	}
	link := strings.Replace(links.URLs["original"], cfg.Snapshot.ObjectPublicURL, objects.URL, 1)
	response, err := http.Get(link)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("历史对象直连失败: HTTP %d", response.StatusCode)
	}
	changedURL := cosCfg
	changedURL.Snapshot.ObjectPublicURL = "http://127.0.0.1:9999"
	if invalid, err := New(changedURL); err == nil {
		_ = invalid.Close()
		t.Fatal("旧模拟公开地址改变后静默启动")
	}
	// 新的纯COS实例保持单API服务，历史模拟任务才触发额外监听。
	cosCfg.DataDir = t.TempDir()
	pureCOS := newTestService(t, cosCfg)
	if pureCOS.NeedsMockObjects() {
		t.Fatal("纯COS实例误判历史模拟任务")
	}
}
