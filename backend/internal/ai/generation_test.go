package ai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
)

func TestGenerationBase64AndUnknownAcceptance(t *testing.T) {
	var pngBytes bytes.Buffer
	_ = png.Encode(&pngBytes, image.NewRGBA(image.Rect(0, 0, 3, 2)))
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]string{"b64_json": base64.StdEncoding.EncodeToString(pngBytes.Bytes())}}})
	}))
	defer server.Close()
	raw, mime, err := Generate(context.Background(), Config{BaseURL: server.URL, Model: "image-test", AllowHTTP: true}, "校园花园")
	if err != nil || !bytes.Equal(raw, pngBytes.Bytes()) || mime != "image/png" || calls.Load() != 1 {
		t.Fatalf("绘图规范化失败: %s %v", mime, err)
	}
	for _, test := range []struct {
		status         int
		body           string
		unknown, retry bool
	}{{503, `{}`, true, false}, {503, `{"error":{"code":"not_accepted"}}`, false, true}, {429, `{}`, false, true}, {202, `{"id":"task_123"}`, true, false}, {200, `{"data":[]}`, true, false}} {
		remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(test.status)
			_, _ = w.Write([]byte(test.body))
		}))
		_, _, err := Generate(context.Background(), Config{BaseURL: remote.URL, Model: "image-test", AllowHTTP: true, MaxRetries: 3}, "校园花园")
		remote.Close()
		var callErr *CallError
		if !errors.As(err, &callErr) || callErr.Unknown != test.unknown || callErr.Retryable != test.retry {
			t.Fatalf("生成错误分类: status=%d %+v", test.status, callErr)
		}
		if test.status == 202 && callErr.TaskID != "task_123" {
			t.Fatal("未保留异步任务ID")
		}
	}
	if GenerationCapabilities(Config{}).TaskQuery {
		t.Fatal("兼容协议不存在通用任务查询能力")
	}
}

func TestGenerationURLAndExplicitIdempotency(t *testing.T) {
	var pngBytes bytes.Buffer
	_ = png.Encode(&pngBytes, image.NewRGBA(image.Rect(0, 0, 3, 2)))
	var requestKey string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/asset" {
			if r.Header.Get("Authorization") != "" {
				t.Error("图片下载携带了供应商凭据")
			}
			_, _ = w.Write(pngBytes.Bytes())
			return
		}
		requestKey = r.Header.Get("Idempotency-Key")
		var request struct {
			Size string `json:"size"`
		}
		if json.NewDecoder(r.Body).Decode(&request) != nil || request.Size != "1536x1024" {
			t.Error("显式风格尺寸未传给绘图服务")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]string{"url": "http://" + r.Host + "/asset"}}})
	}))
	defer server.Close()
	parsed, _ := url.Parse(server.URL)
	cfg := Config{BaseURL: server.URL, Model: "image-test", APIKey: "test-secret", AllowHTTP: true, IdempotencyKey: "job_123", AllowedImageHosts: []string{parsed.Host}, Size: "1536x1024"}
	if _, _, err := Generate(context.Background(), cfg, "校园花园"); err != nil {
		t.Fatal(err)
	}
	if requestKey != "" {
		t.Fatal("未确认能力时发送了幂等键")
	}
	cfg.SupportsIdempotency = true
	if _, _, err := Generate(context.Background(), cfg, "校园花园"); err != nil || requestKey != "job_123" {
		t.Fatalf("显式幂等键能力: %q %v", requestKey, err)
	}
}
