package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"ai-gallery/backend/internal/application"
	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
)

type wsSecurityClient struct {
	t      *testing.T
	base   string
	client *http.Client
	csrf   string
}

func (c wsSecurityClient) request(method, path string, input any, want int) map[string]any {
	c.t.Helper()
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			c.t.Fatal(err)
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, c.base+path, body)
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Origin", c.base)
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.csrf != "" {
		req.Header.Set("X-CSRF-Token", c.csrf)
	}
	response, err := c.client.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer response.Body.Close()
	var value map[string]any
	if err := json.NewDecoder(response.Body).Decode(&value); err != nil {
		c.t.Fatal(err)
	}
	if response.StatusCode != want {
		c.t.Fatalf("%s %s: %d %v", method, path, response.StatusCode, value)
	}
	return value
}

func newWSSecurityFixture(t *testing.T) (*application.App, string, wsSecurityClient, wsSecurityClient) {
	t.Helper()
	db := testDatabase(t)
	password := "websocket-test-password"
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	app, err := application.New(db, application.Options{MediaRoot: t.TempDir(), MasterKey: make([]byte, 32), PasswordHash: hash, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	gin.SetMode(gin.TestMode)
	server := httptest.NewServer(NewRouter(db, logger, app))
	t.Cleanup(server.Close)
	login := func() wsSecurityClient {
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		client := wsSecurityClient{t: t, base: server.URL, client: &http.Client{Jar: jar, Timeout: 3 * time.Second}}
		t.Cleanup(client.client.CloseIdleConnections)
		value := client.request(http.MethodPost, "/api/admin/login", map[string]string{"password": password}, http.StatusOK)
		client.csrf = value["csrfToken"].(string)
		return client
	}
	return app, server.URL, login(), login()
}

func adminCookie(t *testing.T, client wsSecurityClient) string {
	t.Helper()
	base, err := url.Parse(client.base)
	if err != nil {
		t.Fatal(err)
	}
	for _, cookie := range client.client.Jar.Cookies(base) {
		if cookie.Name == "gallery_admin" {
			return cookie.Value
		}
	}
	t.Fatal("管理员Cookie缺失")
	return ""
}

func dialSecurityWS(t *testing.T, base, token string, activityID ...string) *websocket.Conn {
	t.Helper()
	headers := http.Header{"Origin": []string{base}}
	if token != "" {
		headers.Set("Cookie", (&http.Cookie{Name: "gallery_admin", Value: token}).String())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	t.Cleanup(cancel)
	address := "ws" + strings.TrimPrefix(base, "http") + "/ws"
	if len(activityID) > 0 {
		address += "?activityId=" + url.QueryEscape(activityID[0])
	}
	connection, _, err := websocket.Dial(ctx, address, &websocket.DialOptions{HTTPHeader: headers})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { connection.CloseNow() })
	return connection
}

// waitForAdminSubscription 通过真实管理事件确认订阅建立，避免握手返回与注册订阅之间的竞争。
func waitForAdminSubscription(t *testing.T, app *application.App, connection *websocket.Conn, control wsSecurityClient) {
	t.Helper()
	probe, unsubscribe := app.Subscribe("", true)
	defer unsubscribe()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { _, _, err := connection.Read(ctx); result <- err }()
	for {
		control.request(http.MethodPost, "/api/admin/activities", map[string]string{"name": "订阅就绪探针"}, http.StatusOK)
		select {
		case <-probe:
		case <-ctx.Done():
			t.Fatal("控制操作未广播事件")
		}
		select {
		case err := <-result:
			if err != nil {
				t.Fatal(err)
			}
			return
		case <-ctx.Done():
			t.Fatal("未观察到管理员订阅事件")
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// TestWebSocketAdminSessionRevocation 验证已升级的连接仍受退出、过期与当前角色约束。
func TestWebSocketAdminSessionRevocation(t *testing.T) {
	for _, kind := range []string{"logout", "expired", "role_changed"} {
		t.Run(kind, func(t *testing.T) {
			app, base, original, control := newWSSecurityFixture(t)
			token := adminCookie(t, original)
			identity, err := app.Authenticate(context.Background(), token)
			if err != nil {
				t.Fatal(err)
			}
			connection := dialSecurityWS(t, base, token)
			waitForAdminSubscription(t, app, connection, control)
			switch kind {
			case "logout":
				original.request(http.MethodPost, "/api/admin/logout", map[string]any{}, http.StatusOK)
			case "expired":
				if _, err := app.DB.Exec(`UPDATE sessions SET expires_at=? WHERE token_hash=?`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano), identity.Hash); err != nil {
					t.Fatal(err)
				}
			case "role_changed":
				if _, err := app.DB.Exec(`UPDATE sessions SET role='PARTICIPANT' WHERE token_hash=?`, identity.Hash); err != nil {
					t.Fatal(err)
				}
			}
			original.request(http.MethodGet, "/api/admin/activities", nil, http.StatusUnauthorized)
			target := control.request(http.MethodPost, "/api/admin/activities", map[string]string{"name": "会话失效后的私有事件"}, http.StatusOK)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			for {
				_, raw, err := connection.Read(ctx)
				if err != nil {
					if websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
						t.Fatalf("失效连接应以1008关闭，实际: %v", err)
					}
					break
				}
				var event application.Event
				if err := json.Unmarshal(raw, &event); err != nil {
					t.Fatal(err)
				}
				// 握手就绪探针可能已有帧在网络缓冲中；失效后的新事件必须不可见。
				if event.ActivityID == target["id"].(string) {
					t.Fatal("失效管理员连接收到了新的私有管理事件")
				}
			}
		})
	}
}

// TestWebSocketPublicActivityVisibility 验证公开连接在活动隐藏后收到失效通知并关闭。
func TestWebSocketPublicActivityVisibility(t *testing.T) {
	_, base, _, control := newWSSecurityFixture(t)
	activity := control.request(http.MethodPost, "/api/admin/activities", map[string]string{"name": "公开连接可见性"}, http.StatusOK)
	id := activity["id"].(string)
	activity = control.request(http.MethodPatch, "/api/admin/activities/"+id, map[string]any{"status": "OPEN", "publicVisible": true, "expectedVersion": activity["stateVersion"]}, http.StatusOK)
	connection := dialSecurityWS(t, base, "", id)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	type readResult struct {
		raw []byte
		err error
	}
	results := make(chan readResult, 4)
	go func() {
		for {
			_, raw, err := connection.Read(ctx)
			select {
			case results <- readResult{raw, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	hide := func() {
		activity = control.request(http.MethodPatch, "/api/admin/activities/"+id, map[string]any{"publicVisible": false, "expectedVersion": activity["stateVersion"]}, http.StatusOK)
	}
	hide()
	control.request(http.MethodGet, "/api/activities/"+id, nil, http.StatusNotFound)
	sawHidden := false
	for {
		select {
		case result := <-results:
			if result.err != nil {
				if websocket.CloseStatus(result.err) != websocket.StatusPolicyViolation || !sawHidden {
					t.Fatalf("公开连接应先通知隐藏再以1008关闭: hidden=%v, %v", sawHidden, result.err)
				}
				return
			}
			var event application.Event
			if err := json.Unmarshal(result.raw, &event); err != nil {
				t.Fatal(err)
			}
			if event.Type != "activity:hidden" || event.ActivityID != id {
				t.Fatalf("隐藏后的公开连接收到其他事件: %+v", event)
			}
			sawHidden = true
		case <-ctx.Done():
			t.Fatal("隐藏活动未通过事件及时关闭公开连接")
		case <-time.After(5 * time.Millisecond):
			hide()
		}
	}
}
