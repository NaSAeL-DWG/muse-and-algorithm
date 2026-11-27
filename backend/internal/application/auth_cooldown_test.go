package application

import (
	"context"
	"encoding/json"
	"testing"

	"ai-gallery/backend/internal/ai"
)

func TestAuthCooldownConfigDefaultsValidationAndSnapshots(t *testing.T) {
	for _, kind := range []string{"GENERATION", "MODERATION"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			a, input, session := fullFixture(t)
			gen, mod, _, err := a.activeConfigs(ctx)
			if err != nil {
				t.Fatal(err)
			}
			expected := gen.ConfigVersion
			if kind == "MODERATION" {
				expected = mod.ConfigVersion
			}
			// 模拟历史版本缺少字段，读取和调用仍采用300秒。
			var raw string
			if err := a.DB.QueryRow(`SELECT document FROM config_versions WHERE id=?`, expected).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var legacy map[string]json.RawMessage
			if err := json.Unmarshal([]byte(raw), &legacy); err != nil {
				t.Fatal(err)
			}
			delete(legacy, "authCooldownSeconds")
			if _, err := a.DB.Exec(`UPDATE config_versions SET document=? WHERE id=?`, encode(legacy), expected); err != nil {
				t.Fatal(err)
			}
			view, err := a.ConfigView(ctx, kind)
			if err != nil || view["active"].(map[string]any)["authCooldownSeconds"] != ai.DefaultAuthCooldownSeconds {
				t.Fatalf("旧配置显示缺省冷却错误: %v", err)
			}
			oldID, err := a.Submit(ctx, session, "before-cooldown-change", input)
			if err != nil {
				t.Fatal(err)
			}
			fields := map[string]any{"expectedVersion": expected, "baseUrl": "https://mock-provider.example/v1", "model": "mock-model", "apiKey": "mock-config-key"}
			legacyDraft, err := a.SaveConfig(ctx, kind, configInput(fields), "admin")
			if err != nil {
				t.Fatal(err)
			}
			view, err = a.ConfigView(ctx, kind)
			if err != nil || view["draft"].(map[string]any)["authCooldownSeconds"] != float64(300) {
				t.Fatalf("保存旧配置时应补齐300秒默认值: %v", err)
			}
			fields["expectedVersion"] = legacyDraft
			for _, invalid := range []any{-1, 86401, 1.5, "60", nil} {
				fields["authCooldownSeconds"] = invalid
				_, err := a.SaveConfig(ctx, kind, configInput(fields), "admin")
				requireAPI(t, err, "INVALID_CONFIG")
			}
			fields["authCooldownSeconds"] = 86400
			upperDraft, err := a.SaveConfig(ctx, kind, configInput(fields), "admin")
			if err != nil {
				t.Fatalf("冷却范围上限应可保存: %v", err)
			}
			fields["expectedVersion"] = upperDraft
			fields["authCooldownSeconds"] = 0
			draft, err := a.SaveConfig(ctx, kind, configInput(fields), "admin")
			if err != nil {
				t.Fatal(err)
			}
			// 省略字段的下一次编辑保留明确配置的0。
			draft, err = a.SaveConfig(ctx, kind, configInput(map[string]any{"expectedVersion": draft}), "admin")
			if err != nil {
				t.Fatal(err)
			}
			activated, err := a.ActivateConfig(ctx, kind, draft, expected, "admin")
			if err != nil || activated["authCooldownSeconds"] != float64(0) {
				t.Fatalf("关闭冷却未保存并激活: %v", err)
			}
			_, nextSession, err := a.Session(ctx, "")
			if err != nil {
				t.Fatal(err)
			}
			newID, err := a.Submit(ctx, nextSession, "after-cooldown-change", input)
			if err != nil {
				t.Fatal(err)
			}
			oldJob, err := a.Job(ctx, oldID, "", true)
			if err != nil {
				t.Fatal(err)
			}
			newJob, err := a.Job(ctx, newID, "", true)
			if err != nil {
				t.Fatal(err)
			}
			oldSnapshot, newSnapshot := oldJob.GenerationSnapshot, newJob.GenerationSnapshot
			if kind == "MODERATION" {
				oldSnapshot, newSnapshot = oldJob.ModerationSnapshot, newJob.ModerationSnapshot
			}
			var oldConfig, newConfig struct {
				AuthCooldownSeconds *int `json:"authCooldownSeconds"`
			}
			if err := json.Unmarshal([]byte(oldSnapshot), &oldConfig); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(newSnapshot), &newConfig); err != nil {
				t.Fatal(err)
			}
			if ai.AuthCooldownSeconds(oldConfig.AuthCooldownSeconds) != 300 || newConfig.AuthCooldownSeconds == nil || *newConfig.AuthCooldownSeconds != 0 {
				t.Fatal("新旧任务的冷却配置快照未保持隔离")
			}
		})
	}
}

func TestAuthCooldownProviderAndRemoteMappings(t *testing.T) {
	a, _, _ := fullFixture(t)
	for _, seconds := range []int{0, 60, 86400} {
		gen := GenerationConfig{AuthCooldownSeconds: &seconds}
		mod := ModerationConfig{AuthCooldownSeconds: &seconds}
		if ai.AuthCooldownSeconds(a.generationProvider(gen, "mock").AuthCooldownSeconds) != seconds || ai.AuthCooldownSeconds(a.providerConfig(mod).AuthCooldownSeconds) != seconds {
			t.Fatal("本地供应商映射遗漏认证冷却")
		}
		if a.remoteGeneration(gen)["authCooldownSeconds"] != seconds || a.remoteModeration(mod)["authCooldownSeconds"] != seconds {
			t.Fatal("国内任务和诊断共用快照映射遗漏认证冷却")
		}
	}
	if a.remoteGeneration(GenerationConfig{})["authCooldownSeconds"] != 300 || a.remoteModeration(ModerationConfig{})["authCooldownSeconds"] != 300 {
		t.Fatal("旧配置下发到国内节点应补齐默认冷却")
	}
}
