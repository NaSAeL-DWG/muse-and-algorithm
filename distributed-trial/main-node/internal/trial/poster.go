package trial

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
)

type remotePoster struct {
	JobID  string    `json:"jobId"`
	Status string    `json:"status"`
	Object *Object   `json:"object,omitempty"`
	Error  *APIError `json:"error,omitempty"`
}

type posterLink struct {
	URL       string `json:"url"`
	ExpiresAt string `json:"expiresAt"`
}

type posterResult struct {
	Status    string    `json:"status"`
	Error     *APIError `json:"error,omitempty"`
	URL       string    `json:"url,omitempty"`
	ExpiresAt string    `json:"expiresAt,omitempty"`
}

func validPosterObject(object *Object) bool {
	if object == nil || object.Variant != "poster" || !hashPattern.MatchString(object.SHA256) || object.Bytes < 1 || object.Bytes > 50<<20 || object.Width < 1 || object.Height < 1 || object.Width > 20000 || object.Height > 20000 || int64(object.Width)*int64(object.Height) > 80_000_000 {
		return false
	}
	if object.MIME != "image/png" && object.MIME != "image/jpeg" && object.MIME != "image/webp" {
		return false
	}
	if object.Key == "" || len(object.Key) > 1024 || strings.HasPrefix(object.Key, "/") || strings.ContainsAny(object.Key, "\\?#") || strings.Contains(object.Key, "://") || strings.IndexFunc(object.Key, unicode.IsControl) >= 0 {
		return false
	}
	for _, segment := range strings.Split(object.Key, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

func validRemotePoster(poster remotePoster, id string) bool {
	if poster.JobID != id || (poster.Object != nil && !validPosterObject(poster.Object)) {
		return false
	}
	switch poster.Status {
	case "QUEUED", "RENDERING", "UPLOADING", "ERROR":
		return true
	case "READY":
		return poster.Object != nil && poster.Error == nil
	default:
		return false
	}
}

func validPosterLink(link posterLink) bool {
	expires, err := time.Parse(time.RFC3339, link.ExpiresAt)
	if err != nil || !expires.After(time.Now()) || expires.After(time.Now().Add(time.Hour)) || len(link.URL) > 8192 {
		return false
	}
	parsed, err := url.Parse(link.URL)
	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != "" && parsed.User == nil && parsed.Fragment == ""
}

// publicPosterError 使用固定公开说明，节点路径、供应商响应和字体路径保持在国内节点。
func publicPosterError(remote *APIError) *APIError {
	if remote != nil && (remote.Code == "POSTER_FONT_MISSING" || remote.Code == "POSTER_FONT_UNAVAILABLE" || remote.Code == "POSTER_FONT_INVALID") {
		return &APIError{"POSTER_FONT_UNAVAILABLE", "国内节点海报字体尚未就绪，请联系管理员配置后重试"}
	}
	return &APIError{"POSTER_PROCESSING_ERROR", "国内节点海报处理遇到异常，请联系管理员检查；本次作品已保留"}
}

// handlePosterCreate 仅为当前公开作品请求幂等海报任务，请求和响应均为 JSON 元数据。
func (a *App) handlePosterCreate(w http.ResponseWriter, r *http.Request) {
	var request struct{}
	if err := decodeRequest(w, r, &request); err != nil {
		writeError(w, err)
		return
	}
	a.handlePoster(w, r, http.MethodPost, request)
}

// handlePosterStatus 查询既有海报，仅在已就绪时授权私有存储的短期下载链接。
func (a *App) handlePosterStatus(w http.ResponseWriter, r *http.Request) {
	a.handlePoster(w, r, http.MethodGet, nil)
}

func (a *App) handlePoster(w http.ResponseWriter, r *http.Request, method string, payload any) {
	id := r.PathValue("id")
	if !idPattern.MatchString(id) || !a.store.publicAllowed(r.Context(), id) {
		writeError(w, errNotFound)
		return
	}
	var remote remotePoster
	err := a.workerRequest(r.Context(), method, "/internal/jobs/"+id+"/poster", payload, &remote)
	if !a.store.publicAllowed(r.Context(), id) {
		writeError(w, errNotFound)
		return
	}
	if err != nil {
		var failure workerFailure
		if errors.As(err, &failure) {
			if failure.code == "POSTER_FONT_UNAVAILABLE" {
				writeError(w, publicPosterError(&APIError{Code: failure.code}))
				return
			}
			if failure.status == http.StatusNotFound && failure.code == "POSTER_NOT_FOUND" {
				writeError(w, &APIError{"POSTER_NOT_FOUND", "海报尚未创建，请点击制作海报"})
				return
			}
		}
		writeError(w, &APIError{"WORKER_UNAVAILABLE", "海报状态暂不可用，请稍后查询本次任务"})
		return
	}
	if !validRemotePoster(remote, id) {
		writeError(w, &APIError{"WORKER_UNAVAILABLE", "海报状态暂不可用，请稍后查询本次任务"})
		return
	}
	result := posterResult{Status: remote.Status}
	if remote.Error != nil || remote.Status == "ERROR" {
		result.Error = publicPosterError(remote.Error)
	}
	if remote.Status == "READY" {
		var link posterLink
		err := a.workerRequest(r.Context(), http.MethodPost, "/internal/jobs/"+id+"/poster/links", struct{}{}, &link)
		if !a.store.publicAllowed(r.Context(), id) {
			writeError(w, errNotFound)
			return
		}
		if err != nil || !validPosterLink(link) {
			writeError(w, &APIError{"WORKER_UNAVAILABLE", "海报下载链接暂不可用，请稍后刷新链接"})
			return
		}
		result.URL, result.ExpiresAt = link.URL, link.ExpiresAt
	}
	// 签发中的撤展或隐藏优先于迟到的国内响应，旧短链继续遵循自身有效期。
	if !a.store.publicAllowed(r.Context(), id) {
		writeError(w, errNotFound)
		return
	}
	status := http.StatusOK
	if method == http.MethodPost {
		status = http.StatusAccepted
	}
	writeJSON(w, status, result)
}
