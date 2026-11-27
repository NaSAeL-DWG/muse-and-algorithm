package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ai-gallery/backend/internal/application"
)

func TestCaptchaManagementAuthenticationCSRFPaginationAndStatistics(t *testing.T) {
	f := captchaHTTPFixture(t, transportCaptcha(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: http.NoBody}, nil
	}))
	token, admin, err := f.app.Login(context.Background(), "captcha-test-password", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	request := func(method, path, body, auth, csrf string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://salon.test"+path, bytes.NewBufferString(body))
		req.RemoteAddr = "203.0.113.1:4000"
		req.Header.Set("Origin", "http://salon.test")
		req.Header.Set("X-CSRF-Token", csrf)
		if auth != "" {
			req.AddCookie(&http.Cookie{Name: "gallery_admin", Value: auth})
		}
		response := httptest.NewRecorder()
		f.router.ServeHTTP(response, req)
		if response.Code != want || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s: %d %s", method, path, response.Code, response.Body.String())
		}
		return response
	}
	for _, path := range []string{"/api/admin/captcha/config", "/api/admin/captcha/records", "/api/admin/captcha/stats"} {
		request("GET", path, "", "", "", 401)
	}
	for _, methodPath := range []struct{ method, path string }{{"PUT", "/api/admin/captcha/config"}, {"POST", "/api/admin/captcha/test"}, {"POST", "/api/admin/captcha/restore-env"}} {
		request(methodPath.method, methodPath.path, `{}`, token, "", 403)
	}
	request("PUT", "/api/admin/captcha/config", `{"configVersion":0,"provider":"TENCENT"}`, token, admin.CSRF, 422)
	request("PUT", "/api/admin/captcha/config", `{"configVersion":0,"provider":"TENCENT","enabled":null}`, token, admin.CSRF, 422)
	request("PUT", "/api/admin/captcha/config", `{"configVersion":0,"provider":"TENCENT","enabled":false,"unsupported":true}`, token, admin.CSRF, 422)
	request("POST", "/api/admin/captcha/restore-env", `{}`, token, admin.CSRF, 422)
	body := `{"configVersion":0,"enabled":false,"provider":"TENCENT","tencent":{"appId":"1000000000","appSecretKey":"saved-secret","secretId":"saved-id","secretKey":"saved-cloud-secret"},"aliyun":{"appId":""}}`
	response := request("PUT", "/api/admin/captcha/config", body, token, admin.CSRF, 200)
	for _, secret := range []string{"saved-secret", "saved-id", "saved-cloud-secret"} {
		if strings.Contains(response.Body.String(), secret) {
			t.Fatal("配置读取泄漏秘密")
		}
	}
	var settings application.CaptchaSettings
	if err := json.Unmarshal(response.Body.Bytes(), &settings); err != nil || settings.ConfigVersion != 1 || !settings.Configured {
		t.Fatalf("关闭配置完整性: %+v %v", settings, err)
	}
	request("PUT", "/api/admin/captcha/config", body, token, admin.CSRF, 409)
	body = strings.Replace(body, `"configVersion":0`, `"configVersion":1`, 1)
	// 挑战诊断即使总开关关闭也调用选定供应商，空上游响应形成安全ERROR记录。
	testBody := `{"config":` + body + `,"captcha":{"provider":"TENCENT","configVersion":1,"ticket":"private-admin-ticket","randstr":"private-rand"}}`
	response = request("POST", "/api/admin/captcha/test", testBody, token, admin.CSRF, 200)
	var record application.CaptchaRecord
	if err := json.Unmarshal(response.Body.Bytes(), &record); err != nil || record.Purpose != "ADMIN_TEST" || record.Result != "ERROR" || !record.UpstreamCalled {
		t.Fatalf("测试结果: %+v %v", record, err)
	}
	response = request("GET", "/api/admin/captcha/records?page=1&pageSize=1&purpose=ADMIN_TEST", "", token, "", 200)
	var page application.CaptchaRecordPage
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || page.Total != 1 || len(page.Items) != 1 {
		t.Fatalf("记录分页: %+v %v", page, err)
	}
	for _, query := range []string{"page=0", "pageSize=101", "provider=UNKNOWN", "result=BAD", "start=oops", "includeTests=maybe"} {
		request("GET", "/api/admin/captcha/records?"+query, "", token, "", 422)
	}
	for _, query := range []string{"", "?includeTests=true"} {
		response = request("GET", "/api/admin/captcha/stats"+query, "", token, "", 200)
		var stats application.CaptchaStatistics
		if err := json.Unmarshal(response.Body.Bytes(), &stats); err != nil {
			t.Fatal(err)
		}
		if query == "" && stats.Total != 0 || query != "" && stats.Total != 1 {
			t.Fatalf("管理员统计口径: %+v", stats)
		}
	}
	var jobs, reservations int
	if err := f.app.DB.QueryRow(`SELECT count(*) FROM jobs`).Scan(&jobs); err != nil {
		t.Fatal(err)
	}
	if err := f.app.DB.QueryRow(`SELECT count(*) FROM generation_quota_jobs`).Scan(&reservations); err != nil || jobs != 0 || reservations != 0 {
		t.Fatalf("体验测试创建任务或预占: %d %d %v", jobs, reservations, err)
	}
	for range 9 {
		request("POST", "/api/admin/captcha/test", testBody, token, admin.CSRF, 200)
	}
	request("POST", "/api/admin/captcha/test", testBody, token, admin.CSRF, 429)
}
