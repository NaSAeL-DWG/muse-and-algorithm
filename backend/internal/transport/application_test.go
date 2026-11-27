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

	"ai-gallery/backend/internal/application"
	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
)

func TestApplicationAuthenticationCSRFAndSecretResponses(t *testing.T) {
	db := testDatabase(t)
	hash, _ := bcrypt.GenerateFromPassword([]byte("a-long-test-password"), bcrypt.MinCost)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	app, err := application.New(db, application.Options{MediaRoot: t.TempDir(), MasterKey: make([]byte, 32), PasswordHash: hash, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	router := NewRouter(db, logger, app)
	request := func(method, path, body, origin, csrf string, cookies []*http.Cookie, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://salon.test"+path, bytes.NewBufferString(body))
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
		req.Header.Set("Content-Type", "application/json")
		for _, cookie := range cookies {
			req.AddCookie(cookie)
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		if response.Code != want {
			t.Fatalf("%s %s: %d %s", method, path, response.Code, response.Body.String())
		}
		return response
	}
	request("GET", "/api/admin/activities", "", "", "", nil, 401)
	request("POST", "/api/session", "", "https://external.invalid", "", nil, 403)
	login := request("POST", "/api/admin/login", `{"password":"a-long-test-password"}`, "http://salon.test", "", nil, 200)
	cookies := login.Result().Cookies()
	var session struct {
		CSRF string `json:"csrfToken"`
	}
	if err := json.Unmarshal(login.Body.Bytes(), &session); err != nil {
		t.Fatal(err)
	}
	request("POST", "/api/admin/activities", `{"name":"未授权写入"}`, "http://salon.test", "", cookies, 403)
	request("POST", "/api/admin/activities", `{"name":"跨站写入"}`, "https://external.invalid", session.CSRF, cookies, 403)
	request("POST", "/api/admin/activities", `{"name":"校园沙龙"}`, "http://salon.test", session.CSRF, cookies, 200)
	items, err := app.Activities(context.Background())
	if err != nil || len(items) != 1 {
		t.Fatal("CSRF失败请求改变了活动数据")
	}
	view := request("GET", "/api/admin/generation/config", "", "", "", cookies, 200)
	var config struct {
		Active struct {
			Version int64 `json:"configVersion"`
		} `json:"active"`
	}
	if err := json.Unmarshal(view.Body.Bytes(), &config); err != nil {
		t.Fatal(err)
	}
	input := map[string]any{"expectedVersion": config.Active.Version, "apiKey": "sensitive-provider-key"}
	raw, _ := json.Marshal(input)
	request("PUT", "/api/admin/generation/config", string(raw), "http://salon.test", session.CSRF, cookies, 200)
	view = request("GET", "/api/admin/generation/config", "", "", "", cookies, 200)
	if strings.Contains(view.Body.String(), "sensitive-provider-key") || strings.Contains(view.Body.String(), "keyCipher") {
		t.Fatal("配置读取暴露了秘密")
	}
	var document string
	if err := db.QueryRow(`SELECT document FROM config_versions WHERE kind='GENERATION' ORDER BY id DESC LIMIT 1`).Scan(&document); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(document, "sensitive-provider-key") {
		t.Fatal("供应商密钥以明文落库")
	}
	request("POST", "/api/admin/logout", `{}`, "http://salon.test", session.CSRF, cookies, 200)
	request("GET", "/api/admin/activities", "", "", "", cookies, 401)
}
