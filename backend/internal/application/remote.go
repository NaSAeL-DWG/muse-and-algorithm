package application

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/url"
	"path"
	"strings"
	"time"

	"ai-gallery/backend/internal/ai"
	"ai-gallery/backend/internal/domestic"
	"ai-gallery/backend/internal/media"
)

func (a *App) MediaMode() string {
	if a.options.Node != nil {
		return "remote"
	}
	return "local"
}

func (a *App) remoteGeneration(gen GenerationConfig) map[string]any {
	return map[string]any{"provider": gen.Provider, "baseUrl": gen.BaseURL, "apiKeys": a.decryptPool(gen.KeyCiphers, gen.KeyCipher), "model": gen.Model, "size": gen.ImageSize, "timeoutMs": gen.TimeoutMS, "maxRetries": gen.MaxRetries, "authCooldownSeconds": ai.AuthCooldownSeconds(gen.AuthCooldownSeconds), "allowedImageHosts": gen.AllowedImageHosts, "allowHttp": a.options.AllowHTTP, "configVersion": gen.ConfigVersion}
}
func (a *App) remoteModeration(mod ModerationConfig) map[string]any {
	return map[string]any{"enabled": mod.Postcheck.AIEnabled, "provider": mod.Provider, "apiStyle": mod.APIStyle, "baseUrl": mod.BaseURL, "apiKeys": a.decryptPool(mod.KeyCiphers, mod.KeyCipher), "model": mod.Model, "responseFormat": mod.ResponseFormat, "policy": mod.Policy, "policyVersion": mod.PolicyVersion, "configVersion": mod.ConfigVersion, "timeoutMs": mod.TimeoutMS, "maxRetries": mod.MaxRetries, "authCooldownSeconds": ai.AuthCooldownSeconds(mod.AuthCooldownSeconds), "retryDelaysMs": mod.RetryDelaysMS, "stageTimeoutMs": mod.StageTimeoutMS, "allowHttp": a.options.AllowHTTP}
}

// remoteAsset 验证三图清单后只保留对象索引，图片字节始终留在国内。
func remoteAsset(id string, manifest *domestic.Manifest, created time.Time) (media.Asset, error) {
	if id == "" || manifest == nil || manifest.Bucket == "" || manifest.Region == "" || len(manifest.Objects) != 3 {
		return media.Asset{}, errors.New("invalid remote manifest")
	}
	asset := media.Asset{ID: id, RemoteID: id, CreatedAt: created}
	seen := map[string]bool{}
	for _, object := range manifest.Objects {
		decoded, err := hex.DecodeString(object.SHA256)
		if err != nil || len(decoded) != 32 || !validObjectKey(object.Key) || object.Bytes < 1 || object.Bytes > media.MaxImageBytes || object.Width < 1 || object.Height < 1 || object.Width > media.MaxImageDimension || object.Height > media.MaxImageDimension || int64(object.Width)*int64(object.Height) > media.MaxImagePixels || seen[object.Variant] {
			return media.Asset{}, errors.New("invalid remote object")
		}
		if object.MIME != "image/jpeg" && object.MIME != "image/png" && object.MIME != "image/webp" {
			return media.Asset{}, errors.New("invalid remote mime")
		}
		seen[object.Variant] = true
		switch object.Variant {
		case "original":
			asset.OriginalPath = object.Key
			asset.SHA256 = object.SHA256
			asset.Width = object.Width
			asset.Height = object.Height
			asset.MIME = object.MIME
		case "display":
			asset.DisplayPath = object.Key
		case "thumbnail":
			asset.ThumbnailPath = object.Key
		default:
			return media.Asset{}, errors.New("invalid remote variant")
		}
	}
	if !seen["original"] || !seen["display"] || !seen["thumbnail"] {
		return media.Asset{}, errors.New("missing remote variants")
	}
	asset.RemoteManifest = json.RawMessage(encode(manifest))
	return asset, nil
}

