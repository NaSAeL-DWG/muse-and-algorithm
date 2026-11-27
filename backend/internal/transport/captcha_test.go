package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"ai-gallery/backend/internal/application"
	"ai-gallery/backend/internal/captcha"
	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
)

type captchaHTTPTransport func(*http.Request) (*http.Response, error)

func (f captchaHTTPTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func transportCaptcha(transport captchaHTTPTransport) *captcha.Service {
	return captcha.New(captcha.Config{Enabled: true, AppID: "1000000000", AppSecretKey: "test-app-secret", SecretID: "test-cloud-id", SecretKey: "test-cloud-secret"}, transport)
}

type captchaFixture struct {
	app     *application.App
	router  *gin.Engine
	token   string
	session application.Session
	input   map[string]any
	logs    *bytes.Buffer
}

func captchaHTTPFixture(t *testing.T, service *captcha.Service) captchaFixture {
	t.Helper()
	ctx := context.Background()
	db := testDatabase(t)
	hash, _ := bcrypt.GenerateFromPassword([]byte("captcha-test-password"), bcrypt.MinCost)
	logs := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(logs, nil))
	app, err := application.New(db, application.Options{MediaRoot: t.TempDir(), MasterKey: make([]byte, 32), PasswordHash: hash, Logger: logger, Captcha: service})
	if err != nil {
		t.Fatal(err)
	}
	token, session, err := app.Session(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	name := "验证码活动"
	activity, err := app.SaveActivity(ctx, "", application.ActivityInput{Name: &name, APIImageQuota: json.RawMessage(`0`)}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	status, visible := "OPEN", true
	activity, err = app.SaveActivity(ctx, activity.ID, application.ActivityInput{Status: &status, PublicVisible: &visible, ExpectedVersion: activity.StateVersion}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	template, styleName := "水彩{{prompt}}", "水彩"
	style, err := app.SaveStyle(ctx, "", application.StyleInput{ActivityID: activity.ID, Name: &styleName, PromptTemplate: &template}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	// 使用耗尽配额覆盖验证码保护下的原有图库受理提示。
	view, err := app.ConfigView(ctx, "GENERATION")
	if err != nil {
		t.Fatal(err)
	}
	version := view["active"].(map[string]any)["configVersion"].(int64)
	raw, _ := json.Marshal(map[string]any{"expectedVersion": version, "source": "AI", "baseUrl": "https://provider.example/v1", "model": "test-image", "apiKey": "test-api-key"})
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	draft, err := app.SaveConfig(ctx, "GENERATION", fields, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.ActivateConfig(ctx, "GENERATION", draft, version, "admin"); err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	return captchaFixture{app: app, router: NewRouter(db, logger, app), token: token, session: session, input: map[string]any{"activityId": activity.ID, "styleId": style.ID, "nickname": "同学", "prompt": "校园树影"}, logs: logs}
}

func (f captchaFixture) submit(t *testing.T, key string, input map[string]any, remote, forwarded string) *httptest.ResponseRecorder {
	t.Helper()
	raw, _ := json.Marshal(input)
	request := httptest.NewRequest("POST", "http://salon.test/api/generations", bytes.NewReader(raw))
	request.RemoteAddr = remote
	request.Header.Set("Origin", "http://salon.test")
	request.Header.Set("X-CSRF-Token", f.session.CSRF)
	request.Header.Set("Idempotency-Key", key)
	request.Header.Set("X-Forwarded-For", forwarded)
	request.AddCookie(&http.Cookie{Name: "gallery_session", Value: f.token})
	response := httptest.NewRecorder()
	f.router.ServeHTTP(response, request)
	return response
}

func TestCaptchaHTTPBoundaryIdempotencyAndQuotaNotice(t *testing.T) {
	t.Setenv("GALLERY_TRUSTED_PROXIES", "")
	var calls atomic.Int32
	f := captchaHTTPFixture(t, transportCaptcha(func(request *http.Request) (*http.Response, error) {
		calls.Add(1)
		var body struct{ Ticket string }
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			return nil, err
		}
		if body.Ticket == "network-secret-ticket" {
			return nil, errors.New("private-upstream-message")
		}
		code := "15"
		if body.Ticket == "valid-secret-ticket" {
			code = "1"
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"Response":{"CaptchaCode":` + code + `,"EvilLevel":0}}`))}, nil
	}))
	tests := []struct {
		key, ticket, code string
		status            int
	}{
		{"missing", "", "CAPTCHA_REQUIRED", 400},
		{"fallback", "trerror-secret-ticket", "CAPTCHA_INVALID", 403},
		{"invalid", "forged-secret-ticket", "CAPTCHA_INVALID", 403},
		{"network", "network-secret-ticket", "CAPTCHA_UNAVAILABLE", 503},
	}
	for _, test := range tests {
		if test.ticket != "" {
			f.input["captcha"] = map[string]string{"ticket": test.ticket, "randstr": "secret-rand"}
		}
		response := f.submit(t, test.key, f.input, "198.51.100.9:4321", "203.0.113.8")
		if response.Code != test.status || !strings.Contains(response.Body.String(), `"code":"`+test.code+`"`) {
			t.Fatalf("%s: %d %s", test.key, response.Code, response.Body.String())
		}
	}
	f.input["captcha"] = map[string]string{"ticket": "valid-secret-ticket", "randstr": "secret-rand"}
	first := f.submit(t, "accepted", f.input, "198.51.100.9:4321", "203.0.113.8")
	delete(f.input, "captcha")
	second := f.submit(t, "accepted", f.input, "198.51.100.9:4321", "203.0.113.8")
	if first.Code != 202 || second.Code != 202 || first.Body.String() != second.Body.String() || !strings.Contains(first.Body.String(), `"quotaFallback":"EXHAUSTED"`) || !strings.Contains(first.Body.String(), application.QuotaExhaustedNotice) {
		t.Fatalf("幂等与配额回退受影响: %d %s / %d %s", first.Code, first.Body.String(), second.Code, second.Body.String())
	}
	f.input["prompt"] = "新的提示词"
	conflict := f.submit(t, "accepted", f.input, "198.51.100.9:4321", "203.0.113.8")
	if conflict.Code != 409 || calls.Load() != 3 {
		t.Fatalf("业务冲突或重复验证错误: status=%d calls=%d", conflict.Code, calls.Load())
	}
	for _, secret := range []string{"secret-ticket", "secret-rand", "test-app-secret", "test-cloud-secret", "private-upstream-message"} {
		if strings.Contains(f.logs.String(), secret) || strings.Contains(first.Body.String(), secret) {
			t.Fatal("验证码请求或供应商错误泄漏到响应及日志")
		}
	}
	page, err := f.app.Logs("", 200)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range page.Items {
		if entry.Message == "人机验证服务异常" && entry.Level == "ERROR" && entry.Attributes["errorCode"] == "UPSTREAM_ERROR" {
			found = true
		}
	}
	if !found {
		t.Fatal("后台实时日志缺少安全的验证码调用诊断")
	}
}

func TestCaptchaPublicProjectionAndAdministratorStatus(t *testing.T) {
	f := captchaHTTPFixture(t, captcha.New(captcha.Config{Enabled: true, AppID: "1000000000", AppSecretKey: "test-app-secret"}))
	request := httptest.NewRequest("GET", "http://salon.test/api/captcha/config", nil)
	response := httptest.NewRecorder()
	f.router.ServeHTTP(response, request)
	if response.Code != 200 || response.Body.String() != `{"enabled":true,"provider":"TENCENT","configVersion":0,"appId":"1000000000"}` || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("公开验证码配置: %d %s", response.Code, response.Body.String())
	}
	response = f.submit(t, "configuration", f.input, "198.51.100.9:4321", "")
	if response.Code != 503 || !strings.Contains(response.Body.String(), "CAPTCHA_UNAVAILABLE") {
		t.Fatal("缺失 CAM 凭据时失去服务端保护")
	}
	request = httptest.NewRequest("GET", "http://salon.test/api/admin/captcha", nil)
	response = httptest.NewRecorder()
	f.router.ServeHTTP(response, request)
	if response.Code != 401 {
		t.Fatal("管理员诊断允许匿名访问")
	}
	adminToken, _, err := f.app.Login(context.Background(), "captcha-test-password", "captcha-admin")
	if err != nil {
		t.Fatal(err)
	}
	request = httptest.NewRequest("GET", "http://salon.test/api/admin/captcha", nil)
	request.AddCookie(&http.Cookie{Name: "gallery_admin", Value: adminToken})
	response = httptest.NewRecorder()
	f.router.ServeHTTP(response, request)
	if response.Code != 200 || response.Body.String() != `{"enabled":true,"provider":"TENCENT","configVersion":0,"configured":false,"code":"CONFIGURATION_MISSING"}` {
		t.Fatalf("管理员诊断字段: %d %s", response.Code, response.Body.String())
	}
}

func TestCaptchaUsesOnlyExplicitlyTrustedProxyUserIP(t *testing.T) {
	tests := []struct{ name, proxies, remote, forwarded, want string }{
		{"direct", "", "198.51.100.9:4321", "203.0.113.8", "198.51.100.9"},
		{"trusted", "192.0.2.0/24", "192.0.2.10:4321", "203.0.113.8", "203.0.113.8"},
		{"untrusted", "192.0.2.0/24", "198.51.100.9:4321", "203.0.113.8", "198.51.100.9"},
		{"ipv6", "", "[2001:db8::9]:4321", "203.0.113.8", "2001:db8::9"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("GALLERY_TRUSTED_PROXIES", test.proxies)
			seen := ""
			f := captchaHTTPFixture(t, transportCaptcha(func(request *http.Request) (*http.Response, error) {
				var body struct {
					UserIP string `json:"UserIp"`
				}
				if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
					return nil, err
				}
				seen = body.UserIP
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"Response":{"CaptchaCode":1,"EvilLevel":0}}`))}, nil
			}))
			f.input["captcha"] = map[string]string{"ticket": "valid-ticket", "randstr": "random"}
			response := f.submit(t, "ip", f.input, test.remote, test.forwarded)
			if response.Code != 202 || seen != test.want {
				t.Fatalf("用户IP: status=%d seen=%s want=%s", response.Code, seen, test.want)
			}
		})
	}
}

func TestTrustedProxyConfigurationRejectsInvalidAndUniversalRanges(t *testing.T) {
	for _, value := range []string{"*", "0.0.0.0/0", "::/0", "192.0.2.1,", "invalid"} {
		t.Setenv("GALLERY_TRUSTED_PROXIES", value)
		if _, err := TrustedProxiesFromEnv(); err == nil {
			t.Fatalf("无效代理配置被接受: %s", value)
		}
	}
}
