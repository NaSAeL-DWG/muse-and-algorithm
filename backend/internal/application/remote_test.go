package application

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ai-gallery/backend/internal/ai"
	"ai-gallery/backend/internal/domestic"
	"ai-gallery/backend/internal/media"
)

func nodeManifest(id string) domestic.Manifest {
	raw := testPNG()
	hash := sha256.Sum256(raw)
	objects := []domestic.Object{}
	for _, variant := range []string{"original", "display", "thumbnail"} {
		objects = append(objects, domestic.Object{Variant: variant, Key: "formal/" + id + "/" + variant + ".png", SHA256: hex.EncodeToString(hash[:]), Bytes: int64(len(raw)), MIME: "image/png", Width: 96, Height: 96})
	}
	return domestic.Manifest{Bucket: "private-bucket", Region: "ap-shanghai", Objects: objects}
}

func attachNode(t *testing.T, a *App, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer node-test-token-at-least-24-chars" {
			t.Error("国内节点请求没有固定令牌")
		}
		w.Header().Set("Content-Type", "application/json")
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	client, err := domestic.New(server.URL, "node-test-token-at-least-24-chars")
	if err != nil {
		t.Fatal(err)
	}
	a.options.Node = client
	a.options.Generate = func(context.Context, ai.Config, string) ([]byte, string, error) {
		t.Error("远程任务调用了主节点绘图")
		return nil, "", errors.New("unexpected generation")
	}
	a.options.Moderate = func(_ context.Context, _ ai.Config, _ string, image []byte) (ai.Decision, error) {
		if len(image) > 0 {
			t.Error("主节点收到了图片审核字节")
		}
		return ai.Decision{Allowed: true}, nil
	}
	a.options.DefaultAI.APIKey = "test-provider-key"
	return server
}

func remoteJob(id, source, verdict string) domestic.Job {
	manifest := nodeManifest(id)
	return domestic.Job{ID: id, AssetID: id, Source: source, Phase: "COMPLETED", ResultVersion: 3, Manifest: &manifest, Review: &domestic.Review{Verdict: verdict, Reason: "国内图片检查结论", Attempts: 1}, CreatedAt: time.Now().UTC()}
}

func TestRemoteManifestConsumesQuotaAndOutputReviewReusesImage(t *testing.T) {
	a, input, session := fullFixture(t)
	setConfigs(t, a, func(_ *GenerationConfig, mod *ModerationConfig) { mod.Postcheck.AIEnabled = true })
	var submissions, reviews atomic.Int32
	attachNode(t, a, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/internal/v1/jobs/") {
			id := strings.TrimPrefix(r.URL.Path, "/internal/v1/jobs/")
			if r.Method == "PUT" {
				submissions.Add(1)
				var request map[string]any
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
				}
				if request["finalPrompt"] == "" {
					t.Error("没有固定绘图提示词")
				}
			}
			json.NewEncoder(w).Encode(remoteJob(id, "AI", "DENIED"))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/internal/v1/reviews/") {
			reviews.Add(1)
			transient, passed := "UPSTREAM_ERROR", "PASS"
			json.NewEncoder(w).Encode(domestic.ReviewRun{Status: "COMPLETED", Review: &domestic.Review{Verdict: "PASS", Reason: "图片复审通过", Attempts: 2, AttemptRecords: []domestic.Attempt{{AttemptNumber: 1, ErrorCode: &transient, LatencyMS: 10, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}, {AttemptNumber: 2, Verdict: &passed, ProviderRequestID: "remote-review-request", LatencyMS: 12, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}}}})
			return
		}
		t.Errorf("意外节点路径 %s", r.URL.Path)
	})
	id, err := a.Submit(context.Background(), session, "remote-denied", input)
	if err != nil {
		t.Fatal(err)
	}
	job := runSubmitted(t, a, id)
	if job.Artwork == nil || job.Artwork.Status != "DENIED" || job.Artwork.MediaMode != "remote" {
		t.Fatalf("远程结论未落库: %+v", job)
	}
	var state string
	if err := a.DB.QueryRow(`SELECT state FROM generation_quota_jobs WHERE job_id=?`, id).Scan(&state); err != nil || state != "CONSUMED" {
		t.Fatalf("有效图应消费一次: %s %v", state, err)
	}
	art := job.Artwork
	_, err = a.Review(context.Background(), ReviewInput{Stage: "OUTPUT", TargetID: art.ID, ExpectedVersion: art.StateVersion, Reason: "规则复核"}, "remote-review", "admin")
	if err != nil {
		t.Fatal(err)
	}
	job = runSubmitted(t, a, id)
	if job.Artwork.Status != "APPROVED" || submissions.Load() != 1 || reviews.Load() != 1 {
		t.Fatalf("输出复审重复绘图或没有发布: %+v submissions=%d reviews=%d", job, submissions.Load(), reviews.Load())
	}
	var count int
	a.DB.QueryRow(`SELECT count(*) FROM artworks WHERE job_id=?`, id).Scan(&count)
	if count != 1 {
		t.Fatalf("作品重复入库: %d", count)
	}
	var runID string
	if err := a.DB.QueryRow(`SELECT id FROM moderation_runs WHERE job_id=? AND check_kind='IMAGE_AI' ORDER BY started_at DESC LIMIT 1`, id).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	run, err := a.Run(context.Background(), runID)
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Attempts) != 2 || run.Attempts[0].ErrorCode == nil || *run.Attempts[0].ErrorCode != "UPSTREAM_ERROR" || run.Attempts[1].ProviderRequestID != "remote-review-request" || run.Attempts[1].LatencyMS != 12 {
		t.Fatalf("国内逐次审核记录未完整导入: %+v", run.Attempts)
	}
	if _, err := os.Stat(a.Media.Root); !os.IsNotExist(err) {
		t.Fatalf("远程任务在主节点创建了媒体目录: %v", err)
	}
	var event string
	if err := a.DB.QueryRow(`SELECT payload FROM publication_events WHERE artwork_id=?`, art.ID).Scan(&event); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(event, "https://") || strings.Contains(event, "signature") || !strings.Contains(event, "/api/artworks/") {
		t.Fatalf("事件没有使用稳定媒体路径: %s", event)
	}
}

