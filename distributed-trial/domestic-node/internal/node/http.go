package node

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"
)

func validID(id string) bool {
	if len(id) < 1 || len(id) > 80 {
		return false
	}
	for index, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' && index > 0 && index < len(id)-1) {
			return false
		}
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, err *Error) { writeJSON(w, status, err) }

func decodeRequest(w http.ResponseWriter, r *http.Request, value any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 20<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return fail("INVALID_REQUEST", "JSON请求格式无效或超出限制")
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return fail("INVALID_REQUEST", "请求只能包含一个JSON对象")
	}
	return nil
}

// Handler 只输出任务元数据及授权链接，图片正文由独立对象服务交付。
func (s *Service) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		expected := "Bearer " + s.cfg.Token
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte(expected)) != 1 {
			writeError(w, http.StatusUnauthorized, fail("UNAUTHORIZED", "节点鉴权失败"))
			return
		}
		if r.URL.Path == "/internal/health/ready" {
			if r.Method != http.MethodGet {
				writeError(w, http.StatusMethodNotAllowed, fail("METHOD_NOT_ALLOWED", "请求方法无效"))
				return
			}
			if s.store.db.PingContext(r.Context()) != nil {
				writeError(w, http.StatusServiceUnavailable, fail("NOT_READY", "任务数据库不可用"))
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "storageMode": s.cfg.Snapshot.StorageMode, "generationMode": s.cfg.Snapshot.GenerationMode})
			return
		}
		if strings.HasPrefix(r.URL.Path, "/internal/v1/") {
			s.formalHandler(w, r)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/internal/jobs/") {
			writeError(w, http.StatusNotFound, fail("NOT_FOUND", "接口不存在"))
			return
		}
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/internal/jobs/"), "/")
		if len(parts) < 1 || len(parts) > 3 || !validID(parts[0]) {
			writeError(w, http.StatusBadRequest, fail("INVALID_JOB_ID", "任务编号无效"))
			return
		}
		id := parts[0]
		if len(parts) >= 2 && parts[1] == "poster" {
			if len(parts) == 2 && r.Method == http.MethodPost {
				s.postPoster(w, r, id)
				return
			}
			if len(parts) == 2 && r.Method == http.MethodGet {
				s.getPoster(w, r, id)
				return
			}
			if len(parts) == 3 && parts[2] == "links" && r.Method == http.MethodPost {
				s.postPosterLinks(w, r, id)
				return
			}
		}
		if len(parts) == 1 && r.Method == http.MethodPut {
			s.putJob(w, r, id)
			return
		}
		if len(parts) == 1 && r.Method == http.MethodGet {
			s.getJob(w, r, id)
			return
		}
		if len(parts) == 2 && r.Method == http.MethodPost {
			if parts[1] == "links" {
				s.postLinks(w, r, id)
				return
			}
			if parts[1] == "retry-upload" {
				s.retryUpload(w, r, id)
				return
			}
		}
		writeError(w, http.StatusMethodNotAllowed, fail("METHOD_NOT_ALLOWED", "请求方法或接口无效"))
	})
}

func respondFailure(w http.ResponseWriter, err error) {
	if isMissing(err) {
		writeError(w, http.StatusNotFound, fail("JOB_NOT_FOUND", "任务不存在"))
		return
	}
	var known *Error
	if errors.As(err, &known) {
		status := http.StatusConflict
		if known.Code == "INVALID_REQUEST" {
			status = http.StatusBadRequest
		}
		if known.Code == "POSTER_FONT_UNAVAILABLE" {
			status = http.StatusServiceUnavailable
		}
		if known.Code == "POSTER_NOT_FOUND" {
			status = http.StatusNotFound
		}
		writeError(w, status, known)
		return
	}
	writeError(w, http.StatusInternalServerError, fail("INTERNAL_ERROR", "任务处理暂时不可用"))
}

