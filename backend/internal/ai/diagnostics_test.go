package ai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestUpstreamDiagnosticExtraction(t *testing.T) {
	for _, test := range []struct {
		body, code, kind, message string
	}{
		{`{"error":{"code":"invalid_model","type":"request_error","message":"model is unavailable"}}`, "invalid_model", "request_error", "model is unavailable"},
		{`{"error_code":"Model.001","error_msg":"service unavailable"}`, "Model.001", "", "service unavailable"},
		{`{"code":40301,"detail":"permission denied"}`, "40301", "", "permission denied"},
		{`{"error":"quota exhausted"}`, "", "", "quota exhausted"},
		{`gateway unavailable`, "", "", "gateway unavailable"},
		{`<html><script>private-script</script><h1>Gateway timeout</h1></html>`, "", "", "Gateway timeout"},
		{`{"data":[{"b64_json":"private-image"}],"choices":[{"message":{"content":"private-chat"}}]}`, "", "", ""},
	} {
		diagnostic := extractUpstreamDiagnostic([]byte(test.body))
		if diagnostic.code != test.code || diagnostic.kind != test.kind || strings.TrimSpace(diagnostic.message) != test.message {
			t.Fatalf("提取源错误失败: %+v", diagnostic)
		}
	}
}

func TestDiagnosticRedactsCredentialsEncodedPathsAndPayloads(t *testing.T) {
	key := "active/key+ alpha"
	cfg := Config{APIKey: key, APIKeys: []string{"second-pool-secret"}}
	encoded := strings.ReplaceAll(url.QueryEscape(key), "%2F", "%2f")
	text := "model unavailable; " + key + " " + encoded + " second-pool-secret Authorization: Bearer unknown-secret password=hunter2 token=private-token https://user:private-password@api.invalid/" + url.PathEscape(key) + "?access_token=query-secret data:image/png;base64,AAABBB " + strings.Repeat("A", 100)
	safe := sanitizeDiagnostic(text, cfg, maxSourceMessageCharacters)
	for _, secret := range []string{key, encoded, "second-pool-secret", "unknown-secret", "hunter2", "private-token", "private-password", "query-secret", "AAABBB", strings.Repeat("A", 100)} {
		if strings.Contains(safe, secret) {
			t.Fatalf("源错误泄漏敏感值 %q: %s", secret, safe)
		}
	}
	if !strings.Contains(safe, "model unavailable") {
		t.Fatal("脱敏丢失了源错误原因")
	}
	payload := sanitizeDiagnostic(`invalid image request; messages: [{"image":"private-picture-request"}]`, cfg, maxSourceMessageCharacters)
	if strings.Contains(payload, "private-picture-request") || !strings.Contains(payload, "invalid image request") {
		t.Fatalf("请求载荷处理错误: %s", payload)
	}
	if utf8.RuneCountInString(sanitizeDiagnostic(strings.Repeat("源错误", 1000), cfg, maxSourceMessageCharacters)) > maxSourceMessageCharacters {
		t.Fatal("源错误超过字符上限")
	}
}

func TestHTTPFailurePreservesSanitizedSourceAndAcceptanceClassification(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-ID", "req_vendor_123")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"code":"service_down","type":"provider_error","message":"channel image-service is offline; first-key second-key Bearer hidden-token"}}`)
	}))
	defer server.Close()
	cfg := Config{BaseURL: server.URL, Model: "image-model", APIKeys: []string{"first-key", "second-key"}, AllowHTTP: true}
	_, _, err := Generate(context.Background(), cfg, "校园图书馆")
	var failure *CallError
	if !errors.As(err, &failure) || failure.Code != "UPSTREAM_ERROR" || !failure.Unknown || failure.Retryable {
		t.Fatalf("源诊断改变了受理分类: %+v", failure)
	}
	if failure.HTTPStatus != 503 || failure.ProviderCode != "service_down" || failure.ProviderType != "provider_error" || failure.ProviderRequestID != "req_vendor_123" || !strings.Contains(failure.SourceMessage, "image-service is offline") {
		t.Fatalf("HTTP源错误信息缺失: %+v", failure)
	}
	for _, secret := range []string{"first-key", "second-key", "hidden-token"} {
		if strings.Contains(failure.SourceMessage, secret) {
			t.Fatal("HTTP源信息泄漏密钥")
		}
	}
	raw, _ := json.Marshal(failure)
	if strings.Contains(string(raw), "image-service is offline") {
		t.Fatal("源消息进入了通用错误序列化")
	}
}

type diagnosticRoundTripper func(*http.Request) (*http.Response, error)

func (f diagnosticRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestNetworkFailurePreservesDNSCause(t *testing.T) {
	previous := apiClient
	t.Cleanup(func() { apiClient = previous })
	apiClient = &http.Client{Transport: diagnosticRoundTripper(func(*http.Request) (*http.Response, error) {
		return nil, &net.DNSError{Err: "no such host", Name: "model-provider.invalid", IsNotFound: true}
	})}
	_, err := ListModels(context.Background(), Config{BaseURL: "https://model-provider.invalid/v1"})
	var failure *CallError
	if !errors.As(err, &failure) || failure.Code != "NETWORK_ERROR" || !strings.Contains(failure.SourceMessage, "no such host") || !strings.Contains(failure.SourceMessage, "model-provider.invalid") {
		t.Fatalf("网络源原因缺失: %+v", failure)
	}
}
