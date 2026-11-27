package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"ai-gallery/backend/internal/application"
	"ai-gallery/backend/internal/logmonitor"
	"golang.org/x/crypto/bcrypt"
)

func TestAdminLogsAuthenticationIncrementalAndSafeHTTP(t *testing.T) {
	db := testDatabase(t)
	password := "log-monitor-admin-password"
	hash, _ := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	app, err := application.New(db, application.Options{MediaRoot: t.TempDir(), MasterKey: make([]byte, 32), PasswordHash: hash, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouter(db, slog.Default(), app)
	request := func(method, path, body string, cookies []*http.Cookie, csrf string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://salon.test"+path, bytes.NewBufferString(body))
		req.Header.Set("Origin", "http://salon.test")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer private-authorization")
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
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
	readPage := func(path string, cookies []*http.Cookie) logmonitor.Page {
		t.Helper()
		response := request("GET", path, "", cookies, "", 200)
		if response.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("管理员日志允许缓存")
		}
		var page logmonitor.Page
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		return page
	}
	request("GET", "/api/admin/logs", "", nil, "", 401)
	participantToken, _, err := app.Session(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	request("GET", "/api/admin/logs", "", []*http.Cookie{{Name: "gallery_session", Value: participantToken}}, "", 401)
	login := request("POST", "/api/admin/login", `{"password":"`+password+`"}`, nil, "", 200)
	cookies := login.Result().Cookies()
	var session struct {
		CSRF string `json:"csrfToken"`
	}
	if err := json.Unmarshal(login.Body.Bytes(), &session); err != nil {
		t.Fatal(err)
	}
	first := readPage("/api/admin/logs", cookies)
	if len(first.Items) != 1 || first.Items[0].Message != "管理员登录成功" || first.Items[0].Service != "Admin_Config" || first.Items[0].Operation != "Login" || first.Capacity != 1000 {
		t.Fatalf("管理员登录事件没有进入同一日志流: %+v", first)
	}
	for _, suffix := range []string{"?limit=", "?limit=0", "?limit=501", "?limit=abc", "?limit=1&limit=2", "?after=invalid"} {
		request("GET", "/api/admin/logs"+suffix, "", cookies, "", 422)
	}
	request("GET", "/api/health/live", "", nil, "", 200)
	request("GET", "/api/health/ready", "", nil, "", 200)
	idle := readPage("/api/admin/logs?after="+url.QueryEscape(first.NextCursor), cookies)
	if len(idle.Items) != 0 || idle.NextCursor != first.NextCursor {
		t.Fatalf("日志轮询或健康探针导致刷屏: %+v", idle)
	}
	request("GET", "/api/admin/activities?apiKey=private-query", "", cookies, "", 200)
	app.Logger().Info("任务开始处理", "jobId", "job_incremental")
	app.Logger().Error("raw-upstream-private-message", "error", "private-upstream-body", "apiKey", "private-provider-key")
	next := readPage("/api/admin/logs?limit=1&after="+url.QueryEscape(first.NextCursor), cookies)
	if len(next.Items) != 1 || !next.HasMore || next.Items[0].Attributes["jobId"] != "job_incremental" {
		t.Fatalf("分页没有保持增量顺序: %+v", next)
	}
	last := readPage("/api/admin/logs?after="+url.QueryEscape(next.NextCursor), cookies)
	if len(last.Items) != 1 || last.Items[0].Message != "应用日志" || last.HasMore {
		t.Fatalf("原始上游消息未脱敏或重复读取: %+v", last)
	}
	all := readPage("/api/admin/logs", cookies)
	raw, _ := json.Marshal(all)
	for _, forbidden := range []string{password, session.CSRF, cookies[0].Value, participantToken, "private-authorization", "private-query", "private-message", "private-upstream-body", "private-provider-key"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("日志接口泄露凭据或请求内容: %s", forbidden)
		}
	}
	for _, entry := range all.Items {
		if entry.Message == "HTTP请求完成" || entry.Attributes["route"] != nil {
			t.Fatal("逐条HTTP访问进入核心服务日志")
		}
	}
	request("POST", "/api/admin/logout", `{}`, cookies, session.CSRF, 200)
	request("GET", "/api/admin/logs?after="+url.QueryEscape(last.NextCursor), "", cookies, "", 401)
	// 过期与撤销会话都复用管理员权限校验。
	login = request("POST", "/api/admin/login", `{"password":"`+password+`"}`, nil, "", 200)
	if _, err := db.Exec(`UPDATE sessions SET expires_at='2000-01-01T00:00:00Z' WHERE role='ADMIN'`); err != nil {
		t.Fatal(err)
	}
	request("GET", "/api/admin/logs", "", login.Result().Cookies(), "", 401)
}
