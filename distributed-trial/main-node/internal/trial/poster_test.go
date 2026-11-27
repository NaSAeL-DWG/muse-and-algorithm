package trial

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func fixturePoster(id, status string) remotePoster {
	poster := remotePoster{JobID: id, Status: status}
	if status == "READY" {
		poster.Object = &Object{Variant: "poster", Key: "activities/trial/artworks/" + id + "/poster.png", SHA256: strings.Repeat("b", 64), Bytes: 1024, MIME: "image/png", Width: 1200, Height: 1600}
	}
	return poster
}

func fixturePosterLink() posterLink {
	return posterLink{URL: "http://objects.test/poster.png?sig=poster-ephemeral", ExpiresAt: time.Now().UTC().Add(5 * time.Minute).Format(time.RFC3339)}
}

func TestPosterHTTPUsesPublicPermissionAndMetadataOnly(t *testing.T) {
	var ready atomic.Bool
	var calls, linkCalls atomic.Int32
	worker := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer trial-node-abcdefghijklmnopqrstuvwxyz" || r.Header.Get("Accept") != "application/json" {
			t.Error("海报内部请求必须使用节点凭据和 JSON 响应")
		}
		if r.Method == http.MethodPost {
			var input map[string]any
			if r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&input) != nil || len(input) != 0 {
				t.Error("海报受理和签发只应传递空 JSON 元数据")
			}
		}
		if strings.HasSuffix(r.URL.Path, "/poster/links") {
			linkCalls.Add(1)
			writeJSON(w, http.StatusOK, fixturePosterLink())
			return
		}
		id := strings.Split(r.URL.Path, "/")[3]
		status := "QUEUED"
		if ready.Load() {
			status = "READY"
		}
		writeJSON(w, http.StatusAccepted, fixturePoster(id, status))
	})
	app := testApp(t, worker)
	setLimit(t, app, 1)
	job := createJob(t, app, "poster-public")
	path := "/api/artworks/" + job.ID + "/poster"
	handler := app.Handler()
	for _, method := range []string{http.MethodPost, http.MethodGet} {
		var body any
		if method == http.MethodPost {
			body = struct{}{}
		}
		if response := requestHTTP(handler, method, path, body, "", ""); response.Code != http.StatusNotFound {
			t.Fatalf("尚未发布的任务不可制作和查询海报：%s", response.Body.String())
		}
	}
	if calls.Load() != 0 {
		t.Fatal("私有作品应在国内请求前拒绝")
	}
	publish(t, app, job)
	quotaBefore := encode(quotaState(t, app))
	for range 3 {
		response := requestHTTP(handler, http.MethodPost, path, struct{}{}, "", "")
		if response.Code != http.StatusAccepted || response.Body.String() != "{\"status\":\"QUEUED\"}\n" {
			t.Fatalf("公开海报受理应只返回规范状态：%s", response.Body.String())
		}
	}
	ready.Store(true)
	response := requestHTTP(handler, http.MethodGet, path, nil, "", "")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "poster-ephemeral") || strings.Contains(response.Body.String(), `"object"`) || strings.Contains(response.Body.String(), `"sha256"`) || strings.Contains(response.Body.String(), `"jobId"`) {
		t.Fatalf("READY 应仅交付状态和短期链接：%s", response.Body.String())
	}
	if linkCalls.Load() != 1 || quotaBefore != encode(quotaState(t, app)) {
		t.Fatal("海报操作只授权链接并保持配额")
	}
	var persisted string
	if err := app.store.db.QueryRow(`SELECT payload FROM jobs WHERE id=?`, job.ID).Scan(&persisted); err != nil || strings.Contains(persisted, "poster-ephemeral") {
		t.Fatal("海报短期链接保持请求内存状态")
	}
	withdrawPath := "/api/admin/jobs/" + job.ID + "/withdraw"
	if response := requestHTTP(handler, http.MethodPost, withdrawPath, map[string]string{"reason": "巡视撤展"}, "", ""); response.Code != http.StatusUnauthorized {
		t.Fatal("公开海报权限不能用于管理撤展")
	}
	if _, err := app.store.moderatePublication(context.Background(), job.ID, "巡视撤展", false); err != nil {
		t.Fatal(err)
	}
	beforeWithdrawalCalls := calls.Load()
	for _, method := range []string{http.MethodPost, http.MethodGet} {
		var body any
		if method == http.MethodPost {
			body = struct{}{}
		}
		if response := requestHTTP(handler, method, path, body, "", ""); response.Code != http.StatusNotFound {
			t.Fatal("撤展后应拒绝新海报和新授权")
		}
	}
	if calls.Load() != beforeWithdrawalCalls {
		t.Fatal("撤展后不应调用国内海报接口")
	}
	if _, err := app.store.moderatePublication(context.Background(), job.ID, "", true); err != nil {
		t.Fatal(err)
	}
	_ = app.store.setVisibility(context.Background(), false)
	if response := requestHTTP(handler, http.MethodGet, path, nil, "", ""); response.Code != http.StatusNotFound || calls.Load() != beforeWithdrawalCalls {
		t.Fatal("活动隐藏后应在国内授权前拒绝海报")
	}
}

