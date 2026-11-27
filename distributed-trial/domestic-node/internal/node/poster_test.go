package node

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

func posterConfig(t *testing.T) Config {
	t.Helper()
	cfg := testConfig(t)
	cfg.PosterFont = filepath.Join(t.TempDir(), "test.ttf")
	if err := os.WriteFile(cfg.PosterFont, goregular.TTF, 0600); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func completePosterJob(t *testing.T, s *Service, id string) Job {
	t.Helper()
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/jobs/"+id, testRequest("A botanical garden in warm sunlight")), http.StatusAccepted)
	r, err := s.store.claim(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	s.process(context.Background(), r)
	actual, err := s.store.get(context.Background(), id)
	if err != nil || actual.Job.Phase != "COMPLETED" {
		t.Fatalf("作品未完成: %+v %v", actual, err)
	}
	return actual.Job
}

func awaitPoster(t *testing.T, s *Service, id, status string) Poster {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	var last Poster
	for time.Now().Before(deadline) {
		r, err := s.store.getPoster(context.Background(), id)
		if err == nil {
			last = r.Poster
			if last.Status == status {
				return last
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("海报状态未达到%s: %+v", status, last)
	return last
}

func TestPosterConcurrentIdempotencyAndSignedPNG(t *testing.T) {
	s := newTestService(t, posterConfig(t))
	objects := httptest.NewServer(s.ObjectHandler())
	defer objects.Close()
	s.cfg.Snapshot.ObjectPublicURL = objects.URL
	var generations atomic.Int32
	s.generateOverride = func(context.Context, Snapshot, Request) ([]byte, error) {
		generations.Add(1)
		return tinyPNG(), nil
	}
	before := completePosterJob(t, s, "poster-once")
	requireStatus(t, requestHTTP(s, http.MethodGet, "/internal/jobs/poster-once/poster", nil), http.StatusNotFound)
	var group sync.WaitGroup
	for i := 0; i < 20; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			response := requestHTTP(s, http.MethodPost, "/internal/jobs/poster-once/poster", struct{}{})
			if response.Code != http.StatusAccepted {
				t.Errorf("并发受理失败: %d %s", response.Code, response.Body.String())
			}
		}()
	}
	group.Wait()
	var count int
	if err := s.store.db.QueryRow(`SELECT COUNT(*) FROM posters`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("幂等海报数量错误: %d %v", count, err)
	}
	requireStatus(t, requestHTTP(s, http.MethodPost, "/internal/jobs/poster-once/poster/links", struct{}{}), http.StatusConflict)
	s.Start(context.Background())
	poster := awaitPoster(t, s, "poster-once", "READY")
	if poster.Object == nil || poster.Object.Variant != "poster" || poster.Object.Key != "activities/trial/artworks/poster-once/poster-v1.png" || poster.Object.MIME != "image/png" || poster.Object.Width != 1200 || poster.Object.Height != 1600 {
		t.Fatalf("海报对象元数据错误: %+v", poster)
	}
	requireStatus(t, requestHTTP(s, http.MethodPost, "/internal/jobs/poster-once/poster", struct{}{}), http.StatusAccepted)
	after, err := s.store.get(context.Background(), "poster-once")
	if err != nil || !reflect.DeepEqual(before, after.Job) || generations.Load() != 1 {
		t.Fatalf("海报改变原任务或重复生图: calls=%d err=%v", generations.Load(), err)
	}
	state := requestHTTP(s, http.MethodGet, "/internal/jobs/poster-once/poster", nil)
	requireStatus(t, state, http.StatusOK)
	if strings.Contains(state.Body.String(), "base64") {
		t.Fatal("海报接口包含图片正文")
	}
	w := requestHTTP(s, http.MethodPost, "/internal/jobs/poster-once/poster/links", struct{}{})
	requireStatus(t, w, http.StatusOK)
	var links PosterLinks
	if err = json.Unmarshal(w.Body.Bytes(), &links); err != nil {
		t.Fatal(err)
	}
	if time.Until(links.ExpiresAt) < s.cfg.LinkTTL-2*time.Second || time.Until(links.ExpiresAt) > s.cfg.LinkTTL {
		t.Fatal("海报签名未沿用配置有效期")
	}
	response, err := http.Get(links.URL)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Disposition") != `attachment; filename="poster-v1.png"` {
		t.Fatalf("海报直连下载失败: HTTP %d", response.StatusCode)
	}
	decoded, err := png.Decode(bytes.NewReader(raw))
	hash := sha256.Sum256(raw)
	if err != nil || decoded.Bounds().Dx() != 1200 || decoded.Bounds().Dy() != 1600 || int64(len(raw)) != poster.Object.Bytes || hex.EncodeToString(hash[:]) != poster.Object.SHA256 {
		t.Fatalf("海报PNG或摘要无效: %v", err)
	}
	expired, _ := s.storage(s.cfg.Snapshot).Sign(context.Background(), *poster.Object, time.Now().Add(-time.Second))
	for _, invalid := range []string{expired, strings.Split(links.URL, "?")[0], links.URL + "tampered"} {
		response, err = http.Get(invalid)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusForbidden {
			t.Fatal("无效海报签名可读取")
		}
	}
	originalLinks, err := s.links(context.Background(), "poster-once")
	if err != nil || len(originalLinks.URLs) != 3 || originalLinks.URLs["poster"] != "" {
		t.Fatal("三图签名响应被海报改变")
	}
	unauthorized := httptest.NewRecorder()
	s.Handler().ServeHTTP(unauthorized, httptest.NewRequest(http.MethodGet, "/internal/jobs/poster-once/poster", nil))
	requireStatus(t, unauthorized, http.StatusUnauthorized)
}

func TestPosterUploadFailureRetryReusesStagingWithoutFont(t *testing.T) {
	s := newTestService(t, posterConfig(t))
	s.generateOverride = func(context.Context, Snapshot, Request) ([]byte, error) { return tinyPNG(), nil }
	before := completePosterJob(t, s, "poster-retry")
	flaky := &flakyStorage{base: s.storage(s.cfg.Snapshot)}
	flaky.fail.Store(true)
	s.storageOverride = func(Snapshot) objectStorage { return flaky }
	requireStatus(t, requestHTTP(s, http.MethodPost, "/internal/jobs/poster-retry/poster", struct{}{}), http.StatusAccepted)
	r, err := s.store.claimPoster(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	s.processPoster(context.Background(), r)
	failed := awaitPoster(t, s, "poster-retry", "ERROR")
	if failed.Object == nil || failed.Error == nil || strings.Contains(failed.Error.Message, "secret-url") {
		t.Fatalf("上传失败未保留安全重试信息: %+v", failed)
	}
	s.posterFont = nil
	flaky.fail.Store(false)
	requireStatus(t, requestHTTP(s, http.MethodPost, "/internal/jobs/poster-retry/poster", struct{}{}), http.StatusAccepted)
	r, err = s.store.claimPoster(context.Background())
	if err != nil || r.Poster.Status != "UPLOADING" {
		t.Fatalf("上传重试重新进入渲染: %+v %v", r, err)
	}
	s.processPoster(context.Background(), r)
	ready := awaitPoster(t, s, "poster-retry", "READY")
	if !reflect.DeepEqual(failed.Object, ready.Object) || flaky.puts.Load() != 2 {
		t.Fatal("上传重试改变暂存海报或调用次数")
	}
	after, _ := s.store.get(context.Background(), "poster-retry")
	if !reflect.DeepEqual(before, after.Job) {
		t.Fatal("海报失败重试改变原任务")
	}
}

func TestPosterRecoveryRenderingAndUploading(t *testing.T) {
	for _, stage := range []string{"RENDERING", "UPLOADING"} {
		t.Run(stage, func(t *testing.T) {
			cfg := posterConfig(t)
			s, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			s.generateOverride = func(context.Context, Snapshot, Request) ([]byte, error) { return tinyPNG(), nil }
			before := completePosterJob(t, s, "recover-poster")
			if _, err = s.store.enqueuePoster(context.Background(), "recover-poster", true); err != nil {
				t.Fatal(err)
			}
			r, err := s.store.claimPoster(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			var staged *Object
			if stage == "UPLOADING" {
				flaky := &flakyStorage{base: s.storage(cfg.Snapshot)}
				flaky.fail.Store(true)
				s.storageOverride = func(Snapshot) objectStorage { return flaky }
				s.processPoster(context.Background(), r)
				failed, _ := s.store.getPoster(context.Background(), "recover-poster")
				failed.Poster.Status, failed.Poster.Error, failed.Claimed = "UPLOADING", nil, true
				staged = failed.Poster.Object
				if err = s.store.savePoster(failed); err != nil {
					t.Fatal(err)
				}
				// 字体缺失仍可完成已暂存海报的上传恢复。
				cfg.PosterFont = ""
			}
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
			restarted := newTestService(t, cfg)
			restarted.generateOverride = func(context.Context, Snapshot, Request) ([]byte, error) {
				t.Error("海报恢复调用了AI生图")
				return nil, fmt.Errorf("unexpected generation")
			}
			pending, err := restarted.store.getPoster(context.Background(), "recover-poster")
			if err != nil || pending.Claimed || pending.Poster.Status == "RENDERING" {
				t.Fatalf("海报恢复状态错误: %+v %v", pending, err)
			}
			restarted.Start(context.Background())
			ready := awaitPoster(t, restarted, "recover-poster", "READY")
			if staged != nil && !reflect.DeepEqual(staged, ready.Object) {
				t.Fatal("上传恢复未复用暂存对象")
			}
			after, _ := restarted.store.get(context.Background(), "recover-poster")
			if !reflect.DeepEqual(before, after.Job) {
				t.Fatal("海报恢复改变原任务")
			}
		})
	}
}

func TestPosterRejectsUnapprovedAndMissingFont(t *testing.T) {
	s := newTestService(t, testConfig(t))
	s.generateOverride = func(context.Context, Snapshot, Request) ([]byte, error) { return tinyPNG(), nil }
	completePosterJob(t, s, "font-missing")
	response := requestHTTP(s, http.MethodPost, "/internal/jobs/font-missing/poster", struct{}{})
	requireStatus(t, response, http.StatusServiceUnavailable)
	if !strings.Contains(response.Body.String(), "POSTER_FONT_UNAVAILABLE") {
		t.Fatal("缺失字体错误不明确")
	}
	requireStatus(t, requestHTTP(s, http.MethodPost, "/internal/jobs/missing/poster", struct{}{}), http.StatusNotFound)
	for _, verdict := range []string{"DENIED", "ERROR", ""} {
		r, _ := s.store.get(context.Background(), "font-missing")
		r.Job.Review = &Review{Verdict: verdict}
		if err := s.store.save(r); err != nil {
			t.Fatal(err)
		}
		requireStatus(t, requestHTTP(s, http.MethodPost, "/internal/jobs/font-missing/poster", struct{}{}), http.StatusConflict)
	}
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/jobs/queued/poster", struct{}{}), http.StatusMethodNotAllowed)
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/jobs/queued", testRequest("queued")), http.StatusAccepted)
	requireStatus(t, requestHTTP(s, http.MethodPost, "/internal/jobs/queued/poster", struct{}{}), http.StatusConflict)
	// 缺字体只阻止海报受理，原图片生成与交付保持可用。
	r, _ := s.store.claim(context.Background())
	s.process(context.Background(), r)
	if _, err := s.links(context.Background(), "queued"); err != nil {
		t.Fatal(err)
	}
}

func TestPosterStorageFallbackAndHashValidation(t *testing.T) {
	s := newTestService(t, posterConfig(t))
	s.generateOverride = func(context.Context, Snapshot, Request) ([]byte, error) { return tinyPNG(), nil }
	job := completePosterJob(t, s, "source-read")
	for _, obj := range job.Manifest.Objects {
		if obj.Variant == "thumbnail" {
			continue
		}
		if err := os.WriteFile(filepath.Join(s.cfg.DataDir, "staging", filepath.FromSlash(obj.Key)), []byte("damaged stage"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	record, _ := s.store.get(context.Background(), "source-read")
	if _, err := s.posterSource(context.Background(), record, s.storage(s.cfg.Snapshot)); err != nil {
		t.Fatal("私有对象回退读取失败", err)
	}
	var restore Object
	var restoreRaw []byte
	for _, obj := range job.Manifest.Objects {
		if obj.Variant == "thumbnail" {
			continue
		}
		file := filepath.Join(s.cfg.DataDir, "objects", filepath.FromSlash(obj.Key))
		if obj.Variant == "display" {
			restore, restoreRaw = obj, mustReadTestFile(t, file)
		}
		if err := os.WriteFile(file, bytes.Repeat([]byte{0}, int(obj.Bytes)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.posterSource(context.Background(), record, s.storage(s.cfg.Snapshot)); err == nil {
		t.Fatal("摘要不符的私有对象被用于海报")
	}
	requireStatus(t, requestHTTP(s, http.MethodPost, "/internal/jobs/source-read/poster", struct{}{}), http.StatusAccepted)
	r, _ := s.store.claimPoster(context.Background())
	s.processPoster(context.Background(), r)
	failed := awaitPoster(t, s, "source-read", "ERROR")
	if failed.Object != nil || failed.Error == nil || failed.Error.Code != "POSTER_SOURCE_UNAVAILABLE" {
		t.Fatalf("读取失败状态错误: %+v", failed)
	}
	if err := os.WriteFile(filepath.Join(s.cfg.DataDir, "objects", filepath.FromSlash(restore.Key)), restoreRaw, 0600); err != nil {
		t.Fatal(err)
	}
	requireStatus(t, requestHTTP(s, http.MethodPost, "/internal/jobs/source-read/poster", struct{}{}), http.StatusAccepted)
	r, _ = s.store.claimPoster(context.Background())
	s.processPoster(context.Background(), r)
	awaitPoster(t, s, "source-read", "READY")
}

func mustReadTestFile(t *testing.T, file string) []byte {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestCOSPrivateReadVerifiesContent(t *testing.T) {
	raw := tinyPNG()
	hash := sha256.Sum256(raw)
	obj := Object{Variant: "display", Key: "activities/trial/artworks/private/display.png", SHA256: hex.EncodeToString(hash[:]), Bytes: int64(len(raw))}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/"+obj.Key || !strings.Contains(r.Header.Get("Authorization"), "q-signature=") {
			t.Error("私有读取没有使用固定COS连接和鉴权")
		}
		_, _ = w.Write(raw)
	}))
	defer server.Close()
	storage := newCOSStorage(Snapshot{COSBucketURL: server.URL, COSSecretID: "test-id", COSSecretKey: "test-key"})
	actual, err := storage.Get(context.Background(), obj)
	if err != nil || !bytes.Equal(raw, actual) {
		t.Fatalf("COS私有读取失败: %v", err)
	}
	for _, invalid := range []Object{
		{Key: obj.Key, SHA256: strings.Repeat("0", 64), Bytes: obj.Bytes},
		{Key: obj.Key, SHA256: obj.SHA256, Bytes: obj.Bytes - 1},
		{Key: obj.Key, SHA256: obj.SHA256, Bytes: maxImageBytes + 1},
		{Key: "https://arbitrary.invalid/image.png", SHA256: obj.SHA256, Bytes: obj.Bytes},
	} {
		if _, err := storage.Get(context.Background(), invalid); err == nil {
			t.Fatal("非法对象读取通过校验")
		}
	}
}

func TestPosterTextFitsThreeLines(t *testing.T) {
	parsed, err := opentype.Parse(goregular.TTF)
	if err != nil {
		t.Fatal(err)
	}
	face, err := opentype.NewFace(parsed, &opentype.FaceOptions{Size: 28, DPI: 72})
	if err != nil {
		t.Fatal(err)
	}
	defer face.Close()
	lines := posterTextLines(face, strings.Repeat("creative garden ", 100), 1040, 3)
	if len(lines) != 3 || !strings.HasSuffix(lines[2], "…") {
		t.Fatalf("提示词截断错误: %+v", lines)
	}
	for _, line := range lines {
		if font.MeasureString(face, line) > fixed.I(1040) {
			t.Fatal("提示词超出版心")
		}
	}
}

// TestPosterChineseFont 可用部署字体执行真实中文排版，并按需保留视觉验收PNG。
func TestPosterChineseFont(t *testing.T) {
	file := os.Getenv("TRIAL_TEST_POSTER_FONT")
	if file == "" {
		t.Skip("设置TRIAL_TEST_POSTER_FONT后验证部署中文字体")
	}
	parsed, err := loadPosterFont(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, character := range "缪斯与算法" {
		glyph, err := parsed.GlyphIndex(nil, character)
		if err != nil || glyph == 0 {
			t.Fatalf("字体缺少中文字符%q", character)
		}
	}
	art, _, err := decodeImage(mockImage("中文海报验收"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := renderPoster(art, Request{Prompt: "校园里的几何花园，阳光穿过银杏与玻璃，植物标本和温柔的算法在此相遇。" + strings.Repeat("让灵感继续生长。", 25), Source: "AI"}, "poster-chinese-verification", parsed)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = decodeImage(raw); err != nil {
		t.Fatal(err)
	}
	if output := os.Getenv("TRIAL_TEST_POSTER_OUTPUT"); output != "" {
		if err = writeDurable(output, raw); err != nil {
			t.Fatal(err)
		}
	}
}
