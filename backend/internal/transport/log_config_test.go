package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"ai-gallery/backend/internal/application"
	"ai-gallery/backend/internal/logmonitor"
	"golang.org/x/crypto/bcrypt"
)

func TestAdminLogFileConfigPersistsAndRequiresCSRF(t *testing.T) {
	db := testDatabase(t)
	hash, _ := bcrypt.GenerateFromPassword([]byte("file-log-test-password"), bcrypt.MinCost)
	options := application.Options{MediaRoot: t.TempDir(), LogDirectory: filepath.Join(t.TempDir(), "logs"), MasterKey: make([]byte, 32), PasswordHash: hash, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))}
	app, err := application.New(db, options)
	if err != nil {
		t.Fatal(err)
	}
	token, session, err := app.Login(context.Background(), "file-log-test-password", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouter(db, slog.Default(), app)
	request := func(method, body, auth, csrf string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://salon.test/api/admin/logs/config", bytes.NewBufferString(body))
		req.Header.Set("Origin", "http://salon.test")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", csrf)
		if auth != "" {
			req.AddCookie(&http.Cookie{Name: "gallery_admin", Value: auth})
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		if response.Code != want || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("日志设置请求失败: %d %s", response.Code, response.Body.String())
		}
		return response
	}
	decode := func(response *httptest.ResponseRecorder) logmonitor.FileConfig {
		t.Helper()
		var state logmonitor.FileConfig
		if err := json.Unmarshal(response.Body.Bytes(), &state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	request("GET", "", "", "", 401)
	request("PUT", `{"fileEnabled":true}`, token, "", 403)
	for _, body := range []string{`{}`, `{"fileEnabled":null}`, `{"fileEnabled":"yes"}`, `{"fileEnabled":true,"path":"/tmp"}`} {
		request("PUT", body, token, session.CSRF, 422)
	}
	initial := decode(request("GET", "", token, "", 200))
	if initial.FileEnabled || initial.FileWriting || initial.MaxFiles != 5 || initial.MaxFileSizeMB != 20 {
		t.Fatalf("日志默认设置错误: %+v", initial)
	}
	enabled := decode(request("PUT", `{"fileEnabled":true}`, token, session.CSRF, 200))
	if !enabled.FileEnabled || !enabled.FileWriting || enabled.FileError != "" {
		t.Fatalf("文件开关未生效: %+v", enabled)
	}
	app.Close()
	app, err = application.New(db, options)
	if err != nil || !app.LogConfig().FileEnabled || !app.LogConfig().FileWriting {
		t.Fatal("重启丢失文件开关", err)
	}
	t.Cleanup(app.Close)
	router = NewRouter(db, slog.Default(), app)
	app.Logger().Info("任务开始处理", "jobId", "job_saved")
	path := filepath.Join(options.LogDirectory, "service-1.log")
	before, err := os.ReadFile(path)
	if err != nil || len(before) == 0 {
		t.Fatal("未创建日志文件", err)
	}
	disabled := decode(request("PUT", `{"fileEnabled":false}`, token, session.CSRF, 200))
	app.Logger().Info("任务开始处理", "jobId", "job_after_disabled")
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) || disabled.FileEnabled || disabled.FileWriting {
		t.Fatal("禁用未保留历史或仍然写盘", err, disabled)
	}
}
