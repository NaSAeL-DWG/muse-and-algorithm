package application

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"ai-gallery/backend/internal/ai"
	_ "modernc.org/sqlite"
)

func generationFixture(t *testing.T, invoke func(context.Context, ai.Config, string) ([]byte, string, error)) (*App, Job, GenerationConfig) {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec(`CREATE TABLE jobs (
		id TEXT PRIMARY KEY, lease_token TEXT, state_version INTEGER,
		status TEXT, stage TEXT, active INTEGER DEFAULT 1,
		generation_attempt_count INTEGER DEFAULT 0, generation_deadline TEXT,
		generation_next_attempt TEXT, error_code TEXT DEFAULT '', updated_at TEXT,
		upstream_request_id TEXT DEFAULT '', upstream_task_id TEXT DEFAULT '', upstream_result_url TEXT DEFAULT ''
	); INSERT INTO jobs(id,lease_token,state_version,status,stage) VALUES('job_1','lease_1',7,'CHECKING_INPUT','GENERATE')`)
	if err != nil {
		t.Fatal(err)
	}
	app := &App{DB: db, options: Options{Generate: invoke}}
	job := Job{ID: "job_1", LeaseToken: "lease_1", StateVersion: 7, FinalPrompt: "校园图书馆"}
	config := GenerationConfig{Source: "AI", TimeoutMS: 1000, MaxRetries: 1}
	return app, job, config
}

func TestGenerationRetryBudgetSurvivesWaitInterruption(t *testing.T) {
	calls := 0
	app, job, config := generationFixture(t, func(context.Context, ai.Config, string) ([]byte, string, error) {
		calls++
		if calls == 1 {
			return nil, "", &ai.CallError{Code: "RATE_LIMITED", Retryable: true, RetryAfter: 2 * time.Second}
		}
		return []byte("generated"), "image/png", nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, _, err := app.generate(ctx, job, config)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("等待应由调用方取消: %v", err)
	}
	var attempts int
	var status, next, deadline string
	if err := app.DB.QueryRow(`SELECT generation_attempt_count,status,generation_next_attempt,generation_deadline FROM jobs`).Scan(&attempts, &status, &next, &deadline); err != nil {
		t.Fatal(err)
	}
	when, err := time.Parse(time.RFC3339Nano, next)
	if err != nil || time.Until(when) < time.Second || attempts != 1 || status != "CHECKING_INPUT" {
		t.Fatalf("429等待未持久化: count=%d status=%s next=%s", attempts, status, next)
	}
	// 模拟恢复时等待已过，原阶段截止时间和次数仍沿用。
	_, _ = app.DB.Exec(`UPDATE jobs SET generation_next_attempt=?`, time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano))
	raw, _, err := app.generate(context.Background(), job, config)
	if err != nil || string(raw) != "generated" || calls != 2 {
		t.Fatalf("恢复调用: %s %v calls=%d", raw, err, calls)
	}
	var restoredDeadline string
	_ = app.DB.QueryRow(`SELECT generation_attempt_count,generation_deadline FROM jobs`).Scan(&attempts, &restoredDeadline)
	if attempts != 2 || deadline != restoredDeadline {
		t.Fatal("恢复重置了预算")
	}
}

func TestUnknownGenerationNeverRetriesAndKeepsRecoveryHints(t *testing.T) {
	calls := 0
	app, job, config := generationFixture(t, func(context.Context, ai.Config, string) ([]byte, string, error) {
		calls++
		return nil, "", &ai.CallError{Code: "TIMEOUT", Retryable: true, Unknown: true, ProviderRequestID: "req_1", TaskID: "task_1", ResultURL: "https://private.example/image?signature=private"}
	})
	_, _, err := app.generate(context.Background(), job, config)
	var classified *ai.CallError
	if !errors.As(err, &classified) || !classified.Unknown || calls != 1 {
		t.Fatalf("未知受理被重试: %v calls=%d", err, calls)
	}
	var status, requestID, taskID, recovery string
	_ = app.DB.QueryRow(`SELECT status,upstream_request_id,upstream_task_id,upstream_result_url FROM jobs`).Scan(&status, &requestID, &taskID, &recovery)
	if status != "UNKNOWN" || requestID != "req_1" || taskID != "task_1" || !strings.Contains(recovery, "signature=private") {
		t.Fatal("恢复信息未私有持久化")
	}
}

func TestGenerationLeaseFencesLateResult(t *testing.T) {
	var app *App
	app, job, config := generationFixture(t, func(context.Context, ai.Config, string) ([]byte, string, error) {
		_, err := app.DB.Exec(`UPDATE jobs SET lease_token='lease_new'`)
		if err != nil {
			t.Fatal(err)
		}
		return []byte("late"), "image/png", nil
	})
	raw, _, err := app.generate(context.Background(), job, config)
	if !errors.Is(err, errGenerationExecutionChanged) || raw != nil {
		t.Fatalf("旧租约提交了结果: %s %v", raw, err)
	}
}

func TestGenerationTerminalFailureAndExhaustedBudget(t *testing.T) {
	calls := 0
	app, job, config := generationFixture(t, func(context.Context, ai.Config, string) ([]byte, string, error) {
		calls++
		return nil, "", &ai.CallError{Code: "AUTH_FAILED"}
	})
	_, _, err := app.generate(context.Background(), job, config)
	if err == nil || calls != 1 {
		t.Fatal("认证失败处理错误")
	}
	var status, stage string
	var active int
	_ = app.DB.QueryRow(`SELECT status,stage,active FROM jobs`).Scan(&status, &stage, &active)
	if status != "ERROR" || stage != "DONE" || active != 0 {
		t.Fatal("终止结果未持久化")
	}
	_, _ = app.DB.Exec(`UPDATE jobs SET status='CHECKING_INPUT',stage='GENERATE',active=1,generation_attempt_count=2,error_code='RATE_LIMITED'`)
	_, _, err = app.generate(context.Background(), job, config)
	if err == nil || calls != 1 {
		t.Fatal("重启后超出了持久化调用次数")
	}
}
