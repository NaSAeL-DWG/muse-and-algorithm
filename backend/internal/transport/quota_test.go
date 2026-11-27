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

func TestActivityQuotaAdminSecurityAndPublicSubmissionNotice(t *testing.T) {
	ctx := context.Background()
	db := testDatabase(t)
	hash, _ := bcrypt.GenerateFromPassword([]byte("quota-admin-password"), bcrypt.MinCost)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	app, err := application.New(db, application.Options{MediaRoot: t.TempDir(), MasterKey: make([]byte, 32), PasswordHash: hash, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	adminToken, admin, _ := app.Login(ctx, "quota-admin-password", "quota-test")
	participantToken, participant, _ := app.Session(ctx, "")
	name := "配额活动"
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
	view, _ := app.ConfigView(ctx, "GENERATION")
	fields, _ := json.Marshal(map[string]any{"expectedVersion": view["active"].(map[string]any)["configVersion"], "source": "AI", "baseUrl": "https://provider.example/v1", "model": "image-model", "apiKey": "quota-api-test-key"})
	var config map[string]json.RawMessage
	_ = json.Unmarshal(fields, &config)
	draft, err := app.SaveConfig(ctx, "GENERATION", config, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.ActivateConfig(ctx, "GENERATION", draft, view["active"].(map[string]any)["configVersion"].(int64), "admin"); err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	router := NewRouter(db, logger, app)
	request := func(method, path string, body any, origin, csrf, cookieName, token string, want int) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(method, "http://salon.test"+path, bytes.NewReader(raw))
		req.Header.Set("Origin", origin)
		req.Header.Set("X-CSRF-Token", csrf)
		req.Header.Set("Idempotency-Key", "quota-idempotency")
		if token != "" {
			req.AddCookie(&http.Cookie{Name: cookieName, Value: token})
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		if response.Code != want {
			t.Fatalf("%s %s: status=%d body=%s", method, path, response.Code, response.Body.String())
		}
		if response.Header().Get("Cache-Control") != "no-store" {
			t.Error("配额响应缺少禁止缓存策略")
		}
		var result map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	path := "/api/admin/activities/" + activity.ID + "/quota"
	request("GET", path, nil, "", "", "", "", 401)
	request("GET", path, nil, "", "", "gallery_admin", participantToken, 401)
	quota := request("GET", path, nil, "", "", "gallery_admin", adminToken, 200)
	if quota["remaining"] != float64(0) || quota["apiImageQuota"] != float64(0) || quota["notice"] != application.QuotaExhaustedNotice {
		t.Fatal("管理配额读取不完整")
	}
	reset := map[string]any{"expectedVersion": quota["quotaVersion"]}
	request("POST", path+"/reset", reset, "http://salon.test", "", "gallery_admin", adminToken, 403)
	request("POST", path+"/reset", reset, "https://external.invalid", admin.CSRF, "gallery_admin", adminToken, 403)
	request("POST", path+"/reset", reset, "http://salon.test", admin.CSRF, "gallery_admin", adminToken, 200)
	request("POST", path+"/reset", reset, "http://salon.test", admin.CSRF, "gallery_admin", adminToken, 409)
	input := map[string]any{"activityId": activity.ID, "styleId": style.ID, "nickname": "同学", "prompt": "校园树影"}
	first := request("POST", "/api/generations", input, "http://salon.test", participant.CSRF, "gallery_session", participantToken, 202)
	second := request("POST", "/api/generations", input, "http://salon.test", participant.CSRF, "gallery_session", participantToken, 202)
	if first["jobId"] != second["jobId"] || first["quotaFallback"] != "EXHAUSTED" || first["notice"] != application.QuotaExhaustedNotice || second["notice"] != first["notice"] {
		t.Fatal("提交与幂等重投未保留配额回退提示")
	}
	job := request("GET", "/api/generations/"+first["jobId"].(string), nil, "", "", "gallery_session", participantToken, 200)
	public := request("GET", "/api/activities/current", nil, "", "", "", "", 200)
	for _, value := range []map[string]any{first, second, job, public} {
		raw, _ := json.Marshal(value)
		for _, field := range []string{"apiImageQuota", "remaining", "reserved", "available", "quotaVersion"} {
			if strings.Contains(string(raw), `"`+field+`"`) {
				t.Errorf("公开响应泄露配额字段%s", field)
			}
		}
	}
}
