package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ai-gallery/backend/internal/application"
	"ai-gallery/backend/internal/domestic"
	"ai-gallery/backend/internal/media"
	"golang.org/x/crypto/bcrypt"
)

func TestRemoteMediaHTTPPrivacyPosterAndStreamedPool(t *testing.T) {
	ctx := context.Background()
	db := testDatabase(t)
	var app *application.App
	var withdrawDuringSign atomic.Bool
	var posterCreated atomic.Bool
	var uploads atomic.Int32
	var artID string
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/content") {
			raw, err := io.ReadAll(r.Body)
			if err != nil || string(raw) != "streamed-image" {
				t.Error("上传未按原始流传输")
			}
			uploads.Add(1)
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/internal/v1/assets/"), "/content")
			objects := []domestic.Object{}
			for _, variant := range []string{"original", "display", "thumbnail"} {
				objects = append(objects, domestic.Object{Variant: variant, Key: "pool/" + id + "/" + variant + ".png", SHA256: strings.Repeat("a", 64), Bytes: 14, MIME: "image/png", Width: 64, Height: 64})
			}
			json.NewEncoder(w).Encode(domestic.Asset{ID: id, Kind: "POOL", Manifest: domestic.Manifest{Bucket: "private", Region: "ap-shanghai", Objects: objects}, CreatedAt: time.Now()})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/links") {
			if withdrawDuringSign.Swap(false) {
				art, err := app.Artwork(ctx, artID, true)
				if err != nil {
					t.Error(err)
				}
				if _, err = app.ManageArtwork(ctx, artID, "withdraw", "检查撤展竞态", "", art.StateVersion, "admin"); err != nil {
					t.Error(err)
				}
			}
			json.NewEncoder(w).Encode(domestic.Link{URL: "https://private.example/art.png?signature=short-lived", ExpiresAt: time.Now().Add(5 * time.Minute)})
			return
		}
		if strings.HasPrefix(r.URL.Path, "/internal/v1/posters/") {
			if r.Method == "PUT" {
				posterCreated.Store(true)
			}
			if !posterCreated.Load() {
				w.WriteHeader(404)
				json.NewEncoder(w).Encode(map[string]string{"code": "NOT_FOUND"})
				return
			}
			json.NewEncoder(w).Encode(domestic.Poster{Status: "READY"})
			return
		}
		w.WriteHeader(404)
		json.NewEncoder(w).Encode(map[string]string{"code": "NOT_FOUND"})
	}))
	defer node.Close()
	client, err := domestic.New(node.URL, "node-test-token-at-least-24-chars")
	if err != nil {
		t.Fatal(err)
	}
	hash, _ := bcrypt.GenerateFromPassword([]byte("remote-http-test-password"), bcrypt.MinCost)
	root := t.TempDir() + "/uncreated-media"
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	app, err = application.New(db, application.Options{Node: client, MediaRoot: root, MasterKey: make([]byte, 32), PasswordHash: hash, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	name := "远程画廊"
	activity, err := app.SaveActivity(ctx, "", application.ActivityInput{Name: &name}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	status, visible := "OPEN", true
	activity, err = app.SaveActivity(ctx, activity.ID, application.ActivityInput{Status: &status, PublicVisible: &visible, ExpectedVersion: activity.StateVersion}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	qrURL := "https://existing-cdn.example/qr.png"
	activity, err = app.SaveActivity(ctx, activity.ID, application.ActivityInput{QRURL: &qrURL, ExpectedVersion: activity.StateVersion}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	styleName, template := "水彩", "水彩{{prompt}}"
	style, err := app.SaveStyle(ctx, "", application.StyleInput{ActivityID: activity.ID, Name: &styleName, PromptTemplate: &template}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	ownerToken, owner, err := app.Session(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	adminToken, admin, err := app.Login(ctx, "remote-http-test-password", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	jobID, err := app.Submit(ctx, owner, "remote-http", application.GenerationInput{ActivityID: activity.ID, StyleID: style.ID, Nickname: "小林", Prompt: "秋日校园"})
	if err != nil {
		t.Fatal(err)
	}
	artID = "remote-artwork"
	asset := media.Asset{ID: "remote-asset", RemoteID: "remote-asset", OriginalPath: "remote/original.png", DisplayPath: "remote/display.png", ThumbnailPath: "remote/thumbnail.png", SHA256: strings.Repeat("a", 64), Width: 64, Height: 64, MIME: "image/png", CreatedAt: time.Now()}
	rawAsset, _ := json.Marshal(asset)
	_, err = db.Exec(`INSERT INTO artworks(id,job_id,activity_id,title,nickname,prompt,status,source,asset_json,published_at,created_at,updated_at)VALUES(?,?,?,'秋日','小林','秋日校园','APPROVED','AI',?,?,?,?)`, artID, jobID, activity.ID, string(rawAsset), time.Now().Format(time.RFC3339Nano), time.Now().Format(time.RFC3339Nano), time.Now().Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouter(db, logger, app)
	request := func(method, path, body, cookieName, cookie, csrf string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://salon.test"+path, strings.NewReader(body))
		if method == "POST" {
			req.Header.Set("Origin", "http://salon.test")
			req.Header.Set("Content-Type", "application/json")
		}
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: cookieName, Value: cookie})
		}
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("%s %s: %d %s", method, path, res.Code, res.Body.String())
		}
		return res
	}
	imagePath := "/api/artworks/" + artID + "/image"
	qrResponse := request("GET", "/api/activities/"+activity.ID+"/qr", "", "", "", "", 302)
	if qrResponse.Header().Get("Location") != qrURL {
		t.Fatal("CDN二维码没有直接跳转至既有地址")
	}
	res := request("GET", imagePath, "", "", "", "", 302)
	if !strings.HasPrefix(res.Header().Get("Location"), "https://private.example/") || res.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("公开媒体没有返回受控短链接跳转")
	}
	request("GET", "/api/artworks/"+artID+"/links", "", "", "", "", 200)
	request("GET", "/api/artworks/"+artID+"/poster", "", "", "", "", 200)
	request("POST", "/api/artworks/"+artID+"/poster", "{}", "", "", "", 401)
	request("POST", "/api/artworks/"+artID+"/poster", "{}", "gallery_session", ownerToken, "", 403)
	res = request("POST", "/api/artworks/"+artID+"/poster", "{}", "gallery_session", ownerToken, owner.CSRF, 200)
	if !strings.Contains(res.Body.String(), `"status":"READY"`) {
		t.Fatal("国内海报未返回直链")
	}
	var upload bytes.Buffer
	multipartBody := multipart.NewWriter(&upload)
	part, _ := multipartBody.CreateFormFile("image", "upload.png")
	part.Write([]byte("streamed-image"))
	multipartBody.WriteField("checked", "true")
	multipartBody.WriteField("reason", "活动素材预先检查通过")
	multipartBody.Close()
	req := httptest.NewRequest("POST", "http://salon.test/api/admin/pool", &upload)
	req.Header.Set("Origin", "http://salon.test")
	req.Header.Set("Content-Type", multipartBody.FormDataContentType())
	req.Header.Set("X-CSRF-Token", admin.CSRF)
	req.AddCookie(&http.Cookie{Name: "gallery_admin", Value: adminToken})
	res = httptest.NewRecorder()
	router.ServeHTTP(res, req)
	if res.Code != 200 || !strings.Contains(res.Body.String(), `"mediaMode":"remote"`) || uploads.Load() != 1 {
		t.Fatalf("流式图库上传失败: %d %s", res.Code, res.Body.String())
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("主节点保存了上传图片: %v", err)
	}
	withdrawDuringSign.Store(true)
	res = request("GET", imagePath, "", "", "", "", 404)
	if res.Header().Get("Location") != "" {
		t.Fatal("撤展竞态后仍交付了对象地址")
	}
	request("GET", "/api/artworks/"+artID+"/links", "", "", "", "", 404)
	request("GET", "/api/artworks/"+artID+"/poster", "", "", "", "", 404)
	request("GET", "/api/admin/artworks/"+artID+"/image", "", "gallery_admin", adminToken, "", 302)
}
