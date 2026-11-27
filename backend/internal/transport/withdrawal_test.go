package transport

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ai-gallery/backend/internal/application"
	"ai-gallery/backend/internal/media"
	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
)

func TestWithdrawalReasonHTTPAuthorizationAndMediaPrivacy(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	db := testDatabase(t)
	hash, err := bcrypt.GenerateFromPassword([]byte("withdrawal-test-password"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	app, err := application.New(db, application.Options{MediaRoot: t.TempDir(), MasterKey: make([]byte, 32), PasswordHash: hash, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	name := "校园画廊"
	activity, err := app.SaveActivity(ctx, "", application.ActivityInput{Name: &name}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	status, visible := "OPEN", true
	activity, err = app.SaveActivity(ctx, activity.ID, application.ActivityInput{Status: &status, PublicVisible: &visible, ExpectedVersion: activity.StateVersion}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	styleName, template := "水彩", "水彩：{{prompt}}"
	style, err := app.SaveStyle(ctx, "", application.StyleInput{ActivityID: activity.ID, Name: &styleName, PromptTemplate: &template}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	var picture bytes.Buffer
	if err := png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 32, 32))); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Media.RegisterPool(ctx, picture.Bytes(), media.PoolReview{Allowed: true, CheckedBy: "admin", Method: "TESTED", PolicyVersion: "salon-v1", Reason: "固定安全素材", CheckedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Emergency(ctx, true, "admin"); err != nil {
		t.Fatal(err)
	}
	ownerToken, owner, err := app.Session(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	otherToken, _, err := app.Session(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	adminToken, _, err := app.Login(ctx, "withdrawal-test-password", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	id, err := app.Submit(ctx, owner, "withdrawal-http", application.GenerationInput{ActivityID: activity.ID, StyleID: style.ID, Nickname: "小林", Prompt: "秋日校园"})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	var job application.Job
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		job, err = app.Job(ctx, id, owner.Hash, false)
		if err != nil {
			t.Fatal(err)
		}
		if job.Artwork != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if job.Artwork == nil {
		t.Fatalf("作品未完成自动发布: %+v", job)
	}
	reason := "作品包含需要撤下的推广信息"
	art, err := app.ManageArtwork(ctx, job.Artwork.ID, "withdraw", reason, "", job.Artwork.StateVersion, "admin")
	if err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	router := NewRouter(db, logger, app)
	ownerCookie := &http.Cookie{Name: "gallery_session", Value: ownerToken}
	otherCookie := &http.Cookie{Name: "gallery_session", Value: otherToken}
	adminCookie := &http.Cookie{Name: "gallery_admin", Value: adminToken}
	request := func(path string, cookie *http.Cookie, expectedStatus int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "http://salon.test"+path, nil)
		if cookie != nil {
			req.AddCookie(cookie)
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		if response.Code != expectedStatus {
			t.Fatalf("GET %s: %d %s", path, response.Code, response.Body.String())
		}
		return response
	}
	for _, path := range []string{"/api/generations", "/api/generations/" + id} {
		response := request(path, ownerCookie, http.StatusOK)
		if !strings.Contains(response.Body.String(), `"withdrawalReason":"`+reason+`"`) || strings.Contains(response.Body.String(), `"artwork":`) {
			t.Fatalf("作者创作记录缺少原因或暴露私有作品: %s", response.Body.String())
		}
		if response.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("作者撤展说明应使用私有响应缓存策略")
		}
		request(path, nil, http.StatusUnauthorized)
		adminResponse := request(strings.Replace(path, "/api/", "/api/admin/", 1), adminCookie, http.StatusOK)
		if !strings.Contains(adminResponse.Body.String(), reason) {
			t.Fatal("授权管理员未获得撤展说明")
		}
	}
	request("/api/generations/"+id, otherCookie, http.StatusNotFound)
	if response := request("/api/generations", otherCookie, http.StatusOK); strings.Contains(response.Body.String(), reason) {
		t.Fatal("其他会话获得了作者的撤展说明")
	}
	for _, cookie := range []*http.Cookie{nil, ownerCookie, otherCookie} {
		for _, suffix := range []string{"", "/image", "/image?variant=thumbnail"} {
			request("/api/artworks/"+art.ID+suffix, cookie, http.StatusNotFound)
		}
	}
	request("/api/admin/artworks/"+art.ID+"/image", ownerCookie, http.StatusUnauthorized)
	preview := request("/api/admin/artworks/"+art.ID+"/image", adminCookie, http.StatusOK)
	if preview.Header().Get("Cache-Control") != "no-store" || !strings.HasPrefix(preview.Header().Get("Content-Type"), "image/") {
		t.Fatal("管理员私有预览响应错误")
	}
}
