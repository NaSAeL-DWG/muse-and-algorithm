package node

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

func decodeFormalRequest(w http.ResponseWriter, r *http.Request, value any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 512<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if decoder.Decode(value) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		return fail("INVALID_REQUEST", "JSON请求无效或超出限制")
	}
	return nil
}

// formalHandler 提供正式主节点内部协议；入口已经统一验证节点令牌。
func (s *Service) formalHandler(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/internal/v1/"), "/")
	if len(parts) == 1 && parts[0] == "assets" && r.Method == http.MethodGet {
		s.listAssets(w, r)
		return
	}
	if len(parts) == 1 && parts[0] == "diagnostics" && r.Method == http.MethodPost {
		s.postDiagnostics(w, r)
		return
	}
	if len(parts) < 2 || len(parts) > 3 || !validID(parts[1]) {
		respondFailure(w, fail("INVALID_REQUEST", "资源编号或路径无效"))
		return
	}
	id := parts[1]
	switch parts[0] {
	case "jobs":
		if len(parts) == 2 {
			if r.Method == http.MethodPut {
				s.putFormalJob(w, r, id)
				return
			}
			if r.Method == http.MethodGet {
				s.getJob(w, r, id)
				return
			}
		}
		if len(parts) == 3 && r.Method == http.MethodPost {
			switch parts[2] {
			case "links":
				s.postLinks(w, r, id)
				return
			case "retry-upload":
				s.retryUpload(w, r, id)
				return
			case "recover":
				s.recoverFormalJob(w, r, id)
				return
			}
		}
	case "assets":
		if len(parts) == 2 && r.Method == http.MethodGet {
			s.getAsset(w, r, id)
			return
		}
		if len(parts) == 3 {
			if parts[2] == "content" && r.Method == http.MethodPut {
				s.putAssetContent(w, r, id)
				return
			}
			if parts[2] == "url" && r.Method == http.MethodPut {
				s.putAssetURL(w, r, id)
				return
			}
			if parts[2] == "links" && r.Method == http.MethodPost {
				s.postAssetLinks(w, r, id)
				return
			}
		}
	case "reviews":
		if len(parts) == 2 {
			if r.Method == http.MethodPut {
				s.putRemoteReview(w, r, id)
				return
			}
			if r.Method == http.MethodGet {
				s.getRemoteReview(w, r, id)
				return
			}
		}
	case "posters":
		if len(parts) == 2 {
			if r.Method == http.MethodPut {
				s.putFormalPoster(w, r, id)
				return
			}
			if r.Method == http.MethodGet {
				s.getFormalPoster(w, r, id)
				return
			}
		}
		if len(parts) == 3 && parts[2] == "links" && r.Method == http.MethodPost {
			s.postFormalPosterLinks(w, r, id)
			return
		}
	}
	writeError(w, http.StatusMethodNotAllowed, fail("METHOD_NOT_ALLOWED", "接口或请求方法无效"))
}