func TestRemoteUnknownRecoveryKeepsReservationAndNeverRegenerates(t *testing.T) {
	a, input, session := fullFixture(t)
	var recovered atomic.Bool
	var confirms atomic.Int32
	attachNode(t, a, func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/internal/v1/jobs/")
		if strings.HasSuffix(id, "/recover") {
			var action map[string]string
			json.NewDecoder(r.Body).Decode(&action)
			if action["action"] == "RETRY_DOWNLOAD" {
				recovered.Store(true)
			} else {
				confirms.Add(1)
			}
			json.NewEncoder(w).Encode(map[string]bool{"ok": true})
			return
		}
		if recovered.Load() {
			json.NewEncoder(w).Encode(remoteJob(id, "AI", "SKIPPED"))
			return
		}
		json.NewEncoder(w).Encode(domestic.Job{ID: id, AssetID: id, Source: "AI", Phase: "UNKNOWN", ResultVersion: 2, CanRecover: true})
	})
	id, err := a.Submit(context.Background(), session, "unknown-remote", input)
	if err != nil {
		t.Fatal(err)
	}
	job := runSubmitted(t, a, id)
	if job.Status != "UNKNOWN" || !job.CanRecover {
		t.Fatalf("应保留可恢复未知任务: %+v", job)
	}
	var state string
	a.DB.QueryRow(`SELECT state FROM generation_quota_jobs WHERE job_id=?`, id).Scan(&state)
	if state != "RESERVED" {
		t.Fatalf("未知结果丢失预占: %s", state)
	}
	if err := a.RecoverResult(context.Background(), id, "供应商已有结果可恢复", job.StateVersion, "admin"); err != nil {
		t.Fatal(err)
	}
	job = runSubmitted(t, a, id)
	if job.Artwork == nil || job.Artwork.Status != "APPROVED" || confirms.Load() != 0 {
		t.Fatalf("国内结果恢复失败: %+v", job)
	}
	a.DB.QueryRow(`SELECT state FROM generation_quota_jobs WHERE job_id=?`, id).Scan(&state)
	if state != "CONSUMED" {
		t.Fatalf("恢复有效结果未消费: %s", state)
	}
}

func TestRemoteRestartResumesDomesticJob(t *testing.T) {
	a, input, session := fullFixture(t)
	var completed atomic.Bool
	accepted := make(chan struct{}, 1)
	attachNode(t, a, func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/internal/v1/jobs/")
		if completed.Load() {
			json.NewEncoder(w).Encode(remoteJob(id, "AI", "SKIPPED"))
			return
		}
		json.NewEncoder(w).Encode(domestic.Job{ID: id, Source: "AI", Phase: "GENERATING", ResultVersion: 1})
		select {
		case accepted <- struct{}{}:
		default:
		}
	})
	id, err := a.Submit(context.Background(), session, "restart-remote", input)
	if err != nil {
		t.Fatal(err)
	}
	job, err := a.claim(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.ctx = ctx
	done := make(chan error, 1)
	go func() { done <- a.process(job) }()
	<-accepted
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("停止未保留阶段: %v", err)
	}
	completed.Store(true)
	if err := a.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		current, err := a.Job(context.Background(), id, "", true)
		if err != nil {
			t.Fatal(err)
		}
		if current.Artwork != nil && current.Artwork.Status == "APPROVED" {
			return
		}
		if current.Status == "UNKNOWN" {
			t.Fatalf("已持久化国内任务被误判UNKNOWN: %+v", current)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("重启没有接续国内持久化任务")
}

