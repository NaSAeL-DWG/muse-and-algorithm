package application

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"ai-gallery/backend/internal/ai"
)

func TestHuaweiGenerationConfigLifecycleAndTaskSnapshots(t *testing.T) {
	ctx := context.Background()
	a, input, session := fullFixture(t)
	oldID, err := a.Submit(ctx, session, "openai-config", input)
	if err != nil {
		t.Fatal(err)
	}
	active, _, _, err := a.activeConfigs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	draft, err := a.SaveConfig(ctx, "GENERATION", configInput(map[string]any{
		"expectedVersion": active.ConfigVersion,
		"provider":        ai.GenerationProviderHuaweiMAAS,
		"baseUrl":         "https://api.modelarts-maas.com/v1",
		"model":           "qwen-image",
		"apiKeys":         []string{"huawei-first-test-key", "huawei-second-test-key"},
		"imageSizes":      map[string]string{"1:1": "1024x1024", "3:2": "1536x1024"},
	}), "admin")
	if err != nil {
		t.Fatal(err)
	}
	view, err := a.ConfigView(ctx, "GENERATION")
	if err != nil {
		t.Fatal(err)
	}
	value := view["draft"].(map[string]any)
	capabilities := value["capabilities"].(ai.Capabilities)
	if value["provider"] != ai.GenerationProviderHuaweiMAAS || capabilities.PromptMaxCharacters != 800 || value["keyCount"] != 2 || strings.Contains(encode(view), "huawei-first-test-key") || strings.Contains(encode(view), "keyCipher") {
		t.Fatalf("草稿服务协议或秘密投影错误: %s", encode(view))
	}
	sizes := map[string]bool{}
	a.options.Generate = func(_ context.Context, cfg ai.Config, prompt string) ([]byte, string, error) {
		if cfg.Provider != ai.GenerationProviderHuaweiMAAS || cfg.Model != "qwen-image" || len(cfg.APIKeys) != 2 || cfg.APIKeys[0] != "huawei-first-test-key" || prompt == "" {
			t.Errorf("能力测试未使用华为草稿: provider=%s model=%s keys=%d", cfg.Provider, cfg.Model, len(cfg.APIKeys))
		}
		sizes[cfg.Size] = true
		return testPNG(), "image/png", nil
	}
	if _, err := a.TestConfig(ctx, "GENERATION", draft); err != nil {
		t.Fatal(err)
	}
	if len(sizes) != 2 || !sizes["1024x1024"] || !sizes["1536x1024"] {
		t.Fatalf("能力测试未覆盖比例映射: %v", sizes)
	}
	activated, err := a.ActivateConfig(ctx, "GENERATION", draft, active.ConfigVersion, "admin")
	if err != nil || activated["provider"] != ai.GenerationProviderHuaweiMAAS {
		t.Fatalf("华为配置激活失败: %v", err)
	}
	_, nextSession, err := a.Session(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	newID, err := a.Submit(ctx, nextSession, "huawei-config", input)
	if err != nil {
		t.Fatal(err)
	}
	oldJob, _ := a.Job(ctx, oldID, "", true)
	newJob, _ := a.Job(ctx, newID, "", true)
	var before, after GenerationConfig
	if err := json.Unmarshal([]byte(oldJob.GenerationSnapshot), &before); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(newJob.GenerationSnapshot), &after); err != nil {
		t.Fatal(err)
	}
	if before.Provider != ai.GenerationProviderOpenAI || after.Provider != ai.GenerationProviderHuaweiMAAS || before.ConfigVersion == after.ConfigVersion || after.ImageSize != "1024x1024" {
		t.Fatalf("任务未保留独立协议快照: before=%+v after=%+v", before, after)
	}
	// 切回兼容协议后，已排队任务仍按提交时的供应商执行。
	setConfigs(t, a, func(gen *GenerationConfig, _ *ModerationConfig) { gen.Provider = ai.GenerationProviderOpenAI })
	providers := []string{}
	a.options.Generate = func(_ context.Context, cfg ai.Config, _ string) ([]byte, string, error) {
		providers = append(providers, cfg.Provider)
		return testPNG(), "image/png", nil
	}
	if job := runSubmitted(t, a, oldID); job.Status != "SUCCEEDED" {
		t.Fatalf("旧任务执行失败: status=%s code=%s", job.Status, job.ErrorCode)
	}
	if job := runSubmitted(t, a, newID); job.Status != "SUCCEEDED" {
		t.Fatalf("华为任务执行失败: status=%s code=%s", job.Status, job.ErrorCode)
	}
	if strings.Join(providers, ",") != "OPENAI,HUAWEI_MAAS" {
		t.Fatalf("配置切换污染任务快照: %v", providers)
	}
}

func TestGenerationLegacyProviderAndInvalidProtocol(t *testing.T) {
	ctx := context.Background()
	a, input, session := fullFixture(t)
	active, _, _, _ := a.activeConfigs(ctx)
	fields := map[string]any{}
	_ = json.Unmarshal([]byte(encode(active)), &fields)
	delete(fields, "provider")
	if _, err := a.DB.Exec(`UPDATE config_versions SET document=? WHERE id=?`, encode(fields), active.ConfigVersion); err != nil {
		t.Fatal(err)
	}
	view, err := a.ConfigView(ctx, "GENERATION")
	if err != nil || view["active"].(map[string]any)["provider"] != ai.GenerationProviderOpenAI {
		t.Fatalf("旧配置未默认兼容协议: %v", err)
	}
	id, err := a.Submit(ctx, session, "legacy-config", input)
	if err != nil {
		t.Fatal(err)
	}
	job, _ := a.Job(ctx, id, "", true)
	var snapshot GenerationConfig
	_ = json.Unmarshal([]byte(job.GenerationSnapshot), &snapshot)
	if snapshot.Provider != ai.GenerationProviderOpenAI || a.generationProvider(GenerationConfig{}, "old-job").Provider != ai.GenerationProviderOpenAI {
		t.Fatal("旧配置或旧快照未默认兼容协议")
	}
	_, err = a.SaveConfig(ctx, "GENERATION", configInput(map[string]any{"expectedVersion": active.ConfigVersion, "provider": "UNKNOWN"}), "admin")
	requireAPI(t, err, "INVALID_CONFIG")
}

func TestHuaweiSubmissionChecksFinalPromptLength(t *testing.T) {
	ctx := context.Background()
	a, input, session := fullFixture(t)
	setConfigs(t, a, func(gen *GenerationConfig, _ *ModerationConfig) { gen.Provider = ai.GenerationProviderHuaweiMAAS })
	input.Prompt = strings.Repeat("林", 800)
	_, err := a.Submit(ctx, session, "too-long", input)
	requireAPI(t, err, "GENERATION_PROMPT_TOO_LONG")
	var count int
	if err := a.DB.QueryRow(`SELECT count(*) FROM jobs`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("过长提示词创建了任务: count=%d err=%v", count, err)
	}
	input.Prompt = strings.Repeat("林", 800-utf8.RuneCountInString("水彩：\n图片宽高比：1:1"))
	id, err := a.Submit(ctx, session, "exact-limit", input)
	if err != nil {
		t.Fatal(err)
	}
	job, err := a.Job(ctx, id, "", true)
	if err != nil || utf8.RuneCountInString(job.FinalPrompt) != 800 || !strings.Contains(job.FinalPrompt, input.Prompt) {
		t.Fatalf("最终提示词被截断或字符计算错误: %d %v", utf8.RuneCountInString(job.FinalPrompt), err)
	}
}
