package application

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
)

type Attempt struct {
	AttemptNumber     int     `json:"attemptNumber"`
	ProviderRequestID string  `json:"providerRequestId"`
	Verdict           *string `json:"verdict"`
	ErrorCode         *string `json:"errorCode"`
	LatencyMS         int64   `json:"latencyMs"`
	CreatedAt         string  `json:"createdAt"`
}
type Run struct {
	ID              string            `json:"id"`
	JobID           string            `json:"jobId"`
	ArtworkID       *string           `json:"artworkId"`
	CheckKind       string            `json:"checkKind"`
	ExecutionStatus string            `json:"executionStatus"`
	Verdict         *string           `json:"verdict"`
	Reason          string            `json:"reason"`
	Matches         any               `json:"matches"`
	ConfigVersion   int64             `json:"configVersion"`
	KeywordVersion  int64             `json:"keywordVersion"`
	PolicyVersion   string            `json:"policyVersion"`
	Provider        string            `json:"provider"`
	Model           string            `json:"model"`
	TextSnapshot    map[string]string `json:"textSnapshot,omitempty"`
	ImageURL        string            `json:"imageUrl,omitempty"`
	ContentVersion  int64             `json:"contentVersion"`
	TargetVersion   int64             `json:"targetVersion"`
	TriggerKind     string            `json:"triggerKind"`
	TriggerBy       string            `json:"triggerBy"`
	StartedAt       string            `json:"startedAt"`
	Deadline        string            `json:"deadline"`
	Attempts        []Attempt         `json:"attempts"`
}

// Run 只返回经过挑选的审核字段及调用记录，配置快照与凭据保持服务端私有。
func (a *App) Run(ctx context.Context, id string) (Run, error) {
	var value Run
	var raw, matches string
	if strings.HasPrefix(id, "review_") {
		var stage string
		err := a.DB.QueryRowContext(ctx, `SELECT id,job_id,artwork_id,stage,target_version,actor,created_at,execution_status,verdict,reason FROM review_requests WHERE id=?`, id).Scan(&value.ID, &value.JobID, &value.ArtworkID, &stage, &value.TargetVersion, &value.TriggerBy, &value.StartedAt, &value.ExecutionStatus, &value.Verdict, &value.Reason)
		if err != nil {
			return value, problem(404, "NOT_FOUND", "复审记录不存在")
		}
		value.TriggerKind = "REVIEW"
		value.CheckKind = "PROMPT_AI"
		if stage == "OUTPUT" {
			value.CheckKind = "IMAGE_AI"
		}
		value.Attempts = []Attempt{}
		return value, nil
	}
	err := a.DB.QueryRowContext(ctx, `SELECT id,job_id,artwork_id,check_kind,execution_status,verdict,reason,matches_json,config_snapshot,content_version,target_version,trigger_kind,trigger_by,started_at,deadline FROM moderation_runs WHERE id=?`, id).Scan(&value.ID, &value.JobID, &value.ArtworkID, &value.CheckKind, &value.ExecutionStatus, &value.Verdict, &value.Reason, &matches, &raw, &value.ContentVersion, &value.TargetVersion, &value.TriggerKind, &value.TriggerBy, &value.StartedAt, &value.Deadline)
	if err != nil {
		return value, problem(404, "NOT_FOUND", "审核记录不存在")
	}
	var cfg ModerationConfig
	json.Unmarshal([]byte(raw), &cfg)
	value.ConfigVersion = cfg.ConfigVersion
	value.KeywordVersion = cfg.KeywordVersion
	value.PolicyVersion = cfg.PolicyVersion
	value.Provider = cfg.Provider
	value.Model = cfg.Model
	if value.ArtworkID != nil {
		value.ImageURL = "/api/admin/artworks/" + *value.ArtworkID + "/image?variant=thumbnail"
	} else {
		var nickname, prompt, finalPrompt string
		if err := a.DB.QueryRowContext(ctx, `SELECT nickname,prompt,final_prompt FROM jobs WHERE id=?`, value.JobID).Scan(&nickname, &prompt, &finalPrompt); err != nil {
			return value, err
		}
		value.TextSnapshot = map[string]string{"nickname": nickname, "prompt": prompt, "finalPrompt": finalPrompt}
	}
	json.Unmarshal([]byte(matches), &value.Matches)
	rows, err := a.DB.QueryContext(ctx, `SELECT attempt_number,provider_request_id,verdict,error_code,latency_ms,created_at FROM moderation_attempts WHERE run_id=? ORDER BY attempt_number`, id)
	if err != nil {
		return value, err
	}
	defer rows.Close()
	value.Attempts = []Attempt{}
	for rows.Next() {
		var item Attempt
		if err := rows.Scan(&item.AttemptNumber, &item.ProviderRequestID, &item.Verdict, &item.ErrorCode, &item.LatencyMS, &item.CreatedAt); err != nil {
			return value, err
		}
		value.Attempts = append(value.Attempts, item)
	}
	return value, rows.Err()
}

