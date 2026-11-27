package node

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

var upstreamClient = &http.Client{Timeout: 180 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

type generationError struct {
	detail  *Error
	unknown bool
}

func (e *generationError) Error() string { return e.detail.Code }

func callJSON(ctx context.Context, endpoint, key string, body any, limit int64) ([]byte, int, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	response, err := upstreamClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer response.Body.Close()
	// HTTP 错误仅保留状态及白名单请求编号，避免响应正文或URL泄露凭据。
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		requestID := response.Header.Get("x-request-id")
		if requestID == "" {
			requestID = response.Header.Get("x-huawei-request-id")
		}
		return nil, response.StatusCode, fail("UPSTREAM_HTTP", safeDiagnostic(response.StatusCode, "", requestID))
	}
	result, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || int64(len(result)) > limit {
		return nil, response.StatusCode, fail("UPSTREAM_RESPONSE_INVALID", "供应商响应读取失败或超出限制")
	}
	return result, response.StatusCode, nil
}

func generate(ctx context.Context, s Snapshot, r Request) ([]byte, error) {
	if r.Source == "FALLBACK" {
		if s.PoolDir != "" {
			return poolImage(s.PoolDir, r.ContentHash)
		}
		if s.GenerationMode == "mock" {
			return mockImage("FALLBACK TEST " + r.ContentHash), nil
		}
		return nil, fail("POOL_UNAVAILABLE", "真实图库需配置TRIAL_POOL_DIR")
	}
	if s.GenerationMode == "mock" {
		return mockImage(r.ContentHash), nil
	}
	if utf8.RuneCountInString(r.FinalPrompt) > 800 {
		return nil, fail("PROMPT_TOO_LONG", "华为云完整提示词最多800字符")
	}
	body := map[string]any{"model": s.HuaweiModel, "prompt": r.FinalPrompt, "size": s.HuaweiSize, "response_format": "b64_json"}
	raw, status, err := callJSON(ctx, strings.TrimRight(s.HuaweiBaseURL, "/")+"/images/generations", s.HuaweiKey, body, 32<<20)
	if err != nil && status == 0 || err != nil && status >= 200 && status < 300 {
		return nil, &generationError{detail: fail("GENERATION_UNKNOWN", "生图调用结果未知，等待核实供应商结果"), unknown: true}
	}
	if status < 200 || status >= 300 {
		unknown := status >= 500 || status == 408
		code, message := "GENERATION_REJECTED", "生图服务明确拒绝请求"
		if unknown {
			code, message = "GENERATION_UNKNOWN", "生图服务结果未知，等待核实供应商结果"
		}
		if diagnostic, ok := err.(*Error); ok {
			message += "（" + diagnostic.Message + "）"
		}
		return nil, &generationError{detail: fail(code, message), unknown: unknown}
	}
	var response struct {
		Data []struct {
			B64 string `json:"b64_json"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &response) != nil || len(response.Data) != 1 || response.Data[0].B64 == "" {
		return nil, &generationError{detail: fail("GENERATION_UNKNOWN", "生图响应缺少可验证结果，等待核实"), unknown: true}
	}
	encoded := response.Data[0].B64
	if strings.HasPrefix(encoded, "data:") {
		prefix, content, ok := strings.Cut(encoded, ",")
		if !ok || !strings.HasPrefix(prefix, "data:image/") || !strings.HasSuffix(prefix, ";base64") {
			return nil, fail("INVALID_IMAGE", "生图图片编码无效")
		}
		encoded = content
	}
	imageBytes, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fail("INVALID_IMAGE", "生图图片Base64无效")
	}
	return imageBytes, nil
}

func reviewImage(ctx context.Context, s Snapshot, raw []byte, mime string) (*Review, error) {
	if !s.ReviewEnabled {
		return &Review{Verdict: "SKIPPED", Reason: "图片后审已关闭"}, nil
	}
	imageURL := "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(raw)
	body := map[string]any{
		"model": s.ReviewModel, "temperature": 0, "max_tokens": 400,
		"messages": []any{
			map[string]any{"role": "system", "content": s.ReviewRule},
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": "检查这幅图片，按规则输出JSON判定。"},
				map[string]any{"type": "image_url", "image_url": map[string]string{"url": imageURL}},
			}},
		},
	}
	rawResponse, status, err := callJSON(ctx, strings.TrimRight(s.ReviewBaseURL, "/")+"/chat/completions", s.ReviewKey, body, 1<<20)
	if err != nil || status < 200 || status >= 300 {
		message := "图片后审服务调用失败"
		if diagnostic, ok := err.(*Error); ok && diagnostic.Code == "UPSTREAM_HTTP" {
			message += "（" + diagnostic.Message + "）"
		}
		return nil, fail("REVIEW_FAILED", message)
	}
	var response struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(rawResponse, &response) != nil || len(response.Choices) == 0 {
		return nil, fail("REVIEW_INVALID", "图片后审响应无效")
	}
	content := strings.TrimSpace(response.Choices[0].Message.Content)
	content = strings.TrimPrefix(content, "```json")
	content = strings.TrimPrefix(content, "```")
	content = strings.TrimSuffix(content, "```")
	var result Review
	if json.Unmarshal([]byte(strings.TrimSpace(content)), &result) != nil || (result.Verdict != "PASS" && result.Verdict != "DENIED") {
		return nil, fail("REVIEW_INVALID", "图片后审判定格式无效")
	}
	// 供应商理由可含连接信息；节点只向主节点返回固定、可审计的判定说明。
	if result.Verdict == "PASS" {
		result.Reason = "图片后审通过"
	} else {
		result.Reason = "图片后审未通过"
	}
	return &result, nil
}

func safeIdentifier(value string) string {
	if len(value) > 128 {
		return ""
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return ""
		}
	}
	return value
}

func safeDiagnostic(status int, code, requestID string) string {
	message := fmt.Sprintf("HTTP %d", status)
	if code = safeIdentifier(code); code != "" {
		message += " / " + code
	}
	if requestID = safeIdentifier(requestID); requestID != "" {
		message += " / RequestID=" + requestID
	}
	return message
}
