package application

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"ai-gallery/backend/internal/ai"
	"ai-gallery/backend/internal/media"
)

func TestConfigActivationAllowsUntestedAndFailedDiagnostics(t *testing.T) {
	for _, kind := range []string{"GENERATION", "MODERATION"} {
		for _, diagnostic := range []string{"未测试", "测试失败"} {
			t.Run(kind+"/"+diagnostic, func(t *testing.T) {
				ctx := context.Background()
				a, input, session := fullFixture(t)
				oldID, err := a.Submit(ctx, session, "before-config-activation", input)
				if err != nil {
					t.Fatal(err)
				}
				oldJob, err := a.Job(ctx, oldID, "", true)
				if err != nil {
					t.Fatal(err)
				}
				gen, mod, _, err := a.activeConfigs(ctx)
				if err != nil {
					t.Fatal(err)
				}
				expected := gen.ConfigVersion
				beforeSnapshot := oldJob.GenerationSnapshot
				fields := map[string]any{"baseUrl": "https://service.example/v1", "model": "new-untested-model", "apiKey": "activation-test-key"}
				if kind == "MODERATION" {
					expected = mod.ConfigVersion
					beforeSnapshot = oldJob.ModerationSnapshot
					fields["precheck"] = map[string]bool{"keywordEnabled": true, "aiEnabled": true}
					fields["postcheck"] = map[string]bool{"aiEnabled": true}
				}
				fields["expectedVersion"] = expected
				calls := 0
				a.options.Generate = func(context.Context, ai.Config, string) ([]byte, string, error) {
					calls++
					return nil, "", &ai.CallError{Code: "UPSTREAM_ERROR"}
				}
				a.options.Moderate = func(context.Context, ai.Config, string, []byte) (ai.Decision, error) {
					calls++
					return ai.Decision{}, &ai.CallError{Code: "UPSTREAM_ERROR"}
				}
				draft, err := a.SaveConfig(ctx, kind, configInput(fields), "admin")
				if err != nil || calls != 0 {
					t.Fatalf("保存草稿应仅校验本地参数: err=%v calls=%d", err, calls)
				}
				if diagnostic == "测试失败" {
					_, err := a.TestConfig(ctx, kind, draft)
					requireAPI(t, err, "UPSTREAM_ERROR")
					if calls != 1 {
						t.Fatalf("独立诊断调用次数错误: %d", calls)
					}
				}
				beforeActivationCalls := calls
				activated, err := a.ActivateConfig(ctx, kind, draft, expected, "admin")
				if err != nil || activated["configVersion"] != draft || calls != beforeActivationCalls {
					t.Fatalf("激活应忽略诊断结果且保持零调用: err=%v calls=%d", err, calls)
				}
				view, err := a.ConfigView(ctx, kind)
				if err != nil || view["draft"] != nil || view["active"].(map[string]any)["configVersion"] != draft {
					t.Fatalf("新配置未成为唯一生效版本: %v", err)
				}
				_, nextSession, err := a.Session(ctx, "")
				if err != nil {
					t.Fatal(err)
				}
				newID, err := a.Submit(ctx, nextSession, "after-config-activation", input)
				if err != nil {
					t.Fatal(err)
				}
				oldJob, _ = a.Job(ctx, oldID, "", true)
				newJob, _ := a.Job(ctx, newID, "", true)
				oldSnapshot, newSnapshot := oldJob.GenerationSnapshot, newJob.GenerationSnapshot
				if kind == "MODERATION" {
					oldSnapshot, newSnapshot = oldJob.ModerationSnapshot, newJob.ModerationSnapshot
				}
				var config struct {
					ConfigVersion int64  `json:"configVersion"`
					Model         string `json:"model"`
				}
				if err := json.Unmarshal([]byte(newSnapshot), &config); err != nil || config.ConfigVersion != draft || config.Model != "new-untested-model" || oldSnapshot != beforeSnapshot {
					t.Fatalf("配置激活未保持任务快照隔离: err=%v version=%d model=%s", err, config.ConfigVersion, config.Model)
				}
				_, err = a.ActivateConfig(ctx, kind, draft, expected, "admin")
				requireAPI(t, err, "VERSION_CONFLICT")
			})
		}
	}
}

func TestConfigActivationKeepsParameterVersionAndEmergencyChecks(t *testing.T) {
	for _, kind := range []string{"GENERATION", "MODERATION"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			a, _, _ := fullFixture(t)
			gen, mod, _, err := a.activeConfigs(ctx)
			if err != nil {
				t.Fatal(err)
			}
			expected := gen.ConfigVersion
			if kind == "MODERATION" {
				expected = mod.ConfigVersion
			}
			_, err = a.SaveConfig(ctx, kind, configInput(map[string]any{"expectedVersion": expected, "timeoutMs": 0}), "admin")
			requireAPI(t, err, "INVALID_CONFIG")
			draft, err := a.SaveConfig(ctx, kind, configInput(map[string]any{
				"expectedVersion": expected,
				"baseUrl":         "https://service.example/v1",
				"model":           "unchecked-model",
				"apiKey":          "activation-test-key",
			}), "admin")
			if err != nil {
				t.Fatal(err)
			}
			_, err = a.ActivateConfig(ctx, kind, draft, expected+1000, "admin")
			requireAPI(t, err, "VERSION_CONFLICT")
			_, err = a.ActivateConfig(ctx, kind, draft+1000, expected, "admin")
			requireAPI(t, err, "VERSION_CONFLICT")
			if _, err := a.Media.RegisterPool(ctx, testPNG(), media.PoolReview{Allowed: true, CheckedBy: "admin", Method: "TESTED", PolicyVersion: "salon-v1", Reason: "固定安全素材", CheckedAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
			if _, err := a.Emergency(ctx, true, "admin"); err != nil {
				t.Fatal(err)
			}
			_, err = a.ActivateConfig(ctx, kind, draft, expected, "admin")
			requireAPI(t, err, "EMERGENCY_ACTIVE")
			if _, err := a.Emergency(ctx, false, "admin"); err != nil {
				t.Fatal(err)
			}
			if _, err := a.ActivateConfig(ctx, kind, draft, expected, "admin"); err != nil {
				t.Fatalf("退出应急后未测试草稿应可激活: %v", err)
			}
		})
	}
}
