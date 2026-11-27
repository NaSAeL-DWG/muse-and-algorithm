package node

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestProviderDetailsRedactsTaskSecretsAndBoundsMessage(t *testing.T) {
	key := "private-key-for-diagnostics"
	prompt := "私密的用户提示词"
	cfg := ProviderConfig{APIKeys: []string{key}, diagnosticRedactions: []string{prompt}}
	message := "provider reason: " + key + " " + base64.StdEncoding.EncodeToString([]byte(key)) + " " + prompt + " " + url.QueryEscape(prompt) + " https://signed.invalid/object?signature=private-signature data:image/png;base64," + strings.Repeat("QUJD", 40) + " " + strings.Repeat("可读原因", 1000)
	body, err := json.Marshal(map[string]any{"error": map[string]string{"code": "provider_error", "type": "invalid_request", "message": message}})
	if err != nil {
		t.Fatal(err)
	}
	details := providerDetails(400, "safe-request-id", body, cfg)
	if !strings.Contains(details.SourceMessage, "provider reason") || utf8.RuneCountInString(details.SourceMessage) > 2000 {
		t.Fatal("供应商原因应保留且限制在2000字以内")
	}
	for _, secret := range []string{key, base64.StdEncoding.EncodeToString([]byte(key)), prompt, url.QueryEscape(prompt), "private-signature", strings.Repeat("QUJD", 40)} {
		if strings.Contains(details.SourceMessage, secret) {
			t.Fatal("脱敏供应商错误泄漏敏感内容", secret)
		}
	}
	original := &Error{Code: "UPSTREAM_REJECTED", Message: "供应商拒绝请求", Details: details}
	stored := taskError(original)
	if stored.Details == nil || *stored.Details != *details || stored.Details == details {
		t.Fatal("任务错误应复制并保留脱敏诊断")
	}
}

func TestProviderDetailsOmitsEchoedRequestPayload(t *testing.T) {
	message := sanitizeProviderMessage(`provider rejected; request body={"prompt":"private-content"}`, ProviderConfig{})
	if !strings.Contains(message, "provider rejected") || strings.Contains(message, "private-content") {
		t.Fatal("错误中的完整请求正文应省略，保留前面的供应商原因")
	}
}