// putFormalJob 将固定生成和图片审核配置加密后受理，正式协议始终调用真实适配器。
func (s *Service) putFormalJob(w http.ResponseWriter, r *http.Request, id string) {
	var input FormalJobInput
	if err := decodeFormalRequest(w, r, &input); err != nil {
		respondFailure(w, err)
		return
	}
	if !validID(input.ActivityID) || input.ContentVersion < 1 || strings.TrimSpace(input.Prompt) == "" || strings.TrimSpace(input.FinalPrompt) == "" || !utf8.ValidString(input.Prompt) || !utf8.ValidString(input.FinalPrompt) || (input.Source != "AI" && input.Source != "FALLBACK") {
		respondFailure(w, fail("INVALID_REQUEST", "活动、来源、内容版本或提示词无效"))
		return
	}
	hash := semanticHash(input)
	if existing, err := s.store.get(r.Context(), id); err == nil {
		if existing.Job.ContentHash != hash {
			respondFailure(w, fail("CONTENT_CONFLICT", "同一任务编号已绑定其他内容"))
			return
		}
		writeJSON(w, http.StatusAccepted, existing.Job)
		return
	} else if !isMissing(err) {
		respondFailure(w, err)
		return
	}
	if _, _, err := s.store.getAsset(r.Context(), id); err == nil {
		respondFailure(w, fail("CONTENT_CONFLICT", "任务编号已绑定导入素材"))
		return
	} else if !isMissing(err) {
		respondFailure(w, err)
		return
	}
	if input.Source == "AI" {
		if err := validateProvider(input.Generation, true); err != nil {
			respondFailure(w, err)
			return
		}
		if input.Generation.Provider == "HUAWEI_MAAS" && utf8.RuneCountInString(input.FinalPrompt) > 800 {
			respondFailure(w, fail("INVALID_REQUEST", "华为云完整提示词最多800字符"))
			return
		}
	} else if !validID(input.PoolAssetID) {
		respondFailure(w, fail("INVALID_REQUEST", "图库来源需要固定素材编号"))
		return
	}
	if input.Moderation.Enabled {
		if err := validateProvider(input.Moderation.ProviderConfig, false); err != nil {
			respondFailure(w, err)
			return
		}
	}
	snapshot := s.cfg.Snapshot
	snapshot.Generation = &input.Generation
	snapshot.Moderation = &input.Moderation
	encrypted, err := encryptSnapshot(s.cfg.MasterKey, id, snapshot)
	if err != nil {
		respondFailure(w, err)
		return
	}
	request := Request{Formal: true, ActivityID: input.ActivityID, Source: input.Source, Prompt: input.Prompt, FinalPrompt: input.FinalPrompt, ContentVersion: input.ContentVersion, PoolAssetID: input.PoolAssetID, ContentHash: hash}
	job, err := s.store.create(r.Context(), id, request, encrypted)
	if err != nil {
		respondFailure(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

// putRemoteReview 以独立运行编号固定复审配置，复用原图并保留原任务判定。
func (s *Service) putRemoteReview(w http.ResponseWriter, r *http.Request, id string) {
	var input FormalReviewInput
	if err := decodeFormalRequest(w, r, &input); err != nil {
		respondFailure(w, err)
		return
	}
	if !validID(input.AssetID) || input.ContentVersion < 1 {
		respondFailure(w, fail("INVALID_REQUEST", "复审素材或内容版本无效"))
		return
	}
	if err := validateProvider(input.Moderation.ProviderConfig, false); err != nil {
		respondFailure(w, err)
		return
	}
	if _, _, err := s.resolveAsset(r.Context(), input.AssetID); err != nil {
		respondFailure(w, err)
		return
	}
	result, err := s.store.createRemoteReview(r.Context(), id, input)
	if err != nil {
		respondFailure(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, result)
}

// getRemoteReview 返回持久化复审执行状态和规范化判定。
func (s *Service) getRemoteReview(w http.ResponseWriter, r *http.Request, id string) {
	result, err := s.store.getRemoteReview(r.Context(), id)
	if err != nil {
		respondFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result.Result)
}

// recoverFormalJob 只下载已存在的供应商结果或确认失败，保持任务生成次数固定。
func (s *Service) recoverFormalJob(w http.ResponseWriter, r *http.Request, id string) {
	var input struct {
		Action    string `json:"action"`
		ResultURL string `json:"resultUrl"`
	}
	if err := decodeFormalRequest(w, r, &input); err != nil {
		respondFailure(w, err)
		return
	}
	job, err := s.store.get(r.Context(), id)
	if err != nil {
		respondFailure(w, err)
		return
	}
	if job.Job.Phase != "UNKNOWN" || !job.Request.Formal || job.Job.Manifest != nil {
		respondFailure(w, fail("RECOVERY_UNAVAILABLE", "任务没有待核实的生成结果"))
		return
	}
	if input.Action == "CONFIRM_FAILED" {
		s.terminal(job, "FAILED", fail("GENERATION_CONFIRMED_FAILED", "已确认供应商没有生成结果"))
		writeJSON(w, http.StatusOK, job.Job)
		return
	}
	if input.Action != "RETRY_DOWNLOAD" {
		respondFailure(w, fail("INVALID_REQUEST", "结果恢复操作无效"))
		return
	}
	snapshot, err := decryptSnapshot(s.cfg.MasterKey, id, job.Encrypted)
	if err != nil || snapshot.Generation == nil {
		respondFailure(w, fail("CONFIG_UNAVAILABLE", "任务生成快照不可用"))
		return
	}
	state, err := s.store.execution("job:" + id)
	if err != nil {
		respondFailure(w, err)
		return
	}
	address := state.Generation.ResultURL
	if input.ResultURL != "" {
		address = input.ResultURL
	}
	if address == "" {
		respondFailure(w, fail("RECOVERY_UNAVAILABLE", "尚无供应商已有结果地址，请先核实生成事实"))
		return
	}
	raw, err := downloadRemoteImage(r.Context(), address, snapshot.Generation.AllowHTTP, allowedImageHosts(*snapshot.Generation), time.Duration(snapshot.Generation.TimeoutMS)*time.Millisecond)
	if err != nil {
		respondFailure(w, err)
		return
	}
	job.Stage, err = prepareStage(s.cfg.DataDir, job, snapshot, raw)
	if err != nil {
		respondFailure(w, err)
		return
	}
	job.Job.Phase = "UPLOADING"
	job.Job.CanRecover = false
	job.Job.Error = nil
	job.Claimed = false
	if err = s.store.save(job); err != nil {
		respondFailure(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, job.Job)
}

// postDiagnostics 在国内执行显式能力测试，返回布尔结果并保持图片正文在国内。
func (s *Service) postDiagnostics(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Kind       string           `json:"kind"`
		Generation ProviderConfig   `json:"generation"`
		Moderation ModerationConfig `json:"moderation"`
	}
	if err := decodeFormalRequest(w, r, &input); err != nil {
		respondFailure(w, err)
		return
	}
	result := map[string]bool{"text": false, "image": false, "generation": false}
	var err error
	switch input.Kind {
	case "GENERATION":
		_, err = generateFormalOnce(r.Context(), input.Generation, "A watercolor illustration of a quiet school library, no text.", "diagnostic")
		result["generation"] = err == nil
	case "MODERATION":
		_, err = moderateFormalOnce(r.Context(), input.Moderation, mockImage("DIAGNOSTIC TEST ONLY"))
		result["image"] = err == nil
	default:
		err = fail("INVALID_REQUEST", "能力测试类型无效")
	}
	if err != nil {
		var unknown *providerFailure
		if errors.As(err, &unknown) {
			err = unknown.Detail
		}
		respondFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}
