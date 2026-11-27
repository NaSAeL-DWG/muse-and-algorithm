package trial

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, err error) {
	apiErr := asAPIError(err)
	status := http.StatusInternalServerError
	switch apiErr.Code {
	case "INVALID_REQUEST":
		status = http.StatusBadRequest
	case "UNAUTHORIZED":
		status = http.StatusUnauthorized
	case "UNSUPPORTED_MEDIA_TYPE":
		status = http.StatusUnsupportedMediaType
	case "NOT_FOUND", "POSTER_NOT_FOUND":
		status = http.StatusNotFound
	case "CONFLICT", "IDEMPOTENCY_CONFLICT", "QUOTA_RESERVED":
		status = http.StatusConflict
	case "WORKER_UNAVAILABLE", "INVALID_WORKER_RESULT", "POSTER_FONT_UNAVAILABLE":
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, apiErr)
}

func decodeRequest(w http.ResponseWriter, r *http.Request, target any) error {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return &APIError{"UNSUPPORTED_MEDIA_TYPE", "接口仅接收JSON元数据"}
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if decoder.Decode(target) != nil || decoder.Decode(new(any)) != io.EOF {
		return errInvalid
	}
	return nil
}

func (a *App) admin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		expected := "Bearer " + a.config.AdminToken
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte(expected)) != 1 {
			writeError(w, &APIError{"UNAUTHORIZED", "需要测试管理员凭据"})
			return
		}
		next(w, r)
	}
}

// Handler 组装独立测试API，公共馆藏与每次链接签发分别校验当前展示权限。
func (a *App) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health/ready", a.handleReady)
	mux.HandleFunc("GET /api/admin/status", a.admin(a.handleStatus))
	mux.HandleFunc("PUT /api/admin/quota", a.admin(a.handleQuota))
	mux.HandleFunc("POST /api/admin/quota/reset", a.admin(a.handleQuotaReset))
	mux.HandleFunc("POST /api/jobs", a.admin(a.handleCreate))
	mux.HandleFunc("GET /api/jobs/{id}", a.admin(a.handleJob))
	mux.HandleFunc("GET /api/artworks", a.handleGallery)
	mux.HandleFunc("GET /api/artworks/{id}/links", a.handleLinks)
	mux.HandleFunc("POST /api/artworks/{id}/poster", a.handlePosterCreate)
	mux.HandleFunc("GET /api/artworks/{id}/poster", a.handlePosterStatus)
	mux.HandleFunc("POST /api/admin/jobs/{id}/withdraw", a.admin(a.handleWithdraw))
	mux.HandleFunc("POST /api/admin/jobs/{id}/restore", a.admin(a.handleRestore))
	mux.HandleFunc("POST /api/admin/jobs/{id}/retry-upload", a.admin(a.handleRetryUpload))
	mux.HandleFunc("PUT /api/admin/visibility", a.admin(a.handleVisibility))
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) { writeError(w, errNotFound) })
	mux.HandleFunc("/", a.handleStatic)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		mux.ServeHTTP(w, r)
	})
}

// handleReady 返回主节点数据库的可用状态。
func (a *App) handleReady(w http.ResponseWriter, r *http.Request) {
	if err := a.store.db.PingContext(r.Context()); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]bool{"ok": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleStatus 仅向管理员返回数值配额、节点模式和任务元数据。
func (a *App) handleStatus(w http.ResponseWriter, r *http.Request) {
	quota, visible, jobs, err := a.store.snapshot(r.Context(), false)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"quota": quota, "visible": visible, "worker": a.workerHealth(r.Context()), "jobs": jobs})
}

// handleQuota 使用独立版本比较，仅额度值变化时补满余额。
func (a *App) handleQuota(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Limit           json.RawMessage `json:"limit"`
		ExpectedVersion int64           `json:"expectedVersion"`
	}
	if err := decodeRequest(w, r, &request); err != nil {
		writeError(w, err)
		return
	}
	var limit *int64
	if len(request.Limit) == 0 || json.Unmarshal(request.Limit, &limit) != nil || request.ExpectedVersion < 1 {
		writeError(w, errInvalid)
		return
	}
	quota, err := a.store.setQuota(r.Context(), limit, request.ExpectedVersion, false)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, quota)
}

// handleQuotaReset 显式补满当前额度并保留在途预占。
func (a *App) handleQuotaReset(w http.ResponseWriter, r *http.Request) {
	var request struct {
		ExpectedVersion int64 `json:"expectedVersion"`
	}
	if err := decodeRequest(w, r, &request); err != nil {
		writeError(w, err)
		return
	}
	quota, err := a.store.setQuota(r.Context(), nil, request.ExpectedVersion, true)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, quota)
}

