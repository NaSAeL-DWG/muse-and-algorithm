package ai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestHuaweiGenerationRequestAndBase64Formats(t *testing.T) {
	var pngBytes, jpegBytes bytes.Buffer
	_ = png.Encode(&pngBytes, image.NewRGBA(image.Rect(0, 0, 3, 2)))
	_ = jpeg.Encode(&jpegBytes, image.NewRGBA(image.Rect(0, 0, 3, 2)), nil)
	for _, test := range []struct {
		name, prefix, mime, size string
		image                    []byte
	}{
		{name: "纯Base64", mime: "image/png", image: pngBytes.Bytes()},
		{name: "DataURI", prefix: "data:image/jpg;base64,", mime: "image/jpeg", size: "1536x1024", image: jpegBytes.Bytes()},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/images/generations" || r.Header.Get("Authorization") != "Bearer huawei-test-secret" || r.Header.Get("Content-Type") != "application/json" {
					t.Errorf("华为调用地址或认证错误: %s %s", r.Method, r.URL.Path)
				}
				if r.Header.Get("Idempotency-Key") != "" {
					t.Error("华为接口发送了未经确认的幂等键")
				}
				var payload map[string]any
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Error(err)
				}
				expectedSize := test.size
				if expectedSize == "" {
					expectedSize = "1024x1024"
				}
				if payload["model"] != "qwen-image" || payload["prompt"] != "校园花园" || payload["size"] != expectedSize || payload["response_format"] != "b64_json" || len(payload) != 4 {
					t.Errorf("华为请求参数错误: %#v", payload)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"url": nil, "b64_json": test.prefix + base64.StdEncoding.EncodeToString(test.image)}}})
			}))
			defer server.Close()
			cfg := Config{Provider: GenerationProviderHuaweiMAAS, BaseURL: server.URL + "/v1", Model: "qwen-image", APIKey: "huawei-test-secret", AllowHTTP: true, Size: test.size, SupportsIdempotency: true, IdempotencyKey: "job_test"}
			raw, mime, err := Generate(context.Background(), cfg, "校园花园")
			if err != nil || mime != test.mime || !bytes.Equal(raw, test.image) {
				t.Fatalf("华为图片规范化失败: mime=%s err=%v", mime, err)
			}
		})
	}
}

func TestHuaweiGenerationPromptLimitAndCapabilities(t *testing.T) {
	var calls atomic.Int32
	var pngBytes bytes.Buffer
	_ = png.Encode(&pngBytes, image.NewRGBA(image.Rect(0, 0, 3, 2)))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]string{"b64_json": base64.StdEncoding.EncodeToString(pngBytes.Bytes())}}})
	}))
	defer server.Close()
	cfg := Config{Provider: GenerationProviderHuaweiMAAS, BaseURL: server.URL, Model: "qwen-image", AllowHTTP: true}
	if _, _, err := Generate(context.Background(), cfg, strings.Repeat("林", 800)); err != nil {
		t.Fatalf("800字提示词被拒绝: %v", err)
	}
	_, _, err := Generate(context.Background(), cfg, strings.Repeat("林", 801))
	var classified *CallError
	if !errors.As(err, &classified) || classified.Code != "GENERATION_PROMPT_TOO_LONG" || classified.Unknown || classified.Retryable || calls.Load() != 1 {
		t.Fatalf("超长提示词应在请求前拒绝: err=%v calls=%d", err, calls.Load())
	}
	cfg.Provider = "UNSUPPORTED"
	_, _, err = Generate(context.Background(), cfg, "校园")
	if !errors.As(err, &classified) || classified.Code != "INVALID_CONFIG" || calls.Load() != 1 {
		t.Fatalf("未知协议应在请求前拒绝: %v", err)
	}
	capabilities := GenerationCapabilities(Config{Provider: GenerationProviderHuaweiMAAS, SupportsIdempotency: true})
	if capabilities.TaskQuery || capabilities.Idempotency || capabilities.PromptMaxCharacters != 800 || strings.Join(capabilities.ResponseFormats, ",") != "b64_json" {
		t.Fatalf("华为能力声明错误: %+v", capabilities)
	}
	legacy := GenerationCapabilities(Config{})
	if NormalizeGenerationProvider("") != GenerationProviderOpenAI || legacy.PromptMaxCharacters != 0 || strings.Join(legacy.ResponseFormats, ",") != "url,b64_json" {
		t.Fatalf("旧兼容协议发生变化: %+v", legacy)
	}
}

func TestHuaweiGenerationErrorClassification(t *testing.T) {
	for _, test := range []struct {
		name, body, code string
		status           int
		unknown, retry   bool
	}{
		{name: "认证失败", status: 401, body: `{}`, code: "AUTH_FAILED"},
		{name: "参数错误", status: 400, body: `{"error":{"code":"bad_request"}}`, code: "INVALID_REQUEST"},
		{name: "限流", status: 429, body: `{}`, code: "RATE_LIMITED", retry: true},
		{name: "受理不确定", status: 503, body: `{}`, code: "UPSTREAM_ERROR", unknown: true},
		{name: "无图片响应", status: 200, body: `{"data":[]}`, code: "GENERATION_RESULT_UNKNOWN", unknown: true},
		{name: "错误Base64", status: 200, body: `{"data":[{"b64_json":"data:image/jpg;base64,broken"}]}`, code: "INVALID_IMAGE"},
		{name: "错误DataURI类型", status: 200, body: `{"data":[{"b64_json":"data:text/plain;base64,YQ=="}]}`, code: "INVALID_IMAGE"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("X-Request-ID", "huawei_request_123")
				w.WriteHeader(test.status)
				_, _ = w.Write([]byte(test.body))
			}))
			defer server.Close()
			_, _, err := Generate(context.Background(), Config{Provider: GenerationProviderHuaweiMAAS, BaseURL: server.URL, Model: "qwen-image", APIKey: "huawei-error-test", AllowHTTP: true, MaxRetries: 3}, "校园")
			var classified *CallError
			if !errors.As(err, &classified) || classified.Code != test.code || classified.Unknown != test.unknown || classified.Retryable != test.retry || classified.ProviderRequestID != "huawei_request_123" || calls.Load() != 1 {
				t.Fatalf("华为错误分类或单次调用边界错误: %+v calls=%d", classified, calls.Load())
			}
		})
	}
}