func TestPosterVisibilityCheckedAfterProcessingAndSigning(t *testing.T) {
	cases := []struct {
		name   string
		method string
		sign   bool
		hide   bool
	}{
		{name: "submit-withdrawal", method: http.MethodPost},
		{name: "query-hidden", method: http.MethodGet, hide: true},
		{name: "sign-withdrawal", method: http.MethodGet, sign: true},
		{name: "sign-hidden", method: http.MethodPost, sign: true, hide: true},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			started, resume := make(chan struct{}, 1), make(chan struct{})
			var linkCalls atomic.Int32
			worker := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				isLink := strings.HasSuffix(r.URL.Path, "/links")
				if isLink {
					linkCalls.Add(1)
				}
				if isLink == item.sign {
					started <- struct{}{}
					<-resume
				}
				if isLink {
					writeJSON(w, http.StatusOK, fixturePosterLink())
					return
				}
				writeJSON(w, http.StatusOK, fixturePoster(strings.Split(r.URL.Path, "/")[3], "READY"))
			})
			app := testApp(t, worker)
			job := createJob(t, app, "poster-race")
			publish(t, app, job)
			finished := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				var body any
				if item.method == http.MethodPost {
					body = struct{}{}
				}
				finished <- requestHTTP(app.Handler(), item.method, "/api/artworks/"+job.ID+"/poster", body, "", "")
			}()
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("等待国内海报请求超时")
			}
			if item.hide {
				_ = app.store.setVisibility(context.Background(), false)
			} else if _, err := app.store.moderatePublication(context.Background(), job.ID, "巡视撤展", false); err != nil {
				t.Fatal(err)
			}
			close(resume)
			response := <-finished
			if response.Code != http.StatusNotFound || strings.Contains(response.Body.String(), "ephemeral") {
				t.Fatalf("撤展或隐藏应覆盖迟到的海报结果：%s", response.Body.String())
			}
			if !item.sign && linkCalls.Load() != 0 {
				t.Fatal("处理返回前已经不可见时应跳过链接签发")
			}
		})
	}
}

func TestPosterRejectsBinaryAndInvalidUpstreamMetadata(t *testing.T) {
	for _, name := range []string{"image-body", "json-image-field", "wrong-job", "invalid-poster", "unsafe-link"} {
		t.Run(name, func(t *testing.T) {
			worker := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/links") {
					link := fixturePosterLink()
					link.URL = "data:image/png;base64,private"
					writeJSON(w, http.StatusOK, link)
					return
				}
				id := strings.Split(r.URL.Path, "/")[3]
				switch name {
				case "image-body":
					w.Header().Set("Content-Type", "image/png")
					_, _ = w.Write([]byte{0x89, 'P', 'N', 'G'})
				case "json-image-field":
					writeJSON(w, http.StatusOK, map[string]any{"jobId": id, "status": "READY", "bytes": "data:image/png;base64,private"})
				case "wrong-job":
					writeJSON(w, http.StatusOK, fixturePoster("another-job", "READY"))
				case "invalid-poster":
					poster := fixturePoster(id, "READY")
					poster.Object.Variant = "original"
					writeJSON(w, http.StatusOK, poster)
				default:
					writeJSON(w, http.StatusOK, fixturePoster(id, "READY"))
				}
			})
			app := testApp(t, worker)
			job := createJob(t, app, "poster-invalid")
			publish(t, app, job)
			path := "/api/artworks/" + job.ID + "/poster"
			response := requestHTTP(app.Handler(), http.MethodGet, path, nil, "", "")
			if response.Code != http.StatusServiceUnavailable || strings.Contains(response.Body.String(), "base64") || strings.Contains(response.Body.String(), "private") {
				t.Fatalf("无效国内响应必须保持主控元数据边界：%s", response.Body.String())
			}
			request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader([]byte{0x89, 'P', 'N', 'G'}))
			request.Header.Set("Content-Type", "image/png")
			binary := httptest.NewRecorder()
			app.Handler().ServeHTTP(binary, request)
			if binary.Code != http.StatusUnsupportedMediaType {
				t.Fatal("海报受理接口应在读取正文前拒绝图片")
			}
			if invalid := requestHTTP(app.Handler(), http.MethodPost, path, map[string]string{"image": "base64"}, "", ""); invalid.Code != http.StatusBadRequest {
				t.Fatal("海报受理只接受空 JSON 元数据")
			}
		})
	}
}

func TestPosterNormalizesFontAndProcessingErrors(t *testing.T) {
	for _, code := range []string{"POSTER_FONT_UNAVAILABLE", "POSTER_NOT_FOUND", "COS_UPLOAD_FAILED"} {
		t.Run(code, func(t *testing.T) {
			worker := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				unsafe := &APIError{code, "Authorization: Bearer private-key-value; /private/fonts/font.ttf"}
				switch code {
				case "POSTER_FONT_UNAVAILABLE":
					writeJSON(w, http.StatusServiceUnavailable, unsafe)
				case "POSTER_NOT_FOUND":
					writeJSON(w, http.StatusNotFound, unsafe)
				default:
					poster := fixturePoster(strings.Split(r.URL.Path, "/")[3], "ERROR")
					poster.Error = unsafe
					writeJSON(w, http.StatusOK, poster)
				}
			})
			app := testApp(t, worker)
			job := createJob(t, app, "poster-error")
			publish(t, app, job)
			response := requestHTTP(app.Handler(), http.MethodGet, "/api/artworks/"+job.ID+"/poster", nil, "", "")
			if strings.Contains(response.Body.String(), "private") || strings.Contains(response.Body.String(), "Bearer") || strings.Contains(response.Body.String(), "font.ttf") {
				t.Fatalf("公开海报错误应使用安全说明：%s", response.Body.String())
			}
			if code == "POSTER_FONT_UNAVAILABLE" && (response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "字体")) {
				t.Fatal("缺少字体应提供明确安全说明")
			}
			if code == "POSTER_NOT_FOUND" && response.Code != http.StatusNotFound {
				t.Fatal("未创建海报应保留明确状态")
			}
			if code == "COS_UPLOAD_FAILED" && (response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "POSTER_PROCESSING_ERROR")) {
				t.Fatal("海报处理失败应规范化错误")
			}
		})
	}
}
