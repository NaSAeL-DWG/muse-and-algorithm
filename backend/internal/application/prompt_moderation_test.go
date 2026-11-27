package application

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"ai-gallery/backend/internal/ai"
)

// promptModerationServer 检查实际 Chat Completions 请求，分别统计文字和图片检查。
func promptModerationServer(t *testing.T, prompt, policy string, denyFirst bool) (*httptest.Server, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	textCalls := &atomic.Int32{}
	imageCalls := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
			Format struct {
				Type   string `json:"type"`
				Schema struct {
					Strict bool `json:"strict"`
				} `json:"json_schema"`
			} `json:"response_format"`
		}
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer prompt-review-test-key" {
			t.Error("审核连接或认证头错误")
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Messages) != 2 {
			t.Errorf("审核消息格式错误: %v", err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		var system string
		if json.Unmarshal(request.Messages[0].Content, &system) != nil || request.Messages[0].Role != "system" || !strings.Contains(system, policy) || request.Messages[1].Role != "user" {
			t.Error("审核规则未独立保留在 system 消息中")
		}
		if request.Format.Type != "json_schema" || !request.Format.Schema.Strict {
			t.Error("结构化响应约定发生变化")
		}
		verdict := "PASS"
		categories := []string{}
		var text string
		if json.Unmarshal(request.Messages[1].Content, &text) == nil {
			if text != prompt {
				t.Errorf("文字审核应只收到原始提示词: got=%q want=%q", text, prompt)
			}
			if textCalls.Add(1) == 1 && denyFirst {
				verdict = "DENIED"
				categories = []string{"other"}
			}
		} else {
			var parts []struct {
				Type  string `json:"type"`
				Image struct {
					URL string `json:"url"`
				} `json:"image_url"`
			}
			if json.Unmarshal(request.Messages[1].Content, &parts) != nil || len(parts) != 1 || parts[0].Type != "image_url" || !strings.HasPrefix(parts[0].Image.URL, "data:image/") {
				t.Error("图片后审应保持仅发送已验证的图片数据")
			}
			imageCalls.Add(1)
		}
		content, _ := json.Marshal(map[string]any{"verdict": verdict, "categories": categories, "reason": "固定审核样例"})
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]any{"content": string(content)}}}})
	}))
	t.Cleanup(server.Close)
	return server, textCalls, imageCalls
}

func TestPromptModerationAndInputReviewSendOnlyUserPrompt(t *testing.T) {
	ctx := context.Background()
	a, input, session := fullFixture(t)
	input.Nickname = "署名专属标记"
	input.Prompt = "校园图书馆的秋日树影\n书页与鲜花"
	template := "模板专属标记：水彩风格和几何边框；主题：{{prompt}}"
	styles, err := a.Styles(ctx, input.ActivityID, true)
	if err != nil || len(styles) != 1 {
		t.Fatalf("画风读取失败: %v", err)
	}
	if _, err := a.SaveStyle(ctx, input.StyleID, StyleInput{PromptTemplate: &template, ExpectedVersion: styles[0].StateVersion}, "admin"); err != nil {
		t.Fatal(err)
	}
	policy := "按固定校园公共活动规则检查文本和图片。"
	server, textCalls, imageCalls := promptModerationServer(t, input.Prompt, policy, true)
	a.options.AllowHTTP = true
	a.options.DefaultAI.APIKey = "prompt-review-test-key"
	a.options.Moderate = ai.Moderate
	setConfigs(t, a, func(_ *GenerationConfig, mod *ModerationConfig) {
		mod.BaseURL = server.URL + "/v1"
		mod.Policy = policy
		mod.Precheck.AIEnabled = true
		mod.Postcheck.AIEnabled = true
	})
	generated := 0
	expectedFinal := strings.ReplaceAll(template, "{{prompt}}", input.Prompt) + "\n图片宽高比：1:1"
	a.options.Generate = func(_ context.Context, _ ai.Config, prompt string) ([]byte, string, error) {
		generated++
		if prompt != expectedFinal {
			t.Errorf("生成应保留完整模板与比例: got=%q want=%q", prompt, expectedFinal)
		}
		return testPNG(), "image/png", nil
	}
	id, err := a.Submit(ctx, session, "prompt-only-moderation", input)
	if err != nil {
		t.Fatal(err)
	}
	job := runSubmitted(t, a, id)
	if job.Status != "DENIED" || generated != 0 || textCalls.Load() != 1 || imageCalls.Load() != 0 {
		t.Fatalf("原始前审拒绝边界错误: status=%s generated=%d text=%d image=%d", job.Status, generated, textCalls.Load(), imageCalls.Load())
	}
	// 曾阻断任务的文字检查在显式复审中仍执行，沿用持久化的用户提示词。
	setConfigs(t, a, func(_ *GenerationConfig, mod *ModerationConfig) { mod.Precheck.AIEnabled = false })
	requestID, err := a.Review(ctx, ReviewInput{Stage: "INPUT", TargetID: id, ExpectedVersion: job.StateVersion, Reason: "重新执行文字检查"}, "prompt-only-review", "admin")
	if err != nil {
		t.Fatal(err)
	}
	job = runSubmitted(t, a, id)
	if job.Status != "SUCCEEDED" || job.Artwork == nil || job.Artwork.Status != "APPROVED" || generated != 1 || textCalls.Load() != 2 || imageCalls.Load() != 1 || job.FinalPrompt != expectedFinal {
		t.Fatalf("复审或绘图输入发生变化: status=%s generated=%d text=%d image=%d", job.Status, generated, textCalls.Load(), imageCalls.Load())
	}
	run, err := a.Run(ctx, requestID)
	if err != nil || run.Verdict == nil || *run.Verdict != "PASS" {
		t.Fatalf("复审未记录通过: %v", err)
	}
}

func TestModerationCapabilityTestSendsOnlySamplePrompt(t *testing.T) {
	ctx := context.Background()
	a, _, _ := fullFixture(t)
	policy := "固定能力测试规则。"
	server, textCalls, imageCalls := promptModerationServer(t, "校园图书馆与秋日树影", policy, false)
	a.options.AllowHTTP = true
	a.options.Moderate = ai.Moderate
	_, active, _, err := a.activeConfigs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	draft, err := a.SaveConfig(ctx, "MODERATION", configInput(map[string]any{
		"expectedVersion": active.ConfigVersion,
		"baseUrl":         server.URL + "/v1",
		"model":           "text-and-image-review",
		"apiKey":          "prompt-review-test-key",
		"policy":          policy,
		"precheck":        map[string]bool{"keywordEnabled": true, "aiEnabled": true},
		"postcheck":       map[string]bool{"aiEnabled": true},
	}), "admin")
	if err != nil {
		t.Fatal(err)
	}
	result, err := a.TestConfig(ctx, "MODERATION", draft)
	if err != nil || !result["text"] || !result["image"] || textCalls.Load() != 1 || imageCalls.Load() != 1 {
		t.Fatalf("文字和图片能力测试失败: result=%v err=%v text=%d image=%d", result, err, textCalls.Load(), imageCalls.Load())
	}
}
