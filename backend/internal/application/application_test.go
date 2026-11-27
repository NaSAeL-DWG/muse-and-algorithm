package application

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ai-gallery/backend/internal/ai"
	"ai-gallery/backend/internal/media"
	"ai-gallery/backend/internal/store"
	"ai-gallery/backend/migrations"
	"github.com/pressly/goose/v3"
	"golang.org/x/crypto/bcrypt"
)

func fullFixture(t *testing.T) (*App, GenerationInput, Session) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	db, err := store.Open(ctx, filepath.Join(dir, "gallery.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, migrations.Files)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatal(err)
	}
	hash, _ := bcrypt.GenerateFromPassword([]byte("test-password-long"), bcrypt.MinCost)
	a, err := New(db, Options{MediaRoot: filepath.Join(dir, "media"), MasterKey: make([]byte, 32), PasswordHash: hash, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Generate: func(context.Context, ai.Config, string) ([]byte, string, error) { return testPNG(), "image/png", nil }, Moderate: func(context.Context, ai.Config, string, []byte) (ai.Decision, error) {
		return ai.Decision{Allowed: true, Reason: "通过"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	a.ctx = ctx
	name := "校园沙龙"
	activity, err := a.SaveActivity(ctx, "", ActivityInput{Name: &name}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	status := "OPEN"
	visible := true
	activity, err = a.SaveActivity(ctx, activity.ID, ActivityInput{Status: &status, PublicVisible: &visible, ExpectedVersion: activity.StateVersion}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	styleName := "水彩"
	template := "水彩：{{prompt}}"
	style, err := a.SaveStyle(ctx, "", StyleInput{ActivityID: activity.ID, Name: &styleName, PromptTemplate: &template}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	_, session, err := a.Session(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	setConfigs(t, a, func(gen *GenerationConfig, mod *ModerationConfig) {
		gen.Source = "AI"
		mod.BaseURL = "https://test.invalid/v1"
		mod.Model = "review-test"
		mod.KeyCipher = "env"
		mod.RetryDelaysMS = []int{0, 0, 0}
	})
	return a, GenerationInput{ActivityID: activity.ID, StyleID: style.ID, Nickname: "小林", Prompt: "秋日校园图书馆"}, session
}

func setConfigs(t *testing.T, a *App, change func(*GenerationConfig, *ModerationConfig)) {
	t.Helper()
	gen, mod, _, err := a.activeConfigs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	change(&gen, &mod)
	if _, err := a.DB.Exec(`UPDATE config_versions SET document=? WHERE id=?`, encode(gen), gen.ConfigVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := a.DB.Exec(`UPDATE config_versions SET document=? WHERE id=?`, encode(mod), mod.ConfigVersion); err != nil {
		t.Fatal(err)
	}
}
func runSubmitted(t *testing.T, a *App, id string) Job {
	t.Helper()
	job, err := a.claim(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if job.ID != id {
		t.Fatalf("领取其他任务: %s", job.ID)
	}
	if err := a.process(job); err != nil {
		t.Fatal(err)
	}
	a.DB.Exec(`UPDATE jobs SET lease_token=NULL,lease_until=NULL WHERE id=?`, id)
	value, err := a.Job(context.Background(), id, "", true)
	if err != nil {
		t.Fatal(err)
	}
	return value
}
func requireAPI(t *testing.T, err error, code string) {
	t.Helper()
	var api *APIError
	if !errors.As(err, &api) || api.Code != code {
		t.Fatalf("期望%s，实际%v", code, err)
	}
}

func TestEightModerationSwitchCombinations(t *testing.T) {
	for mask := 0; mask < 8; mask++ {
		t.Run(string(rune('0'+mask)), func(t *testing.T) {
			a, input, session := fullFixture(t)
			var preCalls, postCalls atomic.Int32
			a.options.Moderate = func(_ context.Context, _ ai.Config, text string, image []byte) (ai.Decision, error) {
				if len(image) > 0 {
					postCalls.Add(1)
				} else {
					preCalls.Add(1)
				}
				return ai.Decision{Allowed: true, Reason: "通过"}, nil
			}
			setConfigs(t, a, func(_ *GenerationConfig, mod *ModerationConfig) {
				mod.Precheck.KeywordEnabled = mask&1 != 0
				mod.Precheck.AIEnabled = mask&2 != 0
				mod.Postcheck.AIEnabled = mask&4 != 0
			})
			id, err := a.Submit(context.Background(), session, "switch-test", input)
			if err != nil {
				t.Fatal(err)
			}
			job := runSubmitted(t, a, id)
			if job.Artwork == nil || job.Artwork.Status != "APPROVED" {
				t.Fatalf("应自动发布: %+v", job)
			}
			if preCalls.Load() != int32((mask>>1)&1) || postCalls.Load() != int32((mask>>2)&1) {
				t.Fatal("开关未控制实际AI调用")
			}
			runs, _, err := a.Runs(context.Background(), input.ActivityID, "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			if len(runs) != 3 {
				t.Fatalf("每个检查都应留痕: %d", len(runs))
			}
			for _, run := range runs {
				enabled := run.CheckKind == "KEYWORD" && mask&1 != 0 || run.CheckKind == "PROMPT_AI" && mask&2 != 0 || run.CheckKind == "IMAGE_AI" && mask&4 != 0
				if run.Verdict == nil || enabled && *run.Verdict != "PASS" || !enabled && *run.Verdict != "SKIPPED" {
					t.Fatalf("检查记录与快照不符: %+v", run)
				}
			}
		})
	}
}

func TestSubmissionIdempotencyCapacityAndVisibility(t *testing.T) {
	a, input, session := fullFixture(t)
	setConfigs(t, a, func(gen *GenerationConfig, _ *ModerationConfig) { gen.QueueLimit = 1 })
	id, err := a.Submit(context.Background(), session, "same", input)
	if err != nil {
		t.Fatal(err)
	}
	repeated, err := a.Submit(context.Background(), session, "same", input)
	if err != nil || repeated != id {
		t.Fatalf("幂等失败: %s %v", repeated, err)
	}
	changed := input
	changed.Prompt = "另一份描述"
	_, err = a.Submit(context.Background(), session, "same", changed)
	requireAPI(t, err, "IDEMPOTENCY_CONFLICT")
	_, err = a.Submit(context.Background(), session, "parallel", input)
	requireAPI(t, err, "SESSION_BUSY")
	_, other, _ := a.Session(context.Background(), "")
	_, err = a.Submit(context.Background(), other, "capacity", input)
	requireAPI(t, err, "QUEUE_FULL")
	_, err = a.Job(context.Background(), id, other.Hash, false)
	requireAPI(t, err, "NOT_FOUND")
	job := runSubmitted(t, a, id)
	art := *job.Artwork
	snapshot, err := a.Sync(context.Background(), input.ActivityID, "")
	if err != nil {
		t.Fatal(err)
	}
	cursor := snapshot["cursor"].(string)
	withdrawn, err := a.ManageArtwork(context.Background(), art.ID, "withdraw", "测试撤展", "", art.StateVersion, "admin")
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Artwork(context.Background(), art.ID, false)
	requireAPI(t, err, "NOT_FOUND")
	restored, err := a.ManageArtwork(context.Background(), art.ID, "restore", "测试误撤", "", withdrawn.StateVersion, "admin")
	if err != nil {
		t.Fatal(err)
	}
	first, err := a.ManageArtwork(context.Background(), art.ID, "reveal", "", "reveal-key", restored.StateVersion, "admin")
	if err != nil {
		t.Fatal(err)
	}
	second, err := a.ManageArtwork(context.Background(), art.ID, "reveal", "", "reveal-key", restored.StateVersion, "admin")
	if err != nil || first.StateVersion != second.StateVersion {
		t.Fatal("重新揭幕应幂等")
	}
	delta, err := a.Sync(context.Background(), input.ActivityID, cursor)
	if err != nil {
		t.Fatal(err)
	}
	if len(delta["events"].([]Event)) != 3 {
		t.Fatalf("撤展、恢复、揭幕事件应各一次: %+v", delta)
	}
}

func TestKeywordDeniedStopsProvidersAndRetryBudget(t *testing.T) {
	a, input, session := fullFixture(t)
	var generated atomic.Int32
	a.options.Generate = func(context.Context, ai.Config, string) ([]byte, string, error) {
		generated.Add(1)
		return testPNG(), "image/png", nil
	}
	_, _, keys, _ := a.activeConfigs(context.Background())
	input.Prompt = keys.Terms[0]
	id, err := a.Submit(context.Background(), session, "denied", input)
	if err != nil {
		t.Fatal(err)
	}
	job := runSubmitted(t, a, id)
	if job.Status != "DENIED" || generated.Load() != 0 {
		t.Fatal("关键词拒绝后仍调用绘图")
	}
	input.Prompt = "正常校园图书馆"
	var calls atomic.Int32
	a.options.Moderate = func(context.Context, ai.Config, string, []byte) (ai.Decision, error) {
		calls.Add(1)
		return ai.Decision{}, &ai.CallError{Code: "UPSTREAM_ERROR", Retryable: true}
	}
	setConfigs(t, a, func(_ *GenerationConfig, mod *ModerationConfig) {
		mod.Precheck.AIEnabled = true
		mod.MaxRetries = 3
		mod.RetryDelaysMS = []int{0, 0, 0}
	})
	id, err = a.Submit(context.Background(), session, "retry", input)
	if err != nil {
		t.Fatal(err)
	}
	job = runSubmitted(t, a, id)
	if job.Status != "ERROR" || calls.Load() != 4 || generated.Load() != 0 {
		t.Fatalf("重试预算或前审隔离错误: %s calls=%d generated=%d", job.Status, calls.Load(), generated.Load())
	}
}

func TestPostcheckPrivateReReviewHistoryAndLeaseFencing(t *testing.T) {
	a, input, session := fullFixture(t)
	a.options.DefaultAI.APIKey = "test-secret"
	setConfigs(t, a, func(_ *GenerationConfig, mod *ModerationConfig) { mod.Postcheck.AIEnabled = true })
	a.options.Moderate = func(context.Context, ai.Config, string, []byte) (ai.Decision, error) {
		return ai.Decision{Allowed: false, Reason: "内容未通过"}, nil
	}
	id, err := a.Submit(context.Background(), session, "post-denied", input)
	if err != nil {
		t.Fatal(err)
	}
	job := runSubmitted(t, a, id)
	art, err := a.artworkByJob(context.Background(), id)
	if err != nil || art.Status != "DENIED" {
		t.Fatalf("拒绝图片应留档: %+v %v", art, err)
	}
	owner, err := a.Job(context.Background(), id, session.Hash, false)
	if err != nil || owner.Artwork != nil || owner.Status != "DENIED" {
		t.Fatal("后审拒绝图片向作者泄露")
	}
	setConfigs(t, a, func(_ *GenerationConfig, mod *ModerationConfig) { mod.Postcheck.AIEnabled = false })
	request, err := a.Review(context.Background(), ReviewInput{Stage: "OUTPUT", TargetID: art.ID, ExpectedVersion: art.StateVersion}, "review-one", "admin")
	if err != nil {
		t.Fatal(err)
	}
	job = runSubmitted(t, a, id)
	first, err := a.Run(context.Background(), request)
	if err != nil || first.ExecutionStatus != "SUCCEEDED" || first.Verdict == nil || *first.Verdict != "DENIED" {
		t.Fatalf("显式复审应实际调用AI: %+v %v", first, err)
	}
	art, _ = a.artworkByJob(context.Background(), id)
	a.options.Moderate = func(context.Context, ai.Config, string, []byte) (ai.Decision, error) {
		return ai.Decision{Allowed: true, Reason: "通过"}, nil
	}
	_, err = a.Review(context.Background(), ReviewInput{Stage: "OUTPUT", TargetID: art.ID, ExpectedVersion: art.StateVersion}, "review-two", "admin")
	if err != nil {
		t.Fatal(err)
	}
	job = runSubmitted(t, a, id)
	if job.Artwork == nil || job.Artwork.Status != "APPROVED" {
		t.Fatal("有效自动复审应发布原图片")
	}
	first, _ = a.Run(context.Background(), request)
	if first.Verdict == nil || *first.Verdict != "DENIED" {
		t.Fatal("后续复审改变了历史结论")
	}
	// 旧工作线程可留痕，不能提交审核结论。
	_, newSession, _ := a.Session(context.Background(), "")
	newID, err := a.Submit(context.Background(), newSession, "fence", input)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := a.claim(context.Background())
	if err != nil || claimed.ID != newID {
		t.Fatal(err)
	}
	var mod ModerationConfig
	decodeDocument(claimed.ModerationSnapshot, &mod)
	run, err := a.ensureRun(context.Background(), claimed, mod, "PROMPT_AI", nil)
	if err != nil {
		t.Fatal(err)
	}
	a.DB.Exec(`UPDATE jobs SET lease_token='new-owner' WHERE id=?`, newID)
	if err := a.completeRun(context.Background(), run, "PASS", "迟到结果", nil); !errors.Is(err, errLeaseLost) {
		t.Fatalf("旧租约提交结果: %v", err)
	}
}

func TestRestartMarksUncertainGenerationAndResumesQueuedWork(t *testing.T) {
	a, input, session := fullFixture(t)
	id, err := a.Submit(context.Background(), session, "interrupted", input)
	if err != nil {
		t.Fatal(err)
	}
	a.DB.Exec(`UPDATE jobs SET status='GENERATING',stage='GENERATE' WHERE id=?`, id)
	ctx, cancel := context.WithCancel(context.Background())
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	var status string
	var active bool
	if err := a.DB.QueryRow(`SELECT status,active FROM jobs WHERE id=?`, id).Scan(&status, &active); err != nil || status != "UNKNOWN" || !active {
		t.Fatal("重启必须保留不确定受理和会话占位")
	}
	cancel()
	a.Close()
	job, _ := a.Job(context.Background(), id, "", true)
	if err := a.ResolveUnknown(context.Background(), id, "供应商已确认未生成", job.StateVersion, "admin"); err != nil {
		t.Fatal(err)
	}
	// QUEUED任务由新生命周期接续处理。
	a.closing = false
	id, err = a.Submit(context.Background(), session, "resumed", input)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithCancel(context.Background())
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		job, err = a.Job(context.Background(), id, "", true)
		if err == nil && job.Stage == "DONE" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	a.Close()
	if job.Artwork == nil || job.Artwork.Status != "APPROVED" {
		t.Fatalf("重启排队任务未恢复: %+v", job)
	}
}

func configInput(value map[string]any) map[string]json.RawMessage {
	raw, _ := json.Marshal(value)
	result := map[string]json.RawMessage{}
	json.Unmarshal(raw, &result)
	return result
}

func TestConfigDraftActivationSnapshotsKeyPoolAndEmergency(t *testing.T) {
	a, input, session := fullFixture(t)
	oldID, err := a.Submit(context.Background(), session, "old-config", input)
	if err != nil {
		t.Fatal(err)
	}
	_, active, _, _ := a.activeConfigs(context.Background())
	draft, err := a.SaveConfig(context.Background(), "MODERATION", configInput(map[string]any{"expectedVersion": active.ConfigVersion, "precheck": map[string]bool{"keywordEnabled": true, "aiEnabled": true}, "apiKeys": []string{"first-test-key", "second-test-key"}}), "admin")
	if err != nil {
		t.Fatal(err)
	}
	view, err := a.ConfigView(context.Background(), "MODERATION")
	if err != nil {
		t.Fatal(err)
	}
	encoded := encode(view)
	if strings.Contains(encoded, "first-test-key") || strings.Contains(encoded, "keyCipher") {
		t.Fatal("配置响应泄露密钥池")
	}
	if view["draft"].(map[string]any)["keyCount"].(int) != 2 {
		t.Fatal("密钥池数量错误")
	}
	a.options.Moderate = func(_ context.Context, cfg ai.Config, _ string, _ []byte) (ai.Decision, error) {
		if len(cfg.APIKeys) != 2 || cfg.APIKeys[0] != "first-test-key" {
			t.Error("供应商未读取解密后的密钥池")
		}
		return ai.Decision{Allowed: true, Reason: "通过"}, nil
	}
	if _, err := a.TestConfig(context.Background(), "MODERATION", draft); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ActivateConfig(context.Background(), "MODERATION", draft, active.ConfigVersion, "admin"); err != nil {
		t.Fatal(err)
	}
	_, newSession, _ := a.Session(context.Background(), "")
	newID, err := a.Submit(context.Background(), newSession, "new-config", input)
	if err != nil {
		t.Fatal(err)
	}
	oldJob, _ := a.Job(context.Background(), oldID, "", true)
	newJob, _ := a.Job(context.Background(), newID, "", true)
	var before, after ModerationConfig
	decodeDocument(oldJob.ModerationSnapshot, &before)
	decodeDocument(newJob.ModerationSnapshot, &after)
	if before.Precheck.AIEnabled || !after.Precheck.AIEnabled || before.ConfigVersion == after.ConfigVersion {
		t.Fatal("配置热切换修改了旧任务快照")
	}
	if _, err := a.Media.RegisterPool(context.Background(), testPNG(), media.PoolReview{Allowed: true, CheckedBy: "admin", Method: "TESTED", PolicyVersion: "salon-v1", Reason: "固定安全素材", CheckedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	genBefore, modBefore, _, _ := a.activeConfigs(context.Background())
	for i := 0; i < 2; i++ {
		if _, err := a.Emergency(context.Background(), true, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	emergencyGen, emergencyMod, _, _ := a.activeConfigs(context.Background())
	if emergencyGen.Source != "FALLBACK" || !emergencyMod.Precheck.KeywordEnabled || emergencyMod.Precheck.AIEnabled || emergencyMod.Postcheck.AIEnabled {
		t.Fatal("应急预设值不一致")
	}
	if _, err := a.Emergency(context.Background(), false, "admin"); err != nil {
		t.Fatal(err)
	}
	restoredGen, restoredMod, _, _ := a.activeConfigs(context.Background())
	if restoredGen.ConfigVersion != genBefore.ConfigVersion || restoredMod.ConfigVersion != modBefore.ConfigVersion {
		t.Fatal("重复应急操作覆盖了原恢复点")
	}
}

func TestInputReviewRechecksBlockingKeywordAndImageSizeValidation(t *testing.T) {
	a, input, session := fullFixture(t)
	keys, err := a.Keywords(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	input.Prompt = keys.Terms[0]
	id, err := a.Submit(context.Background(), session, "blocked", input)
	if err != nil {
		t.Fatal(err)
	}
	job := runSubmitted(t, a, id)
	if job.Status != "DENIED" {
		t.Fatal("应拒绝明确词条")
	}
	keys.Terms = []string{}
	if _, err := a.SaveKeywords(context.Background(), keys, keys.Version, "admin"); err != nil {
		t.Fatal(err)
	}
	setConfigs(t, a, func(_ *GenerationConfig, mod *ModerationConfig) { mod.Precheck.KeywordEnabled = false })
	request, err := a.Review(context.Background(), ReviewInput{Stage: "INPUT", TargetID: id, ExpectedVersion: job.StateVersion, Reason: "更新后的词库重新检查"}, "input-review", "admin")
	if err != nil {
		t.Fatal(err)
	}
	job = runSubmitted(t, a, id)
	if job.Artwork == nil || job.Artwork.Status != "APPROVED" {
		t.Fatal("输入复审通过后应接续生成")
	}
	review, _ := a.Run(context.Background(), request)
	if review.Verdict == nil || *review.Verdict != "PASS" {
		t.Fatal("输入复审未保存固定结果")
	}
	runs, _, err := a.Runs(context.Background(), input.ActivityID, "KEYWORD", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 || runs[0].Verdict == nil || *runs[0].Verdict != "PASS" {
		t.Fatal("普通开关关闭后显式复审仍需执行原阻断检查")
	}
	name := "宽屏"
	template := "{{prompt}}"
	ratio := "16:9"
	style, err := a.SaveStyle(context.Background(), "", StyleInput{ActivityID: input.ActivityID, Name: &name, PromptTemplate: &template, AspectRatio: &ratio}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	input.StyleID = style.ID
	input.Prompt = "正常校园"
	_, err = a.Submit(context.Background(), session, "unsupported-size", input)
	requireAPI(t, err, "UNSUPPORTED_ASPECT_RATIO")
}

func TestArchiveKeepsPublicHistoryAndIndexedMedia(t *testing.T) {
	a, input, session := fullFixture(t)
	id, err := a.Submit(context.Background(), session, "archive", input)
	if err != nil {
		t.Fatal(err)
	}
	job := runSubmitted(t, a, id)
	art := *job.Artwork
	oldPath, err := a.Media.Path(art.Asset.DisplayPath)
	if err != nil {
		t.Fatal(err)
	}
	activity, err := a.Activity(context.Background(), input.ActivityID, true)
	if err != nil {
		t.Fatal(err)
	}
	status := "ENDED"
	activity, err = a.SaveActivity(context.Background(), activity.ID, ActivityInput{Status: &status, ExpectedVersion: activity.StateVersion}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	archiveID, err := a.Archive(context.Background(), activity.ID, "本场活动留档", "admin", activity.StateVersion)
	if err != nil || archiveID == "" {
		t.Fatal(err)
	}
	public, err := a.Artwork(context.Background(), art.ID, false)
	if err != nil || public.Status != "APPROVED" {
		t.Fatal("归档关闭了历史公开访问")
	}
	newPath, err := a.Media.Path(public.Asset.DisplayPath)
	if err != nil {
		t.Fatal(err)
	}
	if oldPath == newPath || !strings.Contains(public.Asset.DisplayPath, "archive/") {
		t.Fatal("归档未切换媒体索引")
	}
	if raw, err := os.ReadFile(newPath); err != nil || len(raw) == 0 {
		t.Fatal("归档后的媒体不可读取")
	}
	data, err := a.Export(context.Background(), activity.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw := encode(data)
	if strings.Contains(raw, "keyCipher") || strings.Contains(raw, "session_hash") || strings.Contains(raw, "moderation_snapshot") {
		t.Fatal("导出包含内部凭据或快照")
	}
}

func TestUnknownKnownURLRecoveryNeverRegenerates(t *testing.T) {
	a, input, session := fullFixture(t)
	setConfigs(t, a, func(gen *GenerationConfig, _ *ModerationConfig) { gen.BaseURL = "https://provider.invalid/v1" })
	id, err := a.Submit(context.Background(), session, "known-url", input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.DB.Exec(`UPDATE jobs SET status='UNKNOWN',stage='GENERATE',upstream_result_url='https://provider.invalid/result?signed=private' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	var generated, downloads int
	a.options.Generate = func(context.Context, ai.Config, string) ([]byte, string, error) {
		generated++
		return testPNG(), "image/png", nil
	}
	a.options.Download = func(_ context.Context, address string, options media.DownloadOptions) ([]byte, string, error) {
		downloads++
		if address != "https://provider.invalid/result?signed=private" || len(options.AllowedHosts) != 1 || options.AllowedHosts[0] != "provider.invalid" {
			t.Error("恢复使用了未登记的供应商结果或主机")
		}
		return testPNG(), "image/png", nil
	}
	job, _ := a.Job(context.Background(), id, "", true)
	if !job.CanRecover {
		t.Fatal("已知结果URL应允许安全恢复下载")
	}
	if err := a.RecoverResult(context.Background(), id, "供应商返回的原结果地址已恢复可用", job.StateVersion, "admin"); err != nil {
		t.Fatal(err)
	}
	job = runSubmitted(t, a, id)
	if generated != 0 || downloads != 1 || job.Artwork == nil || job.Artwork.Status != "APPROVED" {
		t.Fatal("恢复应复用原结果并实际执行后续自动流程")
	}
}

func TestModerationRetryAfterBudgetSurvivesInterruption(t *testing.T) {
	a, input, session := fullFixture(t)
	id, err := a.Submit(context.Background(), session, "moderation-retry", input)
	if err != nil {
		t.Fatal(err)
	}
	job, err := a.claim(context.Background())
	if err != nil || job.ID != id {
		t.Fatal(err)
	}
	if err := a.advance(context.Background(), &job, "CHECKING_INPUT", "PROMPT_AI"); err != nil {
		t.Fatal(err)
	}
	var cfg ModerationConfig
	var keys KeywordConfig
	decodeDocument(job.ModerationSnapshot, &cfg)
	decodeDocument(job.KeywordsSnapshot, &keys)
	calls := 0
	a.options.Moderate = func(context.Context, ai.Config, string, []byte) (ai.Decision, error) {
		calls++
		if calls == 1 {
			return ai.Decision{}, &ai.CallError{Code: "RATE_LIMITED", Retryable: true, RetryAfter: 2 * time.Second}
		}
		return ai.Decision{Allowed: true, Reason: "通过"}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	_, err = a.check(ctx, job, cfg, keys, "PROMPT_AI", true, nil)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("等待未被取消: %v", err)
	}
	var runID, deadline, next string
	var count int
	if err := a.DB.QueryRow(`SELECT id,attempt_count,deadline,next_attempt_at FROM moderation_runs WHERE job_id=? AND check_kind='PROMPT_AI'`, id).Scan(&runID, &count, &deadline, &next); err != nil {
		t.Fatal(err)
	}
	when, err := time.Parse(time.RFC3339Nano, next)
	if err != nil || count != 1 || time.Until(when) < time.Second {
		t.Fatal("审核RetryAfter和次数未原子持久化")
	}
	a.DB.Exec(`UPDATE moderation_runs SET next_attempt_at=? WHERE id=?`, time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano), runID)
	outcome, err := a.check(context.Background(), job, cfg, keys, "PROMPT_AI", true, nil)
	if err != nil || outcome != "PASS" || calls != 2 {
		t.Fatalf("恢复审核错误: %s %v calls=%d", outcome, err, calls)
	}
	var restoredDeadline string
	a.DB.QueryRow(`SELECT attempt_count,deadline FROM moderation_runs WHERE id=?`, runID).Scan(&count, &restoredDeadline)
	if count != 2 || deadline != restoredDeadline {
		t.Fatal("恢复时重置了阶段截止和预算")
	}
	run, err := a.Run(context.Background(), runID)
	if err != nil || len(run.Attempts) != 2 {
		t.Fatal("审核尝试记录不完整")
	}
}
