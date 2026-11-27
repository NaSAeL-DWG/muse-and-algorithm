package application

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ai-gallery/backend/internal/ai"
	"ai-gallery/backend/internal/domestic"
)

func TestWorkerLogsUseSafeJobAndModerationFields(t *testing.T) {
	app, input, session := fullFixture(t)
	input.Nickname = "私密署名"
	input.Prompt = "private-participant-prompt"
	setConfigs(t, app, func(_ *GenerationConfig, moderation *ModerationConfig) {
		moderation.Precheck.AIEnabled = true
	})
	app.options.Moderate = func(context.Context, ai.Config, string, []byte) (ai.Decision, error) {
		return ai.Decision{Allowed: true, Reason: "private-upstream-reason", ProviderRequestID: "private-provider-id"}, nil
	}
	id, err := app.Submit(context.Background(), session, "log-worker", input)
	if err != nil {
		t.Fatal(err)
	}
	job := runSubmitted(t, app, id)
	if job.Artwork == nil || job.Artwork.Status != "APPROVED" {
		t.Fatalf("任务未发布: %+v", job)
	}
	page, err := app.Logs("", 500)
	if err != nil {
		t.Fatal(err)
	}
	messages := map[string]bool{}
	for _, entry := range page.Items {
		messages[entry.Message] = true
		if entry.Attributes["jobId"] != id {
			t.Fatalf("工作池日志缺少任务关联: %+v", entry)
		}
	}
	for _, message := range []string{"任务阶段推进", "审核检查完成", "审核调用完成", "绘图调用完成", "作品处理完成"} {
		if !messages[message] {
			t.Errorf("缺少工作池日志: %s", message)
		}
	}
	raw, _ := json.Marshal(page)
	for _, forbidden := range []string{input.Nickname, input.Prompt, "private-upstream-reason", "private-provider-id"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("工作池日志含参与者或上游原文: %s", forbidden)
		}
	}
}

func TestLogFileEnableFailurePreservesPersistedSetting(t *testing.T) {
	app, _, _ := fullFixture(t)
	path := filepath.Join(t.TempDir(), "occupied")
	if err := os.WriteFile(path, []byte("kept"), 0600); err != nil {
		t.Fatal(err)
	}
	app.options.LogDirectory = filepath.Join(path, "logs")
	state, err := app.SaveLogConfig(context.Background(), true, "admin")
	if err == nil || state.FileEnabled || state.FileWriting {
		t.Fatal("文件目录失败未回滚开关", state, err)
	}
	var enabled bool
	if err := app.DB.QueryRow(`SELECT file_enabled FROM service_log_settings WHERE id=1`).Scan(&enabled); err != nil || enabled {
		t.Fatal("文件打开失败后持久化了启用状态", err)
	}
}

func TestDomesticGenerationErrorReachesAdminLogWithSafeDetails(t *testing.T) {
	app, input, session := fullFixture(t)
	input.Prompt = "private-participant-input"
	attachNode(t, app, func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/internal/v1/jobs/")
		failure := &domestic.Error{Code: "UPSTREAM_ERROR", Details: &domestic.Diagnostics{UpstreamStatus: 503, UpstreamCode: "provider_busy", UpstreamType: "server_error", UpstreamRequestID: "vendor_failure_123", SourceMessage: "国内供应商暂时过载 test-provider-key node-test-token-at-least-24-chars private-participant-input Authorization: Bearer private-token https://storage.invalid/image?signature=private-signature"}}
		_ = json.NewEncoder(w).Encode(domestic.Job{ID: id, Source: "AI", Phase: "ERROR", ResultVersion: 1, Error: failure})
	})
	id, err := app.Submit(context.Background(), session, "node-error-log", input)
	if err != nil {
		t.Fatal(err)
	}
	job := runSubmitted(t, app, id)
	if job.Status != "ERROR" {
		t.Fatalf("节点错误未终止任务: %+v", job)
	}
	page, err := app.Logs("", 500)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range page.Items {
		if entry.Service == "Domestic_Node" && entry.Operation == "Generate" && entry.Level == "ERROR" {
			found = true
			for _, expected := range []string{"国内供应商暂时过载", "upstreamStatus=503", "provider_busy", "server_error", "vendor_failure_123"} {
				if !strings.Contains(entry.Details, expected) {
					t.Fatalf("节点源错误缺少%s: %+v", expected, entry)
				}
			}
		}
	}
	if !found {
		t.Fatal("国内节点错误未进入管理日志")
	}
	raw, _ := json.Marshal(page)
	for _, secret := range []string{"test-provider-key", "node-test-token-at-least-24-chars", input.Prompt, "private-token", "private-signature"} {
		if strings.Contains(string(raw), secret) {
			t.Fatal("节点日志泄漏私密信息", secret)
		}
	}
}