// putJob 校验内容摘要并持久化幂等任务，受理与调用执行相互独立。
func (s *Service) putJob(w http.ResponseWriter, r *http.Request, id string) {
	var request Request
	if err := decodeRequest(w, r, &request); err != nil {
		respondFailure(w, err)
		return
	}
	if request.ActivityID != "trial" || (request.Source != "AI" && request.Source != "FALLBACK") || strings.TrimSpace(request.Prompt) == "" || strings.TrimSpace(request.FinalPrompt) == "" || !utf8.ValidString(request.Prompt) || !utf8.ValidString(request.FinalPrompt) || request.ContentHash != ContentHash(request) {
		writeError(w, http.StatusBadRequest, fail("INVALID_REQUEST", "活动、来源、提示词或内容摘要无效"))
		return
	}
	// 先检查已有任务，使已受理内容在当前环境改变后仍保持幂等响应。
	if existing, err := s.store.get(r.Context(), id); err == nil {
		if existing.Job.ContentHash != request.ContentHash {
			writeError(w, http.StatusConflict, fail("CONTENT_CONFLICT", "同一任务编号已绑定其他内容"))
			return
		}
		writeJSON(w, http.StatusAccepted, existing.Job)
		return
	} else if !isMissing(err) {
		respondFailure(w, err)
		return
	}
	if s.cfg.Snapshot.GenerationMode == "huawei" && request.Source == "AI" && utf8.RuneCountInString(request.FinalPrompt) > 800 {
		writeError(w, http.StatusBadRequest, fail("INVALID_REQUEST", "华为云完整提示词最多800字符"))
		return
	}
	encrypted, err := encryptSnapshot(s.cfg.MasterKey, id, s.cfg.Snapshot)
	if err != nil {
		respondFailure(w, err)
		return
	}
	job, err := s.store.create(r.Context(), id, request, encrypted)
	if err != nil {
		respondFailure(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

// getJob 返回完整任务事实，包含已上传清单和后审状态。
func (s *Service) getJob(w http.ResponseWriter, r *http.Request, id string) {
	record, err := s.store.get(r.Context(), id)
	if err != nil {
		respondFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, record.Job)
}

// postLinks 对已有清单按任务固定存储连接生成短期GET授权。
func (s *Service) postLinks(w http.ResponseWriter, r *http.Request, id string) {
	if err := decodeRequest(w, r, &struct{}{}); err != nil {
		respondFailure(w, err)
		return
	}
	links, err := s.links(r.Context(), id)
	if err != nil {
		respondFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, links)
}

// retryUpload 重新开放暂存对象上传；任务源与生成阶段保持固定。
func (s *Service) retryUpload(w http.ResponseWriter, r *http.Request, id string) {
	if err := decodeRequest(w, r, &struct{}{}); err != nil {
		respondFailure(w, err)
		return
	}
	job, err := s.store.retry(r.Context(), id)
	if err != nil {
		respondFailure(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

// postPoster 受理或复用独立海报任务，失败重试只处理已有图片。
func (s *Service) postPoster(w http.ResponseWriter, r *http.Request, id string) {
	if err := decodeRequest(w, r, &struct{}{}); err != nil {
		respondFailure(w, err)
		return
	}
	poster, err := s.store.enqueuePoster(r.Context(), id, s.posterFont != nil)
	if err != nil {
		respondFailure(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, poster)
}

// getPoster 返回持久化海报状态与对象元数据。
func (s *Service) getPoster(w http.ResponseWriter, r *http.Request, id string) {
	if _, err := s.store.get(r.Context(), id); err != nil {
		respondFailure(w, err)
		return
	}
	poster, err := s.store.getPoster(r.Context(), id)
	if err != nil {
		respondFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, poster.Poster)
}

// postPosterLinks 仅对READY海报签发短期GET链接，图片正文由对象桶交付。
func (s *Service) postPosterLinks(w http.ResponseWriter, r *http.Request, id string) {
	if err := decodeRequest(w, r, &struct{}{}); err != nil {
		respondFailure(w, err)
		return
	}
	links, err := s.posterLinks(r.Context(), id)
	if err != nil {
		respondFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, links)
}
