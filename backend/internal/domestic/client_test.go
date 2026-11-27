package domestic

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientRequiresBoundedSingleJSONAndSanitizesErrors(t *testing.T) {
	cases := []struct {
		name, contentType, body string
		status                  int
		code                    string
	}{
		{"image", "image/png", "image-bytes", 200, "INVALID_NODE_RESPONSE"},
		{"trailing", "application/json", `{"ok":true}{"extra":true}`, 200, "INVALID_NODE_RESPONSE"},
		{"too-large", "application/json", `{"value":"` + strings.Repeat("x", 4<<20) + `"}`, 200, "INVALID_NODE_RESPONSE"},
		{"unsafe-error", "application/json", `{"code":"https://secret.invalid/token","message":"provider-key-secret"}`, 400, "NODE_REQUEST_FAILED"},
		{"safe-error", "application/json", `{"code":"UNKNOWN_RECOVERY_UNSUPPORTED","message":"provider-key-secret"}`, 409, "UNKNOWN_RECOVERY_UNSUPPORTED"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", test.contentType)
				w.WriteHeader(test.status)
				w.Write([]byte(test.body))
			}))
			defer server.Close()
			client, err := New(server.URL, "node-test-token-at-least-24-chars")
			if err != nil {
				t.Fatal(err)
			}
			var output map[string]any
			err = client.JSON(context.Background(), "GET", "/test", map[string]any{"apiKey": "provider-key-secret"}, &output)
			var classified *Error
			if !errors.As(err, &classified) || classified.Code != test.code || strings.Contains(classified.Message, "provider-key-secret") {
				t.Fatalf("响应边界错误: %+v", err)
			}
		})
	}
}

func TestNodeGatewayAndMessageFailuresKeepSafeDiagnostic(t *testing.T) {
	for _, jsonError := range []bool{false, true} {
		t.Run(map[bool]string{false: "gateway", true: "json-message"}[jsonError], func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Request-ID", "node-request-123")
				if jsonError {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(422)
					w.Write([]byte(`{"code":"NODE_PROVIDER_FAILED","message":"domestic executor unavailable request-secret-input plain-provider-key node-sensitive-token-at-least-24-chars"}`))
					return
				}
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(503)
				w.Write([]byte("domestic executor unavailable request-secret-input plain-provider-key node-sensitive-token-at-least-24-chars Bearer secret https://storage.test/result?signature=private-signature"))
			}))
			defer server.Close()
			client, err := New(server.URL, "node-sensitive-token-at-least-24-chars")
			if err != nil {
				t.Fatal(err)
			}
			err = client.JSON(context.Background(), "PUT", "/internal/v1/jobs/job", map[string]any{"prompt": "request-secret-input", "generation": map[string]any{"apiKeys": []string{"plain-provider-key"}}}, nil)
			var failure *Error
			if !errors.As(err, &failure) || failure.Details == nil || !strings.Contains(failure.Details.SourceMessage, "domestic executor unavailable") || failure.Details.UpstreamRequestID != "node-request-123" {
				t.Fatal("节点故障诊断丢失", err)
			}
			for _, secret := range []string{"request-secret-input", "plain-provider-key", "node-sensitive-token-at-least-24-chars", "private-signature"} {
				if strings.Contains(failure.Details.SourceMessage, secret) || strings.Contains(failure.Message, secret) {
					t.Fatal("节点故障诊断泄漏请求内容", secret)
				}
			}
		})
	}
}

type failingNodeTransport struct{}

func (failingNodeTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("dial tcp: node connection refused token=node-sensitive-token-at-least-24-chars")
}

func TestNodeNetworkFailureKeepsSanitizedCause(t *testing.T) {
	client, err := New("https://domestic.test", "node-sensitive-token-at-least-24-chars")
	if err != nil {
		t.Fatal(err)
	}
	client.HTTP = &http.Client{Transport: failingNodeTransport{}}
	err = client.JSON(context.Background(), "GET", "/internal/health/ready", nil, nil)
	var failure *Error
	if !errors.As(err, &failure) || failure.Details == nil || !strings.Contains(failure.Details.SourceMessage, "node connection refused") || strings.Contains(failure.Details.SourceMessage, client.Token) {
		t.Fatalf("节点网络原始原因丢失或泄漏令牌: %+v", failure)
	}
}

func TestDiagnosticDetailsRedactRequestKeysAndNodeToken(t *testing.T) {
	const providerKey = "provider-sensitive-test-key"
	const nodeToken = "node-sensitive-token-at-least-24-chars"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(422)
		w.Write([]byte(`{"code":"MODEL_UNAVAILABLE","details":{"upstreamStatus":400,"upstreamCode":"invalid_model","sourceMessage":"model unavailable apiKey=` + providerKey + ` token=` + nodeToken + ` https://service.test/failure?credential=private"}}`))
	}))
	defer server.Close()
	client, err := New(server.URL, nodeToken)
	if err != nil {
		t.Fatal(err)
	}
	err = client.JSON(context.Background(), "POST", "/internal/v1/diagnostics", map[string]any{"generation": map[string]any{"apiKeys": []string{providerKey}}}, nil)
	var classified *Error
	if !errors.As(err, &classified) || classified.Details == nil {
		t.Fatalf("源诊断丢失: %v", err)
	}
	message := classified.Details.SourceMessage
	if !strings.Contains(message, "model unavailable") || strings.Contains(message, providerKey) || strings.Contains(message, nodeToken) || strings.Contains(message, "credential=private") {
		t.Fatalf("诊断脱敏错误: %s", message)
	}
}

func TestNodeConnectionRequiresPrivateTunnelOrHTTPS(t *testing.T) {
	for _, address := range []string{"http://8.8.8.8:8092", "http://domestic.example:8092"} {
		if _, err := New(address, "node-test-token-at-least-24-chars"); err == nil {
			t.Errorf("接受了公网明文令牌连接 %s", address)
		}
	}
	if _, err := New("http://127.0.0.1:8092", "short"); err == nil {
		t.Error("接受了过短节点令牌")
	}
}
