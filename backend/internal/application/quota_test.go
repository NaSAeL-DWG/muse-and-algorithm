package application

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ai-gallery/backend/internal/ai"
	"ai-gallery/backend/internal/media"
	"ai-gallery/backend/internal/store"
	"ai-gallery/backend/migrations"
	"github.com/pressly/goose/v3"
)

func configureTestQuota(t *testing.T, a *App, id string, limit any) ActivityQuota {
	t.Helper()
	ctx := context.Background()
	activity, err := a.Activity(ctx, id, true)
	if err != nil {
		t.Fatal(err)
	}
	quota, err := a.ActivityQuota(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(limit)
	if _, err := a.SaveActivity(ctx, id, ActivityInput{ExpectedVersion: activity.StateVersion, APIImageQuota: raw, ExpectedQuotaVersion: &quota.QuotaVersion}, "admin"); err != nil {
		t.Fatal(err)
	}
	quota, err = a.ActivityQuota(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return quota
}

func quotaPool(t *testing.T, a *App) {
	t.Helper()
	if _, err := a.Media.RegisterPool(context.Background(), testPNG(), media.PoolReview{Allowed: true, CheckedBy: "admin", Method: "TESTED", PolicyVersion: "salon-v1", Reason: "固定安全素材", CheckedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
}

func requireQuota(t *testing.T, a *App, id string, remaining, reserved int64) ActivityQuota {
	t.Helper()
	value, err := a.ActivityQuota(context.Background(), id)
	if err != nil || value.Remaining == nil || *value.Remaining != remaining || value.Reserved != reserved {
		t.Fatalf("配额状态错误: remaining=%v reserved=%d want=%d/%d err=%v", value.Remaining, value.Reserved, remaining, reserved, err)
	}
	return value
}

func submitQuotaJob(t *testing.T, a *App, input GenerationInput, key string) string {
	t.Helper()
	_, session, err := a.Session(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	id, err := a.Submit(context.Background(), session, key, input)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func noQuotaNumbers(t *testing.T, value any) {
	t.Helper()
	raw := encode(value)
	for _, name := range []string{"apiImageQuota", "remaining", "reserved", "available", "quotaVersion", "api_image_remaining", "generation_quota_jobs"} {
		if strings.Contains(raw, `"`+name+`"`) {
			t.Fatalf("公开或导出内容泄露额度字段%s", name)
		}
	}
}

func TestQuotaConcurrentReservationAndProviderFallback(t *testing.T) {
	for _, provider := range []string{ai.GenerationProviderOpenAI, ai.GenerationProviderHuaweiMAAS} {
		t.Run(provider, func(t *testing.T) {
			a, input, session := fullFixture(t)
			configureTestQuota(t, a, input.ActivityID, 1)
			quotaPool(t, a)
			setConfigs(t, a, func(gen *GenerationConfig, _ *ModerationConfig) { gen.Provider = provider })
			events, unsubscribe := a.Subscribe(input.ActivityID, false)
			defer unsubscribe()
			var calls atomic.Int32
			a.options.Generate = func(_ context.Context, cfg ai.Config, _ string) ([]byte, string, error) {
				calls.Add(1)
				if cfg.Provider != provider {
					t.Errorf("生图供应商未沿用快照: %s", cfg.Provider)
				}
				return testPNG(), "image/png", nil
			}
			first, err := a.Submit(context.Background(), session, "first", input)
			if err != nil {
				t.Fatal(err)
			}
			duplicate, err := a.Submit(context.Background(), session, "first", input)
			if err != nil || duplicate != first {
				t.Fatal("重复受理未复用原任务")
			}
			requireQuota(t, a, input.ActivityID, 1, 1)
			var group sync.WaitGroup
			ids := make(chan string, 6)
			failures := make(chan error, 6)
			for i := 0; i < 6; i++ {
				_, next, _ := a.Session(context.Background(), "")
				group.Add(1)
				go func(session Session) {
					defer group.Done()
					id, err := a.Submit(context.Background(), session, "concurrent", input)
					if err != nil {
						failures <- err
						return
					}
					ids <- id
				}(next)
			}
			group.Wait()
			close(ids)
			close(failures)
			for err := range failures {
				t.Fatal(err)
			}
			queued := []string{first}
			for id := range ids {
				job, _ := a.Job(context.Background(), id, "", true)
				if job.QuotaFallback != "RESERVED" || job.Notice != quotaReservedNotice {
					t.Fatalf("预占满不应冒称耗尽: %s %s", job.QuotaFallback, job.Notice)
				}
				queued = append(queued, id)
			}
			createdAt := map[string]string{}
			for _, id := range queued {
				job, err := a.Job(context.Background(), id, "", true)
				if err != nil {
					t.Fatal(err)
				}
				createdAt[id] = job.CreatedAt
			}
			// 并发受理可能在编号创建后切换执行权，领取顺序以入队时间为准。
			sort.Slice(queued, func(i, j int) bool {
				if createdAt[queued[i]] == createdAt[queued[j]] {
					return queued[i] < queued[j]
				}
				return createdAt[queued[i]] < createdAt[queued[j]]
			})
			for _, id := range queued {
				job := runSubmitted(t, a, id)
				noQuotaNumbers(t, job)
				if job.Artwork == nil || job.Artwork.Status != "APPROVED" || id != first && job.Artwork.Source != "FALLBACK" {
					t.Fatal("回退任务未使用本地图库并沿用审核流程")
				}
			}
			activity, _ := a.Activity(context.Background(), input.ActivityID, false)
			noQuotaNumbers(t, activity)
			snapshot, err := a.Sync(context.Background(), input.ActivityID, "")
			if err != nil {
				t.Fatal(err)
			}
			noQuotaNumbers(t, snapshot)
			exported, err := a.Export(context.Background(), input.ActivityID)
			if err != nil {
				t.Fatal(err)
			}
			noQuotaNumbers(t, exported)
			for len(events) > 0 {
				noQuotaNumbers(t, <-events)
			}
			quota := requireQuota(t, a, input.ActivityID, 0, 0)
			if calls.Load() != 1 || !quota.Exhausted || quota.Notice != QuotaExhaustedNotice {
				t.Fatalf("配额超发或耗尽提示错误: calls=%d notice=%s", calls.Load(), quota.Notice)
			}
			exhausted := submitQuotaJob(t, a, input, "exhausted")
			job, _ := a.Job(context.Background(), exhausted, "", true)
			if job.QuotaFallback != "EXHAUSTED" || job.Notice != QuotaExhaustedNotice {
				t.Fatal("耗尽任务未返回精确提示")
			}
			if _, err := a.Submit(context.Background(), session, "first", input); err != nil {
				t.Fatal(err)
			}
			requireQuota(t, a, input.ActivityID, 0, 0)
			if _, err := a.ResetActivityQuota(context.Background(), input.ActivityID, quota.QuotaVersion, "admin"); err != nil {
				t.Fatal(err)
			}
			// 补给不改变已经固定为图库的任务来源。
			if result := runSubmitted(t, a, exhausted); result.Artwork == nil || result.Artwork.Source != "FALLBACK" {
				t.Fatal("配额重置污染了在途图库快照")
			}
			fresh := submitQuotaJob(t, a, input, "after-reset")
			if result := runSubmitted(t, a, fresh); result.Artwork == nil || result.Artwork.Source != "AI" || calls.Load() != 2 {
				t.Fatal("配额补给后未恢复API生图")
			}
		})
	}
}

func TestQuotaFailureReleaseAndPostcheckConsumption(t *testing.T) {
	for _, stage := range []string{"KEYWORD", "PROMPT_AI", "GENERATE", "INVALID_IMAGE", "IMAGE_AI"} {
		t.Run(stage, func(t *testing.T) {
			a, input, session := fullFixture(t)
			configureTestQuota(t, a, input.ActivityID, 1)
			switch stage {
			case "KEYWORD":
				_, _, keys, _ := a.activeConfigs(context.Background())
				input.Prompt = keys.Terms[0]
			case "PROMPT_AI", "IMAGE_AI":
				setConfigs(t, a, func(_ *GenerationConfig, mod *ModerationConfig) {
					mod.Precheck.AIEnabled = stage == "PROMPT_AI"
					mod.Postcheck.AIEnabled = stage == "IMAGE_AI"
				})
				a.options.Moderate = func(context.Context, ai.Config, string, []byte) (ai.Decision, error) {
					return ai.Decision{Allowed: false, Reason: "固定拒绝样例"}, nil
				}
			case "GENERATE":
				a.options.Generate = func(context.Context, ai.Config, string) ([]byte, string, error) {
					return nil, "", &ai.CallError{Code: "AUTH_FAILED"}
				}
			case "INVALID_IMAGE":
				a.options.Generate = func(context.Context, ai.Config, string) ([]byte, string, error) {
					return []byte("invalid image"), "image/png", nil
				}
			}
			id, err := a.Submit(context.Background(), session, "failure", input)
			if err != nil {
				t.Fatal(err)
			}
			runSubmitted(t, a, id)
			remaining := int64(1)
			if stage == "IMAGE_AI" {
				remaining = 0
			}
			requireQuota(t, a, input.ActivityID, remaining, 0)
		})
	}
}

func TestQuotaUnknownRecoveryReleaseAndResetVersion(t *testing.T) {
	a, input, session := fullFixture(t)
	quota := configureTestQuota(t, a, input.ActivityID, 1)
	a.options.Generate = func(context.Context, ai.Config, string) ([]byte, string, error) {
		return nil, "", &ai.CallError{Code: "IMAGE_DOWNLOAD_FAILED", Unknown: true, ResultURL: "https://provider.example/result"}
	}
	id, err := a.Submit(context.Background(), session, "unknown", input)
	if err != nil {
		t.Fatal(err)
	}
	job := runSubmitted(t, a, id)
	if job.Status != "UNKNOWN" {
		t.Fatal("未知结果状态未保留")
	}
	requireQuota(t, a, input.ActivityID, 1, 1)
	// 重置保留在途，且管理版本拒绝同一重置重复提交。
	reset, err := a.ResetActivityQuota(context.Background(), input.ActivityID, quota.QuotaVersion, "admin")
	if err != nil || reset.Reserved != 1 {
		t.Fatal(err)
	}
	_, err = a.ResetActivityQuota(context.Background(), input.ActivityID, quota.QuotaVersion, "admin")
	requireAPI(t, err, "VERSION_CONFLICT")
	a.options.Download = func(context.Context, string, media.DownloadOptions) ([]byte, string, error) {
		return testPNG(), "image/png", nil
	}
	if err := a.RecoverResult(context.Background(), id, "上游已有有效结果", job.StateVersion, "admin"); err != nil {
		t.Fatal(err)
	}
	requireQuota(t, a, input.ActivityID, 0, 0)
	err = a.RecoverResult(context.Background(), id, "重复恢复", job.StateVersion, "admin")
	requireAPI(t, err, "VERSION_CONFLICT")
	requireQuota(t, a, input.ActivityID, 0, 0)
	job = runSubmitted(t, a, id)
	configureTestQuota(t, a, input.ActivityID, 2)
	second := submitQuotaJob(t, a, input, "resolve-unknown")
	job = runSubmitted(t, a, second)
	if err := a.ResolveUnknown(context.Background(), second, "供应商确认没有结果", job.StateVersion, "admin"); err != nil {
		t.Fatal(err)
	}
	requireQuota(t, a, input.ActivityID, 2, 0)
}

func TestQuotaSameValuePreservesBalanceAndReservationsConstrainEdits(t *testing.T) {
	a, input, session := fullFixture(t)
	configureTestQuota(t, a, input.ActivityID, 2)
	id, _ := a.Submit(context.Background(), session, "consume", input)
	runSubmitted(t, a, id)
	before := requireQuota(t, a, input.ActivityID, 1, 0)
	after := configureTestQuota(t, a, input.ActivityID, 2)
	if after.Remaining == nil || *after.Remaining != 1 || after.QuotaVersion != before.QuotaVersion {
		t.Fatal("普通保存同一配额补满了余额")
	}
	pending := submitQuotaJob(t, a, input, "pending")
	activity, _ := a.Activity(context.Background(), input.ActivityID, true)
	_, err := a.SaveActivity(context.Background(), input.ActivityID, ActivityInput{ExpectedVersion: activity.StateVersion, ExpectedQuotaVersion: &after.QuotaVersion, APIImageQuota: json.RawMessage(`0`)}, "admin")
	requireAPI(t, err, "INVALID_API_IMAGE_QUOTA")
	requireQuota(t, a, input.ActivityID, 1, 1)
	// 重置与成功写入同时执行，结果按照事务顺序为1或2，预占最终归零。
	var group sync.WaitGroup
	group.Add(1)
	var resetErr error
	go func() {
		defer group.Done()
		_, resetErr = a.ResetActivityQuota(context.Background(), input.ActivityID, after.QuotaVersion, "admin")
	}()
	runSubmitted(t, a, pending)
	group.Wait()
	value, err := a.ActivityQuota(context.Background(), input.ActivityID)
	if err != nil || resetErr != nil || value.Reserved != 0 || value.Remaining == nil || *value.Remaining < 1 || *value.Remaining > 2 {
		t.Fatalf("重置与消费不一致: %+v %v %v", value, err, resetErr)
	}
}

func TestQuotaFallbackPrecedesProviderValidationAndEmptyPoolIsExplicit(t *testing.T) {
	a, input, session := fullFixture(t)
	configureTestQuota(t, a, input.ActivityID, 0)
	setConfigs(t, a, func(gen *GenerationConfig, _ *ModerationConfig) {
		gen.Provider = ai.GenerationProviderHuaweiMAAS
		gen.ImageSizes = map[string]string{}
	})
	input.Prompt = strings.Repeat("林", 801)
	called := false
	a.options.Generate = func(context.Context, ai.Config, string) ([]byte, string, error) {
		called = true
		return nil, "", errors.New("unexpected call")
	}
	id, err := a.Submit(context.Background(), session, "empty-local", input)
	if err != nil {
		t.Fatalf("图库回退不应受API限制阻断: %v", err)
	}
	job := runSubmitted(t, a, id)
	if called || job.Status != "ERROR" || job.ErrorCode != "LOCAL_POOL_UNAVAILABLE" || job.Notice != QuotaExhaustedNotice {
		t.Fatalf("空图库回退未明确失败: status=%s code=%s notice=%s", job.Status, job.ErrorCode, job.Notice)
	}
	setConfigs(t, a, func(gen *GenerationConfig, _ *ModerationConfig) { gen.Source = "FALLBACK" })
	quota := requireQuota(t, a, input.ActivityID, 0, 0)
	reset, err := a.ResetActivityQuota(context.Background(), input.ActivityID, quota.QuotaVersion, "admin")
	if err != nil || quota.Notice != "" || reset.Notice != "" {
		t.Fatal("手动图库模式错误提示自动回退")
	}
	id = submitQuotaJob(t, a, input, "manual-pool")
	job, _ = a.Job(context.Background(), id, "", true)
	if job.QuotaFallback != "" || job.Notice != "" {
		t.Fatal("手动图库任务附带配额提示")
	}
}

func TestQuotaInputReviewReacquiresReservationAndOutputReviewNeverConsumesAgain(t *testing.T) {
	a, input, session := fullFixture(t)
	a.options.DefaultAI.APIKey = "review-quota-key"
	configureTestQuota(t, a, input.ActivityID, 1)
	quotaPool(t, a)
	setConfigs(t, a, func(_ *GenerationConfig, mod *ModerationConfig) { mod.Precheck.AIEnabled = true })
	a.options.Moderate = func(context.Context, ai.Config, string, []byte) (ai.Decision, error) {
		return ai.Decision{Allowed: false, Reason: "固定前审拒绝"}, nil
	}
	id, _ := a.Submit(context.Background(), session, "initial-denied", input)
	job := runSubmitted(t, a, id)
	requireQuota(t, a, input.ActivityID, 1, 0)
	pending := submitQuotaJob(t, a, input, "another-reservation")
	a.options.Moderate = func(context.Context, ai.Config, string, []byte) (ai.Decision, error) {
		return ai.Decision{Allowed: true, Reason: "通过"}, nil
	}
	if _, err := a.Review(context.Background(), ReviewInput{Stage: "INPUT", TargetID: id, ExpectedVersion: job.StateVersion}, "input-quota-review", "admin"); err != nil {
		t.Fatal(err)
	}
	job = runSubmitted(t, a, id)
	if job.Artwork == nil || job.Artwork.Source != "FALLBACK" || job.QuotaFallback != "RESERVED" {
		t.Fatal("输入复审未重新取得配额或回退")
	}
	requireQuota(t, a, input.ActivityID, 1, 1)
	runSubmitted(t, a, pending)
	requireQuota(t, a, input.ActivityID, 0, 0)
	configureTestQuota(t, a, input.ActivityID, 2)
	setConfigs(t, a, func(_ *GenerationConfig, mod *ModerationConfig) { mod.Postcheck.AIEnabled = true })
	a.options.Moderate = func(_ context.Context, _ ai.Config, _ string, picture []byte) (ai.Decision, error) {
		return ai.Decision{Allowed: len(picture) == 0, Reason: "后审固定拒绝"}, nil
	}
	id = submitQuotaJob(t, a, input, "output-denied")
	job = runSubmitted(t, a, id)
	art, _ := a.artworkByJob(context.Background(), id)
	requireQuota(t, a, input.ActivityID, 1, 0)
	a.options.Moderate = func(context.Context, ai.Config, string, []byte) (ai.Decision, error) {
		return ai.Decision{Allowed: true, Reason: "通过"}, nil
	}
	if _, err := a.Review(context.Background(), ReviewInput{Stage: "OUTPUT", TargetID: art.ID, ExpectedVersion: art.StateVersion}, "output-quota-review", "admin"); err != nil {
		t.Fatal(err)
	}
	job = runSubmitted(t, a, id)
	if job.Artwork == nil || job.Artwork.Status != "APPROVED" {
		t.Fatal("输出复审失败")
	}
	requireQuota(t, a, input.ActivityID, 1, 0)
}

func TestQuotaReservationsSurviveDatabaseReopenAndStartupRecovery(t *testing.T) {
	a, input, _ := fullFixture(t)
	configureTestQuota(t, a, input.ActivityID, 3)
	first := submitQuotaJob(t, a, input, "interrupted")
	second := submitQuotaJob(t, a, input, "queued")
	failed := submitQuotaJob(t, a, input, "terminal-before-exit")
	if _, err := a.DB.Exec(`UPDATE jobs SET status='GENERATING',stage='GENERATE' WHERE id=?`, first); err != nil {
		t.Fatal(err)
	}
	if _, err := a.DB.Exec(`UPDATE jobs SET status='ERROR',stage='DONE',active=0 WHERE id=?`, failed); err != nil {
		t.Fatal(err)
	}
	var sequence int
	var databaseName, databasePath string
	if err := a.DB.QueryRow(`PRAGMA database_list`).Scan(&sequence, &databaseName, &databasePath); err != nil {
		t.Fatal(err)
	}
	if err := a.DB.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(context.Background(), databasePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	app, err := New(db, a.options)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	app.Close()
	job, err := app.Job(context.Background(), first, "", true)
	queued, _ := app.Job(context.Background(), second, "", true)
	if err != nil || job.Status != "UNKNOWN" || queued.Status != "QUEUED" {
		t.Fatalf("启动未保留未知与排队任务: %s %s %v", job.Status, queued.Status, err)
	}
	requireQuota(t, app, input.ActivityID, 3, 2)
}

func TestQuotaLateGenerationLeaseCannotConsumeOrReleaseReservation(t *testing.T) {
	a, input, session := fullFixture(t)
	configureTestQuota(t, a, input.ActivityID, 1)
	id, err := a.Submit(context.Background(), session, "late-lease", input)
	if err != nil {
		t.Fatal(err)
	}
	job, err := a.claim(context.Background())
	if err != nil || job.ID != id {
		t.Fatal(err)
	}
	a.options.Generate = func(context.Context, ai.Config, string) ([]byte, string, error) {
		_, err := a.DB.Exec(`UPDATE jobs SET lease_token='new-owner',lease_until=? WHERE id=?`, time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano), id)
		if err != nil {
			t.Error(err)
		}
		return testPNG(), "image/png", nil
	}
	if err := a.process(job); !errors.Is(err, errLeaseLost) {
		t.Fatalf("旧租约结果应被拒绝: %v", err)
	}
	requireQuota(t, a, input.ActivityID, 1, 1)
	if _, err := a.claim(context.Background()); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("过期生成不得再领取: %v", err)
	}
	value, err := a.Job(context.Background(), id, "", true)
	if err != nil || value.Status != "UNKNOWN" {
		t.Fatalf("空领取也应提交过期任务隔离: %s %v", value.Status, err)
	}
	requireQuota(t, a, input.ActivityID, 1, 1)
}

func TestQuotaMigrationBackfillsExistingActivityJobs(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "migration.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, migrations.Files)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 2); err != nil {
		t.Fatal(err)
	}
	app := &App{DB: db, options: Options{MasterKey: make([]byte, 32)}}
	if err := app.initialize(ctx); err != nil {
		t.Fatal(err)
	}
	// 旧版本夹具直接使用当时的表结构，当前应用只支持完成全部迁移的数据库。
	activity := Activity{ID: "legacy-activity"}
	_, err = db.Exec(`INSERT INTO activities(id,name,description,status,public_visible,created_at)VALUES(?,'旧活动','','DRAFT',0,?)`, activity.ID, now())
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		id, source, status string
		active, image      bool
		state              string
	}{
		{id: "api-pending", source: "AI", status: "QUEUED", active: true, state: "RESERVED"},
		{id: "api-unknown", source: "AI", status: "UNKNOWN", active: true, state: "RESERVED"},
		{id: "api-complete", source: "AI", status: "SUCCEEDED", image: true, state: "CONSUMED"},
		{id: "api-failed", source: "AI", status: "ERROR"},
		{id: "pool-pending", source: "FALLBACK", status: "QUEUED", active: true},
		{id: "pool-complete", source: "FALLBACK", status: "SUCCEEDED", image: true},
	} {
		_, session, err := app.Session(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec(`INSERT INTO jobs(id,activity_id,session_hash,idempotency_key,request_hash,nickname,prompt,style_id,final_prompt,status,stage,moderation_snapshot,generation_snapshot,keywords_snapshot,active,created_at,updated_at)VALUES(?,?,?,'key','hash','同学','校园','style','校园',?,'GENERATE','{}',?,'{}',?,?,?)`, test.id, activity.ID, session.Hash, test.status, encode(GenerationConfig{Source: test.source}), test.active, now(), now())
		if err != nil {
			t.Fatal(err)
		}
		if test.image {
			_, err = db.Exec(`INSERT INTO artworks(id,job_id,activity_id,title,nickname,prompt,status,source,asset_json,created_at,updated_at)VALUES(?,?,?,'校园','同学','校园','APPROVED',?,'{}',?,?)`, "art-"+test.id, test.id, activity.ID, test.source, now(), now())
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatal(err)
	}
	quota, err := app.ActivityQuota(ctx, activity.ID)
	if err != nil || quota.APIImageQuota != nil || quota.Remaining != nil || quota.Available != nil || quota.Reserved != 2 {
		t.Fatalf("旧活动默认或预占迁移错误: %+v %v", quota, err)
	}
	rows, err := db.Query(`SELECT job_id,state FROM generation_quota_jobs ORDER BY job_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	states := map[string]string{}
	for rows.Next() {
		var id, state string
		if err := rows.Scan(&id, &state); err != nil {
			t.Fatal(err)
		}
		states[id] = state
	}
	if err := rows.Err(); err != nil || len(states) != 3 || states["api-pending"] != "RESERVED" || states["api-unknown"] != "RESERVED" || states["api-complete"] != "CONSUMED" {
		t.Fatalf("迁移应仅保留API任务台账: %v %v", states, err)
	}
}
