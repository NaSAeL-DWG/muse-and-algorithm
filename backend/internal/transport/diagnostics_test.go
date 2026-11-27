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
	"testing"

	"ai-gallery/backend/internal/ai"
	"ai-gallery/backend/internal/application"
	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
)

func TestAdminModelsAndCapabilityErrorsExposeSanitizedDiagnostics(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-ID", "vendor_request_123")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"code":"invalid_channel","type":"provider_error","message":"channel model-service is unavailable; pool-first-secret pool-other-secret password=private-password"}}`)
	}))
	defer upstream.Close()
	db := testDatabase(t)
	hash, _ := bcrypt.GenerateFromPassword([]byte("a-long-test-password"), bcrypt.MinCost)
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	app, err := application.New(db, application.Options{MediaRoot: t.TempDir(), MasterKey: make([]byte, 32), PasswordHash: hash, Logger: logger, AllowHTTP: true, DefaultAI: ai.Config{BaseURL: upstream.URL, Model: "test-model", APIKey: "pool-first-secret", APIKeys: []string{"pool-first-secret", "pool-other-secret"}}})
	if err != nil {
		t.Fatal(err)
	}
	adminToken, admin, err := app.Login(context.Background(), "a-long-test-password", "test")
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
		fields := map[string]json.RawMessage{"expectedVersion": json.RawMessage(jsonNumber(version))}
		if kind == "generation" {
			fields["source"] = json.RawMessage(`"AI"`)
		} else {
			fields["precheck"] = json.RawMessage(`{"keywordEnabled":true,"aiEnabled":true}`)
		}
		draft, err := app.SaveConfig(context.Background(), strings.ToUpper(kind), fields, "test-admin")
		if err != nil {
			t.Fatal(err)
		}
		for _, action := range []string{"models", "test"} {
			input := map[string]any{"baseUrl": upstream.URL, "expectedVersion": draft}
			if action == "test" {
				input = map[string]any{"draftVersion": draft}
			}
			body, _ := json.Marshal(input)
			request := httptest.NewRequest(http.MethodPost, "http://salon.test/api/admin/"+kind+"/config/"+action, bytes.NewReader(body))
			request.AddCookie(&http.Cookie{Name: "gallery_admin", Value: adminToken})
			request.Header.Set("Origin", "http://salon.test")
			request.Header.Set("X-CSRF-Token", admin.CSRF)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			var value struct {
				Details application.ErrorDetails `json:"details"`
			}
			if response.Code != 422 || json.Unmarshal(response.Body.Bytes(), &value) != nil || value.Details.UpstreamStatus != 400 || value.Details.UpstreamCode != "invalid_channel" || value.Details.UpstreamType != "provider_error" || value.Details.UpstreamRequestID != "vendor_request_123" || !strings.Contains(value.Details.SourceMessage, "model-service is unavailable") {
				t.Fatalf("%s/%s未公开源诊断: %d %s", kind, action, response.Code, response.Body.String())
			}
			for _, secret := range []string{"pool-first-secret", "pool-other-secret", "private-password"} {
				if strings.Contains(response.Body.String(), secret) || strings.Contains(logs.String(), secret) {
					t.Fatal("管理员源诊断泄漏凭据")
				}
			}
		}
	}
	if !strings.Contains(logs.String(), "model-service is unavailable") || !strings.Contains(logs.String(), "invalid_channel") {
		t.Fatal("运行日志未保留脱敏源报错")
	}
}

func jsonNumber(value int64) []byte {
	raw, _ := json.Marshal(value)
	return raw
}

func TestErrorDetailsRequireAdminIdentityAndAdminPath(t *testing.T) {
	app, err := application.New(testDatabase(t), application.Options{MediaRoot: t.TempDir(), MasterKey: make([]byte, 32), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		path, role string
		want       bool
	}{{"/api/generations", "PARTICIPANT", false}, {"/api/generations", "ADMIN", false}, {"/api/admin/config", "", false}, {"/api/admin/config", "PARTICIPANT", false}, {"/api/admin/config", "ADMIN", true}} {
		router := gin.New()
		h := apiHandler{app: app, logger: app.Logger()}
		router.GET(test.path, func(c *gin.Context) {
			c.Set("identity", application.Session{Role: test.role})
			h.respond(c, nil, &application.APIError{Status: 422, Code: "UPSTREAM_ERROR", Message: "调用失败", Details: &application.ErrorDetails{UpstreamStatus: 502, SourceMessage: "admin-only-source"}})
		})
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://salon.test"+test.path, nil))
		if strings.Contains(response.Body.String(), `"details"`) != test.want || strings.Contains(response.Body.String(), "admin-only-source") != test.want {
			t.Fatalf("诊断权限边界错误: path=%s role=%s %s", test.path, test.role, response.Body.String())
		}
	}
}