func TestMediaMigrationResumesIndexAndArchivesOriginals(t *testing.T) {
	a, input, session := fullFixture(t)
	id, err := a.Submit(context.Background(), session, "legacy-local", input)
	if err != nil {
		t.Fatal(err)
	}
	job := runSubmitted(t, a, id)
	old := job.Artwork.Asset
	review := media.PoolReview{Allowed: true, CheckedBy: "admin", Method: "ADMIN_MATERIAL_REVIEW", PolicyVersion: "salon-v1", Reason: "预先检查通过", CheckedAt: time.Now().UTC()}
	if err := a.Media.AddToPool(context.Background(), old, review); err != nil {
		t.Fatal(err)
	}
	var uploads atomic.Int32
	attachNode(t, a, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/content") {
			t.Errorf("意外节点路径 %s", r.URL.Path)
		}
		uploads.Add(1)
		raw, err := io.ReadAll(r.Body)
		if err != nil || string(raw) != string(testPNG()) {
			t.Error("迁移原图字节不一致")
		}
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/internal/v1/assets/"), "/content")
		json.NewEncoder(w).Encode(domestic.Asset{ID: id, Kind: "MIGRATION", Manifest: nodeManifest(id), CreatedAt: time.Now().UTC()})
	})
	report, err := a.MigrateMedia(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if report.Uploaded != 1 || uploads.Load() != 1 {
		t.Fatalf("共享图片未按一次迁移: %+v", report)
	}
	if _, err := a.Media.Path(old.OriginalPath); err != nil {
		t.Fatalf("索引提交前丢失了旧原图: %v", err)
	}
	report, err = a.MigrateMedia(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if report.Uploaded != 0 || uploads.Load() != 1 || report.Archived != 1 {
		t.Fatalf("恢复迁移重复上传或没有归档: %+v", report)
	}
	if _, err := os.Stat(filepath.Join(a.Media.Root, ".deletedfiles", "migrated", old.ID, "original.png")); err != nil {
		t.Fatalf("旧原图没有归档保留: %v", err)
	}
	art, err := a.Artwork(context.Background(), job.Artwork.ID, false)
	if err != nil || art.Asset.RemoteID == "" {
		t.Fatalf("迁移后作品不可访问: %+v %v", art, err)
	}
	pool, err := a.ListPool(context.Background())
	if err != nil || len(pool) != 1 || pool[0].Asset.RemoteID == "" {
		t.Fatalf("迁移后图库丢失: %+v %v", pool, err)
	}
}

func TestRemoteManifestRejectsUnsafeKeys(t *testing.T) {
	for _, key := range []string{"../original.png", "formal/../original.png", "https://bucket/image", "formal/image?secret=1", "formal/%2e%2e/image", "formal\\image"} {
		manifest := nodeManifest("safe")
		manifest.Objects[0].Key = key
		if _, err := remoteAsset("asset", &manifest, time.Now()); err == nil {
			t.Errorf("接受了不安全对象key %s", key)
		}
	}
}

func TestRemoteArchiveKeepsHistoryAndOnlyStoresMetadata(t *testing.T) {
	a, input, session := fullFixture(t)
	attachNode(t, a, func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/internal/v1/jobs/")
		json.NewEncoder(w).Encode(remoteJob(id, "AI", "SKIPPED"))
	})
	id, err := a.Submit(context.Background(), session, "archive-remote", input)
	if err != nil {
		t.Fatal(err)
	}
	job := runSubmitted(t, a, id)
	activity, err := a.Activity(context.Background(), input.ActivityID, true)
	if err != nil {
		t.Fatal(err)
	}
	ended := "ENDED"
	activity, err = a.SaveActivity(context.Background(), activity.ID, ActivityInput{Status: &ended, ExpectedVersion: activity.StateVersion}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	archiveID, err := a.Archive(context.Background(), activity.ID, "活动留档", "admin", activity.StateVersion)
	if err != nil {
		t.Fatal(err)
	}
	var manifest string
	if err := a.DB.QueryRow(`SELECT manifest FROM archive_records WHERE id=?`, archiveID).Scan(&manifest); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(manifest, `"storage":"REMOTE"`) || !strings.Contains(manifest, `"remoteManifest"`) || strings.Contains(manifest, "signature=") {
		t.Fatalf("远程归档没有保留稳定对象索引: %s", manifest)
	}
	if _, err := a.Artwork(context.Background(), job.Artwork.ID, false); err != nil {
		t.Fatalf("归档破坏了公开历史作品: %v", err)
	}
	if _, err := os.Stat(a.Media.Root); !os.IsNotExist(err) {
		t.Fatalf("远程归档写入了本地媒体目录: %v", err)
	}
}

func TestExternalQRURLStaysOnCDNThroughSaveMigrationAndPoster(t *testing.T) {
	a, input, session := fullFixture(t)
	var imports atomic.Int32
	var posterQRURL, posterID string
	attachNode(t, a, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/internal/v1/assets/") {
			imports.Add(1)
			t.Error("外部二维码被导入国内资产")
			w.WriteHeader(502)
			json.NewEncoder(w).Encode(map[string]string{"code": "IMAGE_DOWNLOAD_FAILED"})
			return
		}
		if strings.HasPrefix(r.URL.Path, "/internal/v1/posters/") {
			var request map[string]any
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
			}
			posterQRURL, _ = request["qrUrl"].(string)
			posterID = r.URL.Path
			json.NewEncoder(w).Encode(domestic.Poster{Status: "QUEUED"})
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/internal/v1/jobs/")
		json.NewEncoder(w).Encode(remoteJob(id, "AI", "SKIPPED"))
	})
	activity, err := a.Activity(context.Background(), input.ActivityID, true)
	if err != nil {
		t.Fatal(err)
	}
	qrURL := "https://existing-cdn.example/qr.png?version=campus"
	empty := ""
	activity, err = a.SaveActivity(context.Background(), activity.ID, ActivityInput{QRURL: &qrURL, QRAssetID: &empty, ExpectedVersion: activity.StateVersion}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if activity.QRURL != qrURL || activity.QRAssetID != "" || imports.Load() != 0 {
		t.Fatalf("二维码链接未原样保留: %+v", activity)
	}
	if _, err := a.MigrateMedia(context.Background(), true); err != nil {
		t.Fatalf("旧CDN二维码阻止媒体迁移: %v", err)
	}
	activity, err = a.Activity(context.Background(), activity.ID, true)
	if err != nil || activity.QRURL != qrURL || activity.QRAssetID != "" || imports.Load() != 0 {
		t.Fatalf("迁移改变了既有CDN配置: %+v %v", activity, err)
	}
	id, err := a.Submit(context.Background(), session, "cdn-qr-poster", input)
	if err != nil {
		t.Fatal(err)
	}
	job := runSubmitted(t, a, id)
	if _, err := a.Poster(context.Background(), job.Artwork.ID, false, true); err != nil {
		t.Fatal(err)
	}
	if posterQRURL != qrURL || posterID == "" {
		t.Fatalf("海报快照没有传递既有CDN二维码: %s %s", posterQRURL, posterID)
	}
	firstPoster := posterID
	qrURL = "https://existing-cdn.example/new-qr.png"
	activity, err = a.SaveActivity(context.Background(), activity.ID, ActivityInput{QRURL: &qrURL, ExpectedVersion: activity.StateVersion}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Poster(context.Background(), job.Artwork.ID, false, true); err != nil {
		t.Fatal(err)
	}
	if posterQRURL != qrURL || posterID == firstPoster || imports.Load() != 0 {
		t.Fatal("二维码链接变化没有创建新的海报快照")
	}
	asset := media.Asset{ID: "checked-qr", RemoteID: "checked-qr"}
	if _, err := a.DB.Exec(`INSERT INTO remote_media(id,kind,asset_json,created_at)VALUES(?,'POOL',?,?)`, asset.ID, encode(asset), now()); err != nil {
		t.Fatal(err)
	}
	_, err = a.SaveActivity(context.Background(), activity.ID, ActivityInput{QRURL: &qrURL, QRAssetID: &asset.ID, ExpectedVersion: activity.StateVersion}, "admin")
	requireAPI(t, err, "INVALID_QR_SOURCE")
	activity, err = a.SaveActivity(context.Background(), activity.ID, ActivityInput{QRAssetID: &asset.ID, ExpectedVersion: activity.StateVersion}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if activity.QRURL != "" || activity.QRAssetID != asset.ID {
		t.Fatal("上传二维码模式未与CDN链接互斥")
	}
}
