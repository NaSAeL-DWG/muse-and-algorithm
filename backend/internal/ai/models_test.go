package ai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestListModelsRequestAndNormalization(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer model-pool-key" {
			t.Errorf("模型请求不匹配: %s %s", r.Method, r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		if len(body) != 0 || r.Header.Get("Content-Type") != "" {
			t.Error("模型GET请求携带了正文")
		}
		_, _ = io.WriteString(w, `{"object":"list","data":[{"id":" image-a ","owned_by":"vendor"},{"id":"image-a"},{"id":""},{"id":"review-b"}]}`)
	}))
	defer server.Close()
	items, err := ListModels(context.Background(), Config{BaseURL: server.URL + "/v1///", APIKeys: []string{"model-pool-key", "second-key"}, AllowHTTP: true})
	if err != nil || !reflect.DeepEqual(items, []Model{{ID: "image-a"}, {ID: "review-b"}}) {
		t.Fatalf("模型归一化失败: %+v %v", items, err)
	}
}

func TestListModelsHTTPFailures(t *testing.T) {
	for _, test := range []struct {
		status int
		code   string
	}{{401, "AUTH_FAILED"}, {403, "AUTH_FAILED"}, {404, "MODELS_NOT_SUPPORTED"}, {405, "MODELS_NOT_SUPPORTED"}, {501, "MODELS_NOT_SUPPORTED"}, {429, "RATE_LIMITED"}, {302, "UNSUPPORTED_REDIRECT"}, {503, "UPSTREAM_ERROR"}} {
		t.Run(fmt.Sprint(test.status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Retry-After", "2")
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, `{"error":{"message":"secret-key https://private.invalid"}}`)
			}))
			defer server.Close()
			_, err := ListModels(context.Background(), Config{BaseURL: server.URL, APIKey: "test-key", AllowHTTP: true})
			var classified *CallError
			if !errors.As(err, &classified) || classified.Code != test.code || strings.Contains(err.Error(), "secret-key") {
				t.Fatalf("模型HTTP错误分类: %+v", classified)
			}
			if test.status == 429 && classified.RetryAfter != 2*time.Second {
				t.Fatal("未保留上游限流时间")
			}
		})
	}
}

func TestListModelsResponseValidation(t *testing.T) {
	tooMany := make([]Model, maxModelCount+1)
	for index := range tooMany {
		tooMany[index].ID = fmt.Sprint(index)
	}
	tooManyJSON, _ := json.Marshal(map[string]any{"data": tooMany})
	for _, test := range []struct {
		name string
		body string
		code string
	}{
		{"malformed", `<html>upstream</html>`, "INVALID_RESPONSE"},
		{"missing", `{}`, "INVALID_RESPONSE"},
		{"null", `{"data":null}`, "INVALID_RESPONSE"},
		{"empty", `{"data":[]}`, "EMPTY_MODELS"},
		{"blank", `{"data":[{"id":" "}]}`, "EMPTY_MODELS"},
		{"type", `{"data":[{"id":123}]}`, "INVALID_RESPONSE"},
		{"control", `{"data":[{"id":"bad\nmodel"}]}`, "INVALID_RESPONSE"},
		{"long", `{"data":[{"id":"` + strings.Repeat("m", maxModelIDLength+1) + `"}]}`, "INVALID_RESPONSE"},
		{"count", string(tooManyJSON), "INVALID_RESPONSE"},
		{"bodyLimit", strings.Repeat(" ", maxModelsResponseBytes+1), "INVALID_RESPONSE"},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, test.body)
			}))
			defer server.Close()
			_, err := ListModels(context.Background(), Config{BaseURL: server.URL, AllowHTTP: true})
			var classified *CallError
			if !errors.As(err, &classified) || classified.Code != test.code {
				t.Fatalf("模型响应校验错误: %+v", classified)
			}
		})
	}
}

func TestListModelsRedirectAndTimeout(t *testing.T) {
	var redirected atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected.Add(1)
	}))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/models", http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	_, err := ListModels(context.Background(), Config{BaseURL: server.URL, APIKey: "redirect-secret", AllowHTTP: true})
	var classified *CallError
	if !errors.As(err, &classified) || classified.Code != "UNSUPPORTED_REDIRECT" || redirected.Load() != 0 {
		t.Fatalf("模型请求跟随了重定向: %v", err)
	}
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer slow.Close()
	_, err = ListModels(context.Background(), Config{BaseURL: slow.URL, AllowHTTP: true, Timeout: 30 * time.Millisecond})
	if !errors.As(err, &classified) || classified.Code != "TIMEOUT" {
		t.Fatalf("模型请求未遵循超时: %v", err)
	}
	for _, baseURL := range []string{"http://untrusted.invalid/v1", "https://user:password@private.invalid", "https://private.invalid?key=secret"} {
		_, err = ListModels(context.Background(), Config{BaseURL: baseURL})
		if !errors.As(err, &classified) || classified.Code != "INVALID_CONFIG" {
			t.Fatalf("模型地址未校验: %s %v", baseURL, err)
		}
	}
}

func TestListModelsAuthenticationDoesNotDisableGenerationKey(t *testing.T) {
	var picture bytes.Buffer
	if err := png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.Header.Get("Authorization") != "Bearer generation-secret" {
			t.Error("绘图调用未携带有效凭据")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]string{"b64_json": base64.StdEncoding.EncodeToString(picture.Bytes())}}})
	}))
	defer server.Close()
	cfg := Config{BaseURL: server.URL, APIKey: "generation-secret", Model: "image-model", AllowHTTP: true}
	_, _ = ListModels(context.Background(), cfg)
	if _, _, err := Generate(context.Background(), cfg, "校园图书馆"); err != nil {
		t.Fatalf("模型列表权限错误影响了绘图凭据: %v", err)
	}
}
