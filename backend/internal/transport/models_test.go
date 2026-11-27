package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"ai-gallery/backend/internal/ai"
	"ai-gallery/backend/internal/application"
	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
)

func TestModelDiscoveryRequiresAdminOriginAndCSRF(t *testing.T) {
	var upstreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		if r.Header.Get("Authorization") != "Bearer stored-provider-secret" {
			t.Error("模型请求未使用服务端已存凭据")
		}
		_, _ = io.WriteString(w, `{"data":[{"id":"provider-model","owned_by":"vendor"}]}`)
	}))
	defer upstream.Close()
	db := testDatabase(t)
	hash, _ := bcrypt.GenerateFromPassword([]byte("a-long-test-password"), bcrypt.MinCost)
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	app, err := application.New(db, application.Options{MediaRoot: t.TempDir(), MasterKey: make([]byte, 32), PasswordHash: hash, Logger: logger, AllowHTTP: true, DefaultAI: ai.Config{BaseURL: upstream.URL, APIKey: "stored-provider-secret"}})
	if err != nil {
		t.Fatal(err)
	}
	adminToken, admin, err := app.Login(context.Background(), "a-long-test-password", "test")
	if err != nil {
		t.Fatal(err)
	}
	participantToken, _, err := app.Session(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	router := NewRouter(db, logger, app)
	for _, kind := range []string{"generation", "moderation"} {
		view, err := app.ConfigView(context.Background(), strings.ToUpper(kind))
		if err != nil {
			t.Fatal(err)
		}
		version := view["active"].(map[string]any)["configVersion"].(int64)
		body, _ := json.Marshal(map[string]any{"baseUrl": upstream.URL, "expectedVersion": version})
		request := func(origin, csrf string, cookies []*http.Cookie, want int) *httptest.ResponseRecorder {
			t.Helper()
			req := httptest.NewRequest(http.MethodPost, "http://salon.test/api/admin/"+kind+"/config/models", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", origin)
			req.Header.Set("X-CSRF-Token", csrf)
			for _, cookie := range cookies {
				req.AddCookie(cookie)
			}
			response := httptest.NewRecorder()
			router.ServeHTTP(response, req)
			if response.Code != want {
				t.Fatalf("%s模型发现状态: %d %s", kind, response.Code, response.Body.String())
			}
			return response
		}
		adminCookies := []*http.Cookie{{Name: "gallery_admin", Value: adminToken}}
		request("http://salon.test", "", nil, 401)
		request("http://salon.test", admin.CSRF, []*http.Cookie{{Name: "gallery_admin", Value: participantToken}}, 401)
		request("http://salon.test", "", adminCookies, 403)
		request("https://external.invalid", admin.CSRF, adminCookies, 403)
		request("http://salon.test", "wrong-csrf", adminCookies, 403)
		response := request("http://salon.test", admin.CSRF, adminCookies, 200)
		if response.Body.String() != `{"items":[{"id":"provider-model"}]}` || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("模型列表公开响应不匹配: %s", response.Body.String())
		}
	}
	if upstreamCalls.Load() != 2 {
		t.Fatalf("被拒绝的管理请求仍访问供应商: %d", upstreamCalls.Load())
	}
	if strings.Contains(logs.String(), "stored-provider-secret") || strings.Contains(logs.String(), upstream.URL) {
		t.Fatal("模型发现日志包含凭据或供应商地址")
	}
}