// handleCreate 持久化任务和配置快照后返回202，生成由应用级调度器接续执行。
func (a *App) handleCreate(w http.ResponseWriter, r *http.Request) {
	var request CreateRequest
	if err := decodeRequest(w, r, &request); err != nil {
		writeError(w, err)
		return
	}
	snapshot, err := sealPrecheck(a.config)
	if err != nil {
		writeError(w, err)
		return
	}
	job, err := a.store.create(r.Context(), request, r.Header.Get("Idempotency-Key"), snapshot, a.config.Precheck.Enabled)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

// handleJob 返回测试管理员可读取的单条任务及稳定对象清单。
func (a *App) handleJob(w http.ResponseWriter, r *http.Request) {
	job, err := a.store.get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, job.Job)
}

// handleGallery 只公开当前活动可见的已发布作品，省略对象身份及内部审核信息。
func (a *App) handleGallery(w http.ResponseWriter, r *http.Request) {
	_, _, items, err := a.store.snapshot(r.Context(), true)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// handleLinks 按当前状态授权签名链接，签发返回后再次校验撤展和活动可见性。
func (a *App) handleLinks(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !idPattern.MatchString(id) || !a.store.publicAllowed(r.Context(), id) {
		writeError(w, errNotFound)
		return
	}
	var links Links
	if err := a.workerRequest(r.Context(), http.MethodPost, "/internal/jobs/"+id+"/links", struct{}{}, &links); err != nil || !validLinks(links) {
		writeError(w, &APIError{"WORKER_UNAVAILABLE", "图片授权链接暂不可用，请稍后重试"})
		return
	}
	if !a.store.publicAllowed(r.Context(), id) {
		writeError(w, errNotFound)
		return
	}
	writeJSON(w, http.StatusOK, links)
}

// handleWithdraw 保存面向用户的撤展原因并停止新的公开链接授权。
func (a *App) handleWithdraw(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Reason string `json:"reason"`
	}
	if err := decodeRequest(w, r, &request); err != nil {
		writeError(w, err)
		return
	}
	job, err := a.store.moderatePublication(r.Context(), r.PathValue("id"), request.Reason, false)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, job)
}

// handleRestore 仅恢复已发布后被撤展、且保留合格审核结果的作品。
func (a *App) handleRestore(w http.ResponseWriter, r *http.Request) {
	var request struct{}
	if err := decodeRequest(w, r, &request); err != nil {
		writeError(w, err)
		return
	}
	job, err := a.store.moderatePublication(r.Context(), r.PathValue("id"), "", true)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, job)
}

// handleRetryUpload 仅代理国内节点的已暂存对象上传恢复，传输内容保持JSON元数据。
func (a *App) handleRetryUpload(w http.ResponseWriter, r *http.Request) {
	var request struct{}
	if err := decodeRequest(w, r, &request); err != nil {
		writeError(w, err)
		return
	}
	id := r.PathValue("id")
	job, err := a.store.get(r.Context(), id)
	if err != nil {
		writeError(w, err)
		return
	}
	if job.Phase != "UPLOADING" || job.Status != "PROCESSING" {
		writeError(w, errConflict)
		return
	}
	var remote RemoteJob
	if err := a.workerRequest(r.Context(), http.MethodPost, "/internal/jobs/"+id+"/retry-upload", request, &remote); err != nil {
		writeError(w, &APIError{"WORKER_UNAVAILABLE", "国内节点暂不能恢复上传，请稍后重试"})
		return
	}
	if err := a.store.applyRemote(r.Context(), id, remote); err != nil {
		writeError(w, err)
		return
	}
	job, err = a.store.get(r.Context(), id)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, job.Job)
}

// handleVisibility 原子切换单场活动的公开馆藏及链接授权。
func (a *App) handleVisibility(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Visible *bool `json:"visible"`
	}
	if err := decodeRequest(w, r, &request); err != nil {
		writeError(w, err)
		return
	}
	if request.Visible == nil {
		writeError(w, errInvalid)
		return
	}
	if err := a.store.setVisibility(r.Context(), *request.Visible); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"visible": *request.Visible})
}

// handleStatic 从独立测试台目录提供页面和脚本，不提供数据目录或媒体代理路由。
func (a *App) handleStatic(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, errNotFound)
		return
	}
	clean := path.Clean("/" + r.URL.Path)
	if clean == "/" {
		clean = "/index.html"
	}
	extension := strings.ToLower(path.Ext(clean))
	if extension != ".html" && extension != ".js" && extension != ".css" && extension != ".json" && extension != ".woff2" {
		writeError(w, errNotFound)
		return
	}
	filename := filepath.Join(a.config.WebDir, filepath.FromSlash(strings.TrimPrefix(clean, "/")))
	info, err := os.Stat(filename)
	if err != nil || info.IsDir() || strings.HasPrefix(path.Base(clean), ".") {
		writeError(w, errNotFound)
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeFile(w, r, filename)
}