func validObjectKey(key string) bool {
	if key == "" || len(key) > 1024 || strings.ContainsAny(key, "\\\x00:?#%") || strings.HasPrefix(key, "/") || path.Clean(key) != key {
		return false
	}
	for _, segment := range strings.Split(key, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

func waitNode(ctx context.Context) error {
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// remoteGenerate 固定节点任务编号与图库选择，网络恢复后重复提交同一幂等任务。
func (a *App) remoteGenerate(ctx context.Context, job Job, gen GenerationConfig, mod ModerationConfig) (media.Asset, error) {
	var remoteID, poolID string
	if err := a.DB.QueryRowContext(ctx, `SELECT remote_job_id,remote_pool_id FROM jobs WHERE id=?`, job.ID).Scan(&remoteID, &poolID); err != nil {
		return media.Asset{}, err
	}
	if remoteID == "" {
		remoteID = job.ID
		if gen.Source == "FALLBACK" {
			items, err := a.ListPool(ctx)
			if err != nil {
				return media.Asset{}, err
			}
			remoteItems := []media.PoolItem{}
			for _, item := range items {
				if item.Asset.RemoteID != "" {
					remoteItems = append(remoteItems, item)
				}
			}
			if len(remoteItems) == 0 {
				return media.Asset{}, &ai.CallError{Code: "LOCAL_POOL_UNAVAILABLE"}
			}
			index, err := rand.Int(rand.Reader, big.NewInt(int64(len(remoteItems))))
			if err != nil {
				return media.Asset{}, err
			}
			poolID = remoteItems[index.Int64()].Asset.RemoteID
		}
		if err := a.generationUpdate(ctx, job, `remote_job_id=?,remote_pool_id=?`, remoteID, poolID); err != nil {
			return media.Asset{}, err
		}
	}
	request := map[string]any{"activityId": job.ActivityID, "source": gen.Source, "prompt": job.Prompt, "finalPrompt": job.FinalPrompt, "contentVersion": 1, "generation": a.remoteGeneration(gen), "moderation": a.remoteModeration(mod), "poolAssetId": poolID}
	loggedFailure := false
	diagnosticConfig := a.generationProvider(gen, job.ID)
	diagnosticConfig.APIKeys = append(diagnosticConfig.APIKeys, a.decryptPool(mod.KeyCiphers, mod.KeyCipher)...)
	diagnosticConfig.APIKeys = append(diagnosticConfig.APIKeys, job.Prompt, job.FinalPrompt, job.Nickname)
	for {
		result, err := a.options.Node.PutJob(ctx, remoteID, request)
		if err == nil {
			if result.ID != remoteID || result.Source != gen.Source || result.ResultVersion < 1 {
				return media.Asset{}, &ai.CallError{Code: "INVALID_NODE_RESULT", Unknown: true}
			}
			if err := a.generationUpdate(ctx, job, `remote_can_recover=?`, result.CanRecover); err != nil {
				return media.Asset{}, err
			}
			if result.Manifest != nil {
				assetID := result.AssetID
				if assetID == "" {
					assetID = result.ID
				}
				asset, err := remoteAsset(assetID, result.Manifest, result.CreatedAt)
				if err != nil {
					return media.Asset{}, &ai.CallError{Code: "INVALID_NODE_MANIFEST", Unknown: true}
				}
				return asset, nil
			}
			if result.Phase == "UPLOADING" && result.Error != nil {
				if !loggedFailure {
					a.logFailure("国内节点任务失败", result.Error, diagnosticConfig, "jobId", job.ID)
					loggedFailure = true
				}
				_ = a.options.Node.JSON(ctx, "POST", "/internal/v1/jobs/"+url.PathEscape(remoteID)+"/retry-upload", map[string]any{}, nil)
			}
			if result.Phase == "UNKNOWN" {
				failure := nodeCallError(result.Error, diagnosticConfig, "GENERATION_RESULT_UNKNOWN", remoteID)
				failure.Unknown = true
				return media.Asset{}, failure
			}
			if result.Phase == "ERROR" || result.Phase == "FAILED" {
				code := "GENERATION_FAILED"
				if result.Error != nil {
					code = result.Error.Code
				}
				a.logFailure("国内节点任务失败", result.Error, diagnosticConfig, "jobId", job.ID, "errorCode", code)
				return media.Asset{}, nodeCallError(result.Error, diagnosticConfig, code, remoteID)
			}
			if err := a.generationUpdate(ctx, job, `status='GENERATING',generation_attempt_count=1,upstream_task_id=?`, remoteID); err != nil {
				return media.Asset{}, err
			}
		} else {
			if !loggedFailure {
				a.logFailure("国内节点调用失败", err, diagnosticConfig, "jobId", job.ID)
				loggedFailure = true
			}
			var nodeError *domestic.Error
			if errors.As(err, &nodeError) && nodeError.Status >= 400 && nodeError.Status < 500 {
				failure := nodeCallError(nodeError, diagnosticConfig, nodeError.Code, remoteID)
				failure.Unknown = nodeError.Status == 409 || nodeError.Status == 401 || nodeError.Status == 403
				return media.Asset{}, failure
			}
		}
		// 节点断网保持任务和预占，恢复后继续查询同一国内持久化任务。
		if err := waitNode(ctx); err != nil {
			return media.Asset{}, err
		}
	}
}

// remoteCheck 把国内后审或独立复审结论并入既有审核与发布栅栏。
func (a *App) remoteCheck(ctx context.Context, job Job, mod ModerationConfig, art *Artwork) (string, error) {
	run, err := a.ensureRun(ctx, job, mod, "IMAGE_AI", art)
	if err != nil {
		return "", err
	}
	if run.Status != "RUNNING" {
		if run.Status == "ERROR" {
			return "ERROR", nil
		}
		return run.Verdict, nil
	}
	if !mod.Postcheck.AIEnabled {
		return "SKIPPED", a.completeRun(ctx, run, "SKIPPED", "检查按任务快照关闭", nil)
	}
	if art.Asset.RemoteID == "" {
		return "ERROR", a.completeRun(ctx, run, "ERROR", "图片需要迁移至国内节点后执行复审", nil)
	}
	var reviewID string
	var remoteJobID string
	var reviewStage sql.NullString
	if err := a.DB.QueryRowContext(ctx, `SELECT COALESCE(j.current_review_id,''),r.stage,j.remote_job_id FROM jobs j LEFT JOIN review_requests r ON r.id=j.current_review_id WHERE j.id=?`, job.ID).Scan(&reviewID, &reviewStage, &remoteJobID); err != nil {
		return "", err
	}
	loggedFailure := false
	diagnosticConfig := a.providerConfig(mod)
	diagnosticConfig.APIKeys = append(diagnosticConfig.APIKeys, job.Prompt, job.FinalPrompt, job.Nickname)
	for {
		var result *domestic.Review
		var resultError *domestic.Error
		if reviewID != "" && reviewStage.String == "OUTPUT" || remoteJobID == "" {
			var remote domestic.ReviewRun
			err = a.options.Node.JSON(ctx, "PUT", "/internal/v1/reviews/"+url.PathEscape(run.ID), map[string]any{"assetId": art.Asset.RemoteID, "contentVersion": art.ContentVersion, "moderation": a.remoteModeration(mod)}, &remote)
			result = remote.Review
			resultError = remote.Error
		} else {
			var remote domestic.Job
			remote, err = a.options.Node.Job(ctx, remoteJobID)
			result = remote.Review
			resultError = remote.Error
		}
		if err == nil && result != nil {
			if result.Verdict == "ERROR" && resultError != nil {
				a.logFailure("国内节点审核失败", resultError, diagnosticConfig, "jobId", job.ID, "runId", run.ID)
			}
			verdict := result.Verdict
			if verdict != "PASS" && verdict != "DENIED" && verdict != "SKIPPED" && verdict != "ERROR" {
				return "ERROR", a.completeRun(ctx, run, "ERROR", "INVALID_NODE_REVIEW", nil)
			}
			attempts := result.Attempts
			if attempts < 1 {
				attempts = 1
			}
			if attempts > 4 {
				attempts = 4
			}
			if len(result.AttemptRecords) > 4 {
				return "ERROR", a.completeRun(ctx, run, "ERROR", "INVALID_NODE_ATTEMPT", nil)
			}
			seenAttempts := map[int]bool{}
			for _, attempt := range result.AttemptRecords {
				_, timeErr := time.Parse(time.RFC3339Nano, attempt.CreatedAt)
				if attempt.AttemptNumber < 1 || attempt.AttemptNumber > 4 || attempt.LatencyMS < 0 || timeErr != nil || seenAttempts[attempt.AttemptNumber] {
					return "ERROR", a.completeRun(ctx, run, "ERROR", "INVALID_NODE_ATTEMPT", nil)
				}
				seenAttempts[attempt.AttemptNumber] = true
				if attempt.AttemptNumber > attempts {
					attempts = attempt.AttemptNumber
				}
				attempt.ProviderRequestID = ai.SanitizeDiagnostic(attempt.ProviderRequestID, a.providerConfig(mod), 200)
				_, err = a.DB.ExecContext(ctx, `INSERT OR IGNORE INTO moderation_attempts(run_id,attempt_number,provider_request_id,verdict,error_code,latency_ms,created_at)VALUES(?,?,?,?,?,?,?)`, run.ID, attempt.AttemptNumber, attempt.ProviderRequestID, attempt.Verdict, attempt.ErrorCode, attempt.LatencyMS, attempt.CreatedAt)
				if err != nil {
					return "", err
				}
			}
			if len(result.AttemptRecords) == 0 {
				code := any(nil)
				stored := any(nil)
				if verdict == "ERROR" {
					code = "REMOTE_MODERATION_ERROR"
				} else {
					stored = verdict
				}
				_, err = a.DB.ExecContext(ctx, `INSERT OR IGNORE INTO moderation_attempts(run_id,attempt_number,provider_request_id,verdict,error_code,latency_ms,created_at)VALUES(?,?,?,?,?,0,?)`, run.ID, attempts, result.ProviderRequestID, stored, code, now())
				if err != nil {
					return "", err
				}
			}
			_, err = a.DB.ExecContext(ctx, `UPDATE moderation_runs SET attempt_count=? WHERE id=?`, attempts, run.ID)
			if err != nil {
				return "", err
			}
			return verdict, a.completeRun(ctx, run, verdict, result.Reason, result.Categories)
		}
		if err == nil && resultError != nil {
			a.logFailure("国内节点审核失败", resultError, diagnosticConfig, "jobId", job.ID, "runId", run.ID)
			return "ERROR", a.completeRun(ctx, run, "ERROR", resultError.Code, nil)
		}
		if err != nil {
			if !loggedFailure {
				a.logFailure("国内节点调用失败", err, diagnosticConfig, "jobId", job.ID, "runId", run.ID)
				loggedFailure = true
			}
			var remoteError *domestic.Error
			if errors.As(err, &remoteError) && remoteError.Status >= 400 && remoteError.Status < 500 {
				return "ERROR", a.completeRun(ctx, run, "ERROR", remoteError.Code, nil)
			}
		}
		if err := waitNode(ctx); err != nil {
			return "", err
		}
	}
}

// ListPool 汇总已检查图库，国内部署只抽取远程素材元数据。
func (a *App) ListPool(ctx context.Context) ([]media.PoolItem, error) {
	items := []media.PoolItem{}
	if a.options.Node == nil {
		return a.Media.ListPool(ctx)
	}
	rows, err := a.DB.QueryContext(ctx, `SELECT asset_json,review_json FROM remote_media WHERE kind='POOL' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var assetRaw, reviewRaw string
		var item media.PoolItem
		if err := rows.Scan(&assetRaw, &reviewRaw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(assetRaw), &item.Asset); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(reviewRaw), &item.Review); err != nil {
			return nil, err
		}
		if item.Review.Allowed {
			items = append(items, item)
		}
	}
	return items, rows.Err()
}

// RegisterPoolStream 把管理员图片直接传到国内并只在主库保存检查与对象清单。
func (a *App) RegisterPoolStream(ctx context.Context, body io.Reader, review media.PoolReview) (media.Asset, error) {
	if a.options.Node == nil {
		raw, err := io.ReadAll(io.LimitReader(body, media.MaxImageBytes+1))
		if err != nil {
			return media.Asset{}, err
		}
		return a.Media.RegisterPool(ctx, raw, review)
	}
	if !review.Allowed || strings.TrimSpace(review.Reason) == "" {
		return media.Asset{}, problem(422, "POOL_REVIEW_REQUIRED", "请填写素材检查依据")
	}
	asset, err := a.UploadPoolAsset(ctx, body)
	if err != nil {
		return media.Asset{}, err
	}
	return asset, a.RegisterRemotePool(ctx, asset, review)
}

// UploadPoolAsset 流式接纳单个管理素材，审核信息完整后再进入主库抽样池。
func (a *App) UploadPoolAsset(ctx context.Context, body io.Reader) (media.Asset, error) {
	remote, err := a.options.Node.Upload(ctx, newID("pool"), "POOL", "", body)
	if err != nil {
		return media.Asset{}, remoteProblem(err)
	}
	asset, err := remoteAsset(remote.ID, &remote.Manifest, remote.CreatedAt)
	if err != nil {
		return media.Asset{}, problem(502, "INVALID_NODE_MANIFEST", "国内节点返回的图片清单不完整")
	}
	return asset, nil
}
func (a *App) RegisterRemotePool(ctx context.Context, asset media.Asset, review media.PoolReview) error {
	if !review.Allowed || strings.TrimSpace(review.Reason) == "" || review.CheckedBy == "" {
		return problem(422, "POOL_REVIEW_REQUIRED", "请填写素材检查依据")
	}
	_, err := a.DB.ExecContext(ctx, `INSERT INTO remote_media(id,kind,asset_json,review_json,created_at)VALUES(?,'POOL',?,?,?)`, asset.ID, encode(asset), encode(review), now())
	return err
}

func remoteProblem(err error) error {
	var value *domestic.Error
	if errors.As(err, &value) {
		status := 502
		if value.Status == 404 {
			status = 404
		}
		if value.Status == 409 {
			status = 409
		}
		if value.Status == 422 {
			status = 422
		}
		result := &APIError{Status: status, Code: value.Code, Message: "国内图片节点暂不可用，请稍后重试"}
		if value.Details != nil {
			details := value.Details
			result.Details = &ErrorDetails{UpstreamStatus: details.UpstreamStatus, UpstreamCode: details.UpstreamCode, UpstreamType: details.UpstreamType, UpstreamRequestID: details.UpstreamRequestID, SourceMessage: details.SourceMessage}
		}
		return result
	}
	return problem(502, "NODE_UNAVAILABLE", "国内图片节点暂不可用，请稍后重试")
}

// MediaLink 只签发对象地址；调用方先按活动、作品或图库权限进行授权。
func (a *App) MediaLink(ctx context.Context, asset media.Asset, variant, filename string, download bool) (domestic.Link, error) {
	if a.options.Node == nil || asset.RemoteID == "" {
		return domestic.Link{}, problem(409, "LOCAL_MEDIA", "当前图片使用本地存储")
	}
	if variant != "original" && variant != "display" && variant != "thumbnail" {
		return domestic.Link{}, problem(422, "INVALID_VARIANT", "图片版本不受支持")
	}
	link, err := a.options.Node.Link(ctx, asset.RemoteID, variant, filename, download)
	if err != nil {
		a.logFailure("媒体访问失败", err, ai.Config{}, "assetId", asset.ID)
		return link, remoteProblem(err)
	}
	if !a.validLink(link) {
		return domestic.Link{}, problem(502, "INVALID_NODE_LINK", "图片地址暂不可用")
	}
	return link, nil
}

func (a *App) validLink(link domestic.Link) bool {
	u, err := url.Parse(link.URL)
	return err == nil && u.Host != "" && u.User == nil && u.Fragment == "" && link.ExpiresAt.After(time.Now()) && !link.ExpiresAt.After(time.Now().Add(15*time.Minute)) && (u.Scheme == "https" || a.options.AllowHTTP && u.Scheme == "http")
}

// MediaStatus 提供管理员可见的节点可用性，响应不含连接地址与令牌。
func (a *App) MediaStatus(ctx context.Context) map[string]any {
	value := map[string]any{"mode": a.MediaMode(), "reachable": true, "posterSupported": a.options.Node != nil}
	if a.options.Node != nil {
		var out map[string]any
		err := a.options.Node.JSON(ctx, "GET", "/internal/health/ready", nil, &out)
		if err != nil {
			value["reachable"] = false
			value["code"] = "NODE_UNAVAILABLE"
		}
	}
	return value
}

// recoverRemoteResult 只恢复国内节点保留的既有结果，随后沿原任务快照进入后审。
func (a *App) recoverRemoteResult(ctx context.Context, id, reason string, expected int64, actor string) error {
	if strings.TrimSpace(reason) == "" {
		return problem(422, "REASON_REQUIRED", "请填写结果恢复依据")
	}
	job, err := a.Job(ctx, id, "", true)
	if err != nil {
		return err
	}
	if job.StateVersion != expected {
		return versionConflict()
	}
	if job.Status != "UNKNOWN" {
		return problem(409, "INVALID_TRANSITION", "仅不确定结果可以恢复")
	}
	var remoteID string
	if err := a.DB.QueryRowContext(ctx, `SELECT remote_job_id FROM jobs WHERE id=?`, id).Scan(&remoteID); err != nil {
		return err
	}
	if remoteID == "" {
		return problem(409, "LEGACY_RESULT_RECOVERY_REQUIRED", "旧任务结果需要先向供应商核实并导入国内节点")
	}
	remote, err := a.options.Node.Job(ctx, remoteID)
	if err != nil {
		return remoteProblem(err)
	}
	// 国内已完成持久化时直接接纳既有清单，重试下载只用于尚未取得清单的结果。
	if remote.Manifest == nil {
		if err := a.options.Node.JSON(ctx, "POST", "/internal/v1/jobs/"+url.PathEscape(remoteID)+"/recover", map[string]string{"action": "RETRY_DOWNLOAD"}, nil); err != nil {
			return remoteProblem(err)
		}
	}
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE jobs SET status='CHECKING_INPUT',stage='GENERATE',reason='',error_code='',active=1,lease_token=NULL,lease_until=NULL,state_version=state_version+1,updated_at=? WHERE id=? AND state_version=? AND status='UNKNOWN'`, now(), id, expected)
	if err != nil {
		return err
	}
	count, _ := result.RowsAffected()
	if count != 1 {
		return versionConflict()
	}
	if err := recordAction(ctx, tx, actor, "RESULT_RECOVERY", id, expected+1, reason); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	a.wake()
	return nil
}