func (a *App) Runs(ctx context.Context, activityID, kind, verdict, cursor string) ([]Run, string, error) {
	rows, err := a.DB.QueryContext(ctx, `SELECT r.id FROM moderation_runs r JOIN jobs j ON j.id=r.job_id WHERE (?='' OR j.activity_id=?) AND (?='' OR r.check_kind=?) AND (?='' OR r.verdict=? OR r.execution_status=?) AND (?='' OR r.id<?) ORDER BY r.id DESC LIMIT 51`, activityID, activityID, kind, kind, verdict, verdict, verdict, cursor, cursor)
	if err != nil {
		return nil, "", err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, "", err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(ids) > 50 {
		ids = ids[:50]
		next = ids[49]
	}
	items := []Run{}
	for _, id := range ids {
		item, err := a.Run(ctx, id)
		if err != nil {
			return nil, "", err
		}
		items = append(items, item)
	}
	return items, next, nil
}

type ReviewInput struct {
	Stage           string `json:"stage"`
	TargetID        string `json:"targetId"`
	ExpectedVersion int64  `json:"expectedVersion"`
	Reason          string `json:"reason"`
}

// Review 启动新的自动检查，普通开关关闭时仍实际执行曾阻断的检查或图片复审。
func (a *App) Review(ctx context.Context, input ReviewInput, key, actor string) (string, error) {
	if key == "" || len(key) > 128 {
		return "", problem(422, "IDEMPOTENCY_REQUIRED", "复审需要幂等键")
	}
	gen, mod, keys, err := a.activeConfigs(ctx)
	if err != nil {
		return "", err
	}
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	scope := "review:" + input.Stage + ":" + input.TargetID
	hash := digest(encode(input))
	var resultID, oldHash string
	err = tx.QueryRowContext(ctx, `SELECT result_id,request_hash FROM operation_keys WHERE scope=? AND key=?`, scope, key).Scan(&resultID, &oldHash)
	if err == nil {
		if hash != oldHash {
			return "", problem(409, "IDEMPOTENCY_CONFLICT", "复审幂等键对应的内容已变化")
		}
		return resultID, tx.Commit()
	}
	if err != sql.ErrNoRows {
		return "", err
	}
	var job Job
	var artworkID any
	var targetVersion int64
	if input.Stage == "OUTPUT" {
		art, err := scanArtwork(tx.QueryRowContext(ctx, `SELECT `+artworkColumns+` FROM artworks WHERE id=?`, input.TargetID))
		if err != nil {
			return "", problem(404, "NOT_FOUND", "作品不存在")
		}
		if art.StateVersion != input.ExpectedVersion {
			return "", versionConflict()
		}
		if art.Status != "DENIED" && art.Status != "ERROR" {
			return "", problem(409, "INVALID_TRANSITION", "仅失败的自动后审记录可以复审")
		}
		job, err = scanJob(tx.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE id=?`, art.JobID))
		if err != nil {
			return "", err
		}
		mod.Postcheck.AIEnabled = true
		artworkID = art.ID
		targetVersion = art.StateVersion + 1
		if mod.BaseURL == "" || mod.Model == "" || a.decrypt(mod.KeyCipher) == "" {
			return "", problem(409, "MODERATION_NOT_CONFIGURED", "图片复审需要配置可用的视觉审核服务")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE artworks SET status='PENDING',current_run_id=NULL,state_version=state_version+1,updated_at=? WHERE id=? AND state_version=?`, now(), art.ID, art.StateVersion); err != nil {
			return "", err
		}
	} else if input.Stage == "INPUT" {
		job, err = scanJob(tx.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE id=?`, input.TargetID))
		if err != nil {
			return "", problem(404, "NOT_FOUND", "任务不存在")
		}
		if job.StateVersion != input.ExpectedVersion {
			return "", versionConflict()
		}
		if job.Status != "DENIED" && job.Status != "ERROR" {
			return "", problem(409, "INVALID_TRANSITION", "仅失败的前审记录可以复审")
		}
		var images int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM artworks WHERE job_id=?`, job.ID).Scan(&images); err != nil {
			return "", err
		}
		if images > 0 {
			return "", problem(409, "IMAGE_ALREADY_GENERATED", "已有图片请使用输出复审")
		}
		var kind string
		if err := tx.QueryRowContext(ctx, `SELECT check_kind FROM moderation_runs WHERE job_id=? AND (verdict='DENIED' OR execution_status='ERROR') ORDER BY started_at DESC LIMIT 1`, job.ID).Scan(&kind); err != nil {
			return "", problem(409, "NO_REVIEWABLE_CHECK", "该记录没有可复审的前审检查")
		}
		if kind == "KEYWORD" {
			mod.Precheck.KeywordEnabled = true
		}
		if kind == "PROMPT_AI" {
			mod.Precheck.AIEnabled = true
		}
		if mod.Precheck.AIEnabled && (mod.BaseURL == "" || mod.Model == "" || a.decrypt(mod.KeyCipher) == "") {
			return "", problem(409, "MODERATION_NOT_CONFIGURED", "输入复审需要配置审核服务")
		}
		targetVersion = job.StateVersion + 1
	} else {
		return "", problem(422, "INVALID_STAGE", "请选择INPUT或OUTPUT复审")
	}
	var active, queued int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE session_hash=? AND active=1`, job.SessionHash).Scan(&active); err != nil {
		return "", err
	}
	if active > 0 {
		return "", problem(429, "SESSION_BUSY", "该参与者仍有未结束的创作")
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE active=1 AND status<>'UNKNOWN' AND (lease_until IS NULL OR lease_until<?)`, now()).Scan(&queued); err != nil {
		return "", err
	}
	if queued >= gen.QueueLimit {
		return "", problem(429, "QUEUE_FULL", "当前复审队列已满")
	}
	stage := "KEYWORD"
	status := "CHECKING_INPUT"
	if input.Stage == "OUTPUT" {
		stage = "IMAGE_AI"
		status = "SUCCEEDED"
	}
	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET active=1,status=?,stage=?,reason='',error_code='',review_snapshot=?,review_keywords=?,review_actor=?,state_version=state_version+1,lease_token=NULL,lease_until=NULL,updated_at=? WHERE id=? AND state_version=?`, status, stage, encode(mod), encode(keys), actor, now(), job.ID, job.StateVersion); err != nil {
		return "", err
	}
	resultID = newID("review")
	if _, err := tx.ExecContext(ctx, `INSERT INTO review_requests(id,job_id,artwork_id,stage,target_version,actor,created_at)VALUES(?,?,?,?,?,?,?)`, resultID, job.ID, artworkID, input.Stage, targetVersion, actor, now()); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET current_review_id=? WHERE id=?`, resultID, job.ID); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO operation_keys(scope,key,request_hash,result_id)VALUES(?,?,?,?)`, scope, key, hash, resultID); err != nil {
		return "", err
	}
	if err := recordAction(ctx, tx, actor, "REVIEW", input.TargetID, targetVersion, input.Reason); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	a.wake()
	return resultID, nil
}

// ResolveUnknown 仅在管理员已向供应商核实未产生结果后释放会话占位。
func (a *App) ResolveUnknown(ctx context.Context, id, reason string, expected int64, actor string) error {
	if strings.TrimSpace(reason) == "" {
		return problem(422, "REASON_REQUIRED", "请记录供应商核实依据")
	}
	if a.options.Node != nil {
		job, err := a.Job(ctx, id, "", true)
		if err != nil {
			return err
		}
		if job.StateVersion != expected {
			return versionConflict()
		}
		if job.Status != "UNKNOWN" {
			return problem(409, "INVALID_TRANSITION", "仅不确定任务可以核实")
		}
		var remoteID string
		if err := a.DB.QueryRowContext(ctx, `SELECT remote_job_id FROM jobs WHERE id=?`, id).Scan(&remoteID); err != nil {
			return err
		}
		if remoteID != "" {
			if err := a.options.Node.JSON(ctx, "POST", "/internal/v1/jobs/"+remoteID+"/recover", map[string]string{"action": "CONFIRM_FAILED"}, nil); err != nil {
				return remoteProblem(err)
			}
		}
	}
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE jobs SET status='ERROR',stage='DONE',active=0,reason='绘图结果已核实失败，可重新提交',error_code='CONFIRMED_FAILED',state_version=state_version+1,updated_at=? WHERE id=? AND status='UNKNOWN' AND state_version=?`, now(), id, expected)
	if err != nil {
		return err
	}
	count, _ := result.RowsAffected()
	if count != 1 {
		return versionConflict()
	}
	if err := recordAction(ctx, tx, actor, "UNKNOWN_CONFIRMED_FAILED", id, expected+1, reason); err != nil {
		return err
	}
	if err := releaseGenerationQuota(ctx, tx, id); err != nil {
		return err
	}
	return tx.Commit()
}
