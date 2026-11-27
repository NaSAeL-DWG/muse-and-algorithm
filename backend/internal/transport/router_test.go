package transport

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"ai-gallery/backend/internal/store"
	"ai-gallery/backend/migrations"
	"github.com/gin-gonic/gin"
	"github.com/pressly/goose/v3"
)

func testDatabase(t *testing.T) *sql.DB {
	t.Helper()
	ctx := context.Background()
	// 带空格和中文的路径覆盖 Windows 活动部署目录的常见形式。
	path := filepath.Join(t.TempDir(), "沙龙 data.db")
	db, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("数据库应创建在指定路径: %v", err)
	}
	if err := store.CheckSchema(ctx, db); err == nil {
		t.Fatal("未迁移数据库应拒绝就绪")
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, migrations.Files)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatal(err)
	}
	results, err := provider.Up(ctx)
	if err != nil || len(results) != 0 {
		t.Fatalf("重复迁移应为空操作: %v, %v", results, err)
	}
	if err := store.CheckSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	return db
}

func insertActivity(t *testing.T, db *sql.DB, id, status string, visible int) {
	t.Helper()
	var endedAt *string
	if status == "ENDED" {
		value := "2026-10-18T09:00:00Z"
		endedAt = &value
	}
	_, err := db.Exec(`INSERT INTO activities (id, name, description, status, public_visible, created_at, ended_at) VALUES (?, ?, ?, ?, ?, ?, ?)`, id, "秋日沙龙", "校园与想象", status, visible, "2026-10-18T08:00:00Z", endedAt)
	if err != nil {
		t.Fatal(err)
	}
}

func TestPublicActivityVisibility(t *testing.T) {
	db := testDatabase(t)
	gin.SetMode(gin.TestMode)
	router := NewRouter(db, slog.New(slog.NewTextHandler(io.Discard, nil)))
	request := func(path string, expectedStatus int) *httptest.ResponseRecorder {
		t.Helper()
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != expectedStatus {
			t.Fatalf("%s: %d %s", path, response.Code, response.Body.String())
		}
		if response.Header().Get("X-Request-ID") == "" || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("缺少请求标识或缓存策略")
		}
		return response
	}
	request("/api/activities/current", 404)
	insertActivity(t, db, "9007199254740993", "OPEN", 1)
	insertActivity(t, db, "history", "ENDED", 1)
	insertActivity(t, db, "private", "ENDED", 0)
	insertActivity(t, db, "draft", "DRAFT", 1)
	response := request("/api/activities/current", 200)
	var activity activityResponse
	if err := json.Unmarshal(response.Body.Bytes(), &activity); err != nil {
		t.Fatal(err)
	}
	if activity.ID != "9007199254740993" || activity.Status != "OPEN" || activity.EndedAt != nil {
		t.Fatalf("当前活动响应错误: %+v", activity)
	}
	request("/api/activities/9007199254740993", 200)
	response = request("/api/activities/history", 200)
	if err := json.Unmarshal(response.Body.Bytes(), &activity); err != nil {
		t.Fatal(err)
	}
	if activity.Status != "ENDED" || activity.EndedAt == nil {
		t.Fatalf("历史活动响应错误: %+v", activity)
	}
	for _, id := range []string{"private", "draft", "missing", "'OR'1'='1"} {
		response = request("/api/activities/"+id, 404)
		var body map[string]string
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body["code"] != "ACTIVITY_NOT_FOUND" || body["requestId"] != response.Header().Get("X-Request-ID") {
			t.Fatalf("错误响应不一致: %v", body)
		}
	}
	if _, err := db.Exec(`UPDATE activities SET public_visible = 0 WHERE id = '9007199254740993'`); err != nil {
		t.Fatal(err)
	}
	request("/api/activities/current", 404)
	request("/api/activities/9007199254740993", 404)
}

func TestDatabaseConstraintsAndConnectionSettings(t *testing.T) {
	db := testDatabase(t)
	for _, pragma := range []struct {
		query string
		want  string
	}{
		{"PRAGMA foreign_keys", "1"}, {"PRAGMA journal_mode", "wal"}, {"PRAGMA busy_timeout", "5000"},
	} {
		var actual string
		if err := db.QueryRow(pragma.query).Scan(&actual); err != nil || actual != pragma.want {
			t.Fatalf("%s: %s, %v", pragma.query, actual, err)
		}
	}
	_, err := db.Exec(`INSERT INTO activities (id, name, status, created_at) VALUES (NULL, '未编号活动', 'DRAFT', '2026-10-18T08:00:00Z')`)
	if err == nil {
		t.Fatal("活动必须具有非空编号")
	}
	insertActivity(t, db, "first", "OPEN", 1)
	_, err = db.Exec(`INSERT INTO activities (id, name, status, created_at) VALUES ('second', '第二场', 'OPEN', '2026-10-18T08:00:00Z')`)
	if err == nil {
		t.Fatal("数据库必须阻止同时开放第二场活动")
	}
	_, err = db.Exec(`UPDATE activities SET status = 'ENDED' WHERE id = 'first'`)
	if err == nil {
		t.Fatal("结束活动必须保存结束时间")
	}
	_, err = db.Exec(`UPDATE activities SET status = 'ENDED', ended_at = '2026-10-18T09:00:00Z' WHERE id = 'first'`)
	if err != nil {
		t.Fatal(err)
	}
	insertActivity(t, db, "second", "OPEN", 1)
}

func TestHealthAndRoutingErrors(t *testing.T) {
	db := testDatabase(t)
	gin.SetMode(gin.TestMode)
	router := NewRouter(db, slog.New(slog.NewTextHandler(io.Discard, nil)))
	for _, test := range []struct {
		method, path string
		status       int
		code         string
	}{
		{"GET", "/api/health/live", 200, ""}, {"GET", "/api/health/ready", 200, ""},
		{"GET", "/api/health/live/", 404, "NOT_FOUND"},
		{"GET", "/api/missing", 404, "NOT_FOUND"}, {"POST", "/api/activities/current", 405, "METHOD_NOT_ALLOWED"},
	} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(test.method, test.path, nil))
		var body map[string]string
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if response.Code != test.status || body["code"] != test.code {
			t.Fatalf("%s: %d %v", test.path, response.Code, body)
		}
		if response.Header().Get("X-Request-ID") == "" || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: 缺少请求标识或缓存策略", test.path)
		}
		if test.code != "" && body["requestId"] != response.Header().Get("X-Request-ID") {
			t.Fatalf("%s: 错误响应与响应头请求标识不同", test.path)
		}
	}
	// 就绪探针拒绝不兼容结构，存活探针仍表达进程运行状态。
	if _, err := db.Exec(`UPDATE goose_db_version SET version_id = 999 WHERE version_id = ?`, migrations.Version); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest("GET", "/api/health/ready", nil))
	if response.Code != 503 {
		t.Fatal("不兼容数据库应返回 503")
	}
	db.Close()
	for _, test := range []struct {
		path   string
		status int
	}{{"/api/health/live", 200}, {"/api/health/ready", 503}, {"/api/activities/current", 500}} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest("GET", test.path, nil))
		if response.Code != test.status {
			t.Fatalf("%s: %d", test.path, response.Code)
		}
	}
}
