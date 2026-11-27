package application

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"ai-gallery/backend/internal/ai"
	"ai-gallery/backend/internal/captcha"
)

type GenerationInput struct {
	ActivityID string         `json:"activityId"`
	Nickname   string         `json:"nickname"`
	Prompt     string         `json:"prompt"`
	StyleID    string         `json:"styleId"`
	Captcha    *captcha.Proof `json:"captcha,omitempty"`
}

// Submit 在一个事务内完成幂等、活动、会话占位与队列容量检查。
func (a *App) Submit(ctx context.Context, session Session, key string, input GenerationInput, clientIPs ...string) (string, error) {
	a.mu.Lock()
	closing := a.closing
	a.mu.Unlock()
	if closing {
		return "", problem(503, "SHUTTING_DOWN", "服务正在退出，请稍后重试")
	}
	input.Nickname = strings.TrimSpace(input.Nickname)
	input.Prompt = strings.TrimSpace(input.Prompt)
	if key == "" || len(key) > 128 || input.Nickname == "" || utf8.RuneCountInString(input.Nickname) > 8 || input.Prompt == "" || utf8.RuneCountInString(input.Prompt) > 2000 || !validText(input.Nickname, false) || !validText(input.Prompt, true) {
		return "", problem(422, "INVALID_INPUT", "请填写8字以内的署名、2000字以内的提示词并提供幂等键")
	}
	// 验证票据属于本次请求凭证，业务摘要只包含原有创作字段。
	requestHash := generationRequestHash(input)
	release, err := a.lockSubmission(ctx, session.Hash)
	if err != nil {
		return "", err
	}
	defer release()
	var priorID, priorHash string
	err = a.DB.QueryRowContext(ctx, `SELECT id,request_hash FROM jobs WHERE session_hash=? AND idempotency_key=?`, session.Hash, key).Scan(&priorID, &priorHash)
	if err == nil {
		if priorHash != requestHash {
			return "", problem(409, "IDEMPOTENCY_CONFLICT", "相同幂等键对应的提交内容已变化")
		}
		return priorID, nil
	}
	if err != sql.ErrNoRows {
		return "", err
	}
	a.captchaMu.RLock()
	service := a.options.Captcha
	snapshot := service.Config()
	a.captchaMu.RUnlock()
	var verification CaptchaRecord
	if snapshot.Enabled {
		if err := a.preflightCaptchaSubmission(ctx, session, input); err != nil {
			return "", err
		}
		clientIP, requestID := "", ""
		if len(clientIPs) > 0 {
			clientIP = clientIPs[0]
		}
		if len(clientIPs) > 1 {
			requestID = clientIPs[1]
		}
		verification, err = a.verifyCaptcha(ctx, service, input.Captcha, clientIP, input.ActivityID, "SUBMIT", requestID)
		if err != nil {
			return "", err
		}
	}
	// 配置读锁覆盖受理事务，配置保存的写锁使验证与受理使用同一完整版本。
	a.captchaMu.RLock()
	defer a.captchaMu.RUnlock()
	if a.options.Captcha.Config().ConfigVersion != snapshot.ConfigVersion {
		return "", captchaVersionProblem()
	}
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var currentCaptchaVersion int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT version FROM captcha_settings WHERE id=1),0)`).Scan(&currentCaptchaVersion); err != nil {
		return "", err
	}
	if currentCaptchaVersion != snapshot.ConfigVersion {
		return "", captchaVersionProblem()
	}
	var existing, oldHash string
	err = tx.QueryRowContext(ctx, `SELECT id,request_hash FROM jobs WHERE session_hash=? AND idempotency_key=?`, session.Hash, key).Scan(&existing, &oldHash)
	if err == nil {
		if oldHash != requestHash {
			return "", problem(409, "IDEMPOTENCY_CONFLICT", "相同幂等键对应的提交内容已变化")
		}
		return existing, tx.Commit()
	}
	if err != sql.ErrNoRows {
		return "", err
	}
	var status string
	var visible bool
	if err := tx.QueryRowContext(ctx, `SELECT status,public_visible FROM activities WHERE id=?`, input.ActivityID).Scan(&status, &visible); err != nil || status != "OPEN" || !visible {
		return "", problem(409, "ACTIVITY_CLOSED", "本场活动暂未开放创作")
	}
	var active int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE session_hash=? AND active=1`, session.Hash).Scan(&active); err != nil {
		return "", err
	}
	if active > 0 {
		return "", problem(429, "SESSION_BUSY", "当前创作仍在处理中，请先等待结果")
	}
	var genRaw, modRaw, keyRaw string
	var genID, modID, keyID int64
	if err := tx.QueryRowContext(ctx, `SELECT g.document,m.document,k.document,g.id,m.id,k.id FROM app_state s JOIN config_versions g ON g.id=s.generation_version JOIN config_versions m ON m.id=s.moderation_version JOIN config_versions k ON k.id=s.keyword_version WHERE s.id=1`).Scan(&genRaw, &modRaw, &keyRaw, &genID, &modID, &keyID); err != nil {
		return "", err
	}
	var gen GenerationConfig
	var mod ModerationConfig
	var keys KeywordConfig
	json.Unmarshal([]byte(genRaw), &gen)
	json.Unmarshal([]byte(modRaw), &mod)
	json.Unmarshal([]byte(keyRaw), &keys)
	gen.ConfigVersion = genID
	gen.Provider = ai.NormalizeGenerationProvider(gen.Provider)
	mod.ConfigVersion = modID
	mod.KeywordVersion = keyID
	keys.Version = keyID
	var queued int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE active=1 AND status<>'UNKNOWN' AND (lease_until IS NULL OR lease_until<?)`, now()).Scan(&queued); err != nil {
		return "", err
	}
	if queued >= gen.QueueLimit {
		return "", problem(429, "QUEUE_FULL", "当前排队人数较多，请稍后再试")
	}
	style, err := scanStyle(tx.QueryRowContext(ctx, `SELECT `+styleColumns+` FROM styles WHERE id=? AND activity_id=? AND enabled=1`, input.StyleID, input.ActivityID))
	if err != nil {
		return "", problem(422, "INVALID_STYLE", "请选择本场活动可用的画风")
	}
	quotaReason, quotaNotice := "", ""
	if gen.Source != "FALLBACK" {
		quota, err := readActivityQuota(ctx, tx, input.ActivityID)
		if err != nil {
			return "", err
		}
		quotaReason, quotaNotice = quotaFallback(quota)
		if quotaReason != "" {
			gen.Source = "FALLBACK"
		}
	}
	if gen.Source == "AI" {
		if gen.ImageSizes == nil {
			gen.ImageSizes = map[string]string{"1:1": "1024x1024"}
		}
		gen.ImageSize = gen.ImageSizes[style.AspectRatio]
		if gen.ImageSize == "" {
			return "", problem(422, "UNSUPPORTED_ASPECT_RATIO", "当前绘图配置尚未验证该画风的图片比例")
		}
	}
	final := strings.ReplaceAll(style.PromptTemplate, "{{prompt}}", input.Prompt)
	if !strings.Contains(style.PromptTemplate, "{{prompt}}") {
		final = style.PromptTemplate + "\n" + input.Prompt
	}
	final += "\n图片宽高比：" + style.AspectRatio
	if gen.Source == "AI" {
		if err := ai.ValidateGenerationPrompt(ai.Config{Provider: gen.Provider}, final); err != nil {
			if classified, ok := err.(*ai.CallError); ok && classified.Code == "GENERATION_PROMPT_TOO_LONG" {
				return "", problem(422, classified.Code, "当前绘图服务要求提示词与画风合计不超过800个字符，请缩短描述或联系管理员调整画风")
			}
			return "", problem(422, "INVALID_INPUT", "最终绘图提示词超出服务范围，请调整描述或画风")
		}
	}
	id := newID("job")
	timestamp := now()
	_, err = tx.ExecContext(ctx, `INSERT INTO jobs(id,activity_id,session_hash,idempotency_key,request_hash,nickname,prompt,style_id,final_prompt,status,stage,moderation_snapshot,generation_snapshot,keywords_snapshot,created_at,updated_at)VALUES(?,?,?,?,?,?,?,?,?,'QUEUED','KEYWORD',?,?,?,?,?)`, id, input.ActivityID, session.Hash, key, requestHash, input.Nickname, input.Prompt, input.StyleID, final, encode(mod), encode(gen), encode(keys), timestamp, timestamp)
	if err != nil {
		return "", err
	}
	if gen.Source != "FALLBACK" {
		if err := reserveGenerationQuota(ctx, tx, id, input.ActivityID); err != nil {
			return "", err
		}
	} else if quotaReason != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE jobs SET quota_fallback=?,quota_notice=? WHERE id=?`, quotaReason, quotaNotice, id); err != nil {
			return "", err
		}
	}
	if verification.ID != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE captcha_records SET job_id=?,accepted=1 WHERE id=? AND result='PASSED'`, id, verification.ID); err != nil {
			return "", err
		}
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	a.wake()
	a.logger.Info("任务提交成功", "jobId", id, "activityId", input.ActivityID, "source", gen.Source)
	if quotaReason != "" {
		a.logger.Warn("生图配额回退图库", "jobId", id, "activityId", input.ActivityID, "errorCode", quotaReason)
	}
	return id, nil
}

const jobColumns = `id,activity_id,nickname,prompt,style_id,status,stage,reason,error_code,created_at,state_version,session_hash,final_prompt,COALESCE(review_snapshot,moderation_snapshot),generation_snapshot,COALESCE(review_keywords,keywords_snapshot),COALESCE(lease_token,''),quota_fallback,quota_notice`

func scanJob(row scanner) (Job, error) {
	var value Job
	err := row.Scan(&value.ID, &value.ActivityID, &value.Nickname, &value.Prompt, &value.StyleID, &value.Status, &value.Stage, &value.Reason, &value.ErrorCode, &value.CreatedAt, &value.StateVersion, &value.SessionHash, &value.FinalPrompt, &value.ModerationSnapshot, &value.GenerationSnapshot, &value.KeywordsSnapshot, &value.LeaseToken, &value.QuotaFallback, &value.Notice)
	value.JobID = value.ID
	return value, err
}

// Job 返回任务所有者可见的处理状态，私有作品图片保持不可见。
func (a *App) Job(ctx context.Context, id, sessionHash string, admin bool) (Job, error) {
	query := `SELECT ` + jobColumns + ` FROM jobs WHERE id=?`
	args := []any{id}
	if !admin {
		query += ` AND session_hash=?`
		args = append(args, sessionHash)
	}
	value, err := scanJob(a.DB.QueryRowContext(ctx, query, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return value, problem(404, "NOT_FOUND", "任务不存在")
	}
	if err != nil {
		return value, err
	}
	if value.Status == "QUEUED" {
		a.DB.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE status='QUEUED' AND active=1 AND created_at<=?`, value.CreatedAt).Scan(&value.QueuePosition)
	}
	if value.Status == "UNKNOWN" {
		a.DB.QueryRowContext(ctx, `SELECT upstream_result_url<>'' FROM jobs WHERE id=?`, id).Scan(&value.CanRecover)
		if a.options.Node != nil {
			a.DB.QueryRowContext(ctx, `SELECT remote_can_recover FROM jobs WHERE id=?`, id).Scan(&value.CanRecover)
		}
	}
	art, err := a.artworkByJob(ctx, id)
	if err == nil {
		value.ArtworkStatus = art.Status
		value.DisplayMode = art.DisplayMode
		if art.Status == "WITHDRAWN" {
			// 撤展原因仅随授权任务返回，并与当前作品状态版本对应。
			err := a.DB.QueryRowContext(ctx, `SELECT reason FROM admin_actions WHERE action='WITHDRAW' AND target_id=? AND target_version=? ORDER BY id DESC LIMIT 1`, art.ID, art.StateVersion).Scan(&value.WithdrawalReason)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return Job{}, err
			}
		}
		if admin || art.Status == "APPROVED" {
			if admin || a.activityPublic(ctx, art.ActivityID) {
				if admin {
					art.ImageURL = "/api/admin/artworks/" + art.ID + "/image"
					art.ThumbnailURL = art.ImageURL + "?variant=thumbnail"
					art.OriginalURL = art.ImageURL + "?variant=original&download=1"
				}
				value.Artwork = &art
			}
		}
		if !admin && (art.Status == "DENIED" || art.Status == "ERROR") {
			value.Status = art.Status
		}
	}
	return value, nil
}

func (a *App) Jobs(ctx context.Context, activityID, status, cursor, sessionHash string, admin bool) ([]Job, string, error) {
	query := `SELECT ` + jobColumns + ` FROM jobs WHERE (?='' OR activity_id=?) AND (?='' OR status=?) AND (?='' OR id<?)`
	args := []any{activityID, activityID, status, status, cursor, cursor}
	if !admin {
		query += ` AND session_hash=?`
		args = append(args, sessionHash)
	}
	query += ` ORDER BY id DESC LIMIT 51`
	rows, err := a.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, "", err
	}
	items := []Job{}
	for rows.Next() {
		item, err := scanJob(rows)
		if err != nil {
			rows.Close()
			return nil, "", err
		}
		items = append(items, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(items) > 50 {
		items = items[:50]
		next = items[49].ID
	}
	for i := range items {
		item, err := a.Job(ctx, items[i].ID, sessionHash, admin)
		if err != nil {
			return nil, "", err
		}
		items[i] = item
	}
	return items, next, nil
}

func (a *App) wake() {
	select {
	case a.notify <- struct{}{}:
	default:
	}
}

// Start 恢复持久化阶段，再运行有界工作池；生成受理状态不明的任务保持UNKNOWN。
func (a *App) Start(parent context.Context) error {
	a.ctx, a.cancel = context.WithCancel(parent)
	// 终止失败可能先于进程退出落库；启动时释放其尚未收尾的确定失败预占。
	if _, err := a.DB.ExecContext(parent, `UPDATE generation_quota_jobs SET state='RELEASED' WHERE state='RESERVED' AND job_id IN (SELECT id FROM jobs WHERE active=0 AND status IN ('ERROR','DENIED'))`); err != nil {
		return err
	}
	if _, err := a.DB.ExecContext(parent, `UPDATE jobs SET status='UNKNOWN',error_code='GENERATION_INTERRUPTED',reason='绘图服务的受理结果待核实，请联系现场管理员',lease_token=NULL,lease_until=NULL,state_version=state_version+1,updated_at=? WHERE status='GENERATING' AND remote_job_id='' AND id NOT IN (SELECT job_id FROM artworks)`, now()); err != nil {
		return err
	}
	if _, err := a.DB.ExecContext(parent, `UPDATE jobs SET lease_token=NULL,lease_until=NULL WHERE active=1`); err != nil {
		return err
	}
	if _, err := a.DB.ExecContext(parent, `UPDATE moderation_attempts SET error_code='INTERRUPTED' WHERE error_code='CALL_IN_PROGRESS'`); err != nil {
		return err
	}
	for i := 0; i < 32; i++ {
		a.wg.Add(1)
		go a.worker()
	}
	a.logger.Info("任务恢复完成")
	return nil
}

// Close 停止领取工作，取消供应商调用并等待持久化收尾。
func (a *App) Close() {
	a.BeginShutdown()
	a.wg.Wait()
	a.mu.Lock()
	for channel := range a.subscribers {
		close(channel)
		delete(a.subscribers, channel)
	}
	a.mu.Unlock()
	a.logs.CloseFiles()
}

// BeginShutdown 先关闭任务受理边界，已有数据库任务在下一生命周期恢复。
func (a *App) BeginShutdown() {
	a.mu.Lock()
	a.closing = true
	a.mu.Unlock()
	if a.cancel != nil {
		a.cancel()
	}
}

func (a *App) worker() {
	defer a.wg.Done()
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-a.ctx.Done():
			return
		case <-a.notify:
		case <-ticker.C:
		}
		if a.ctx.Err() != nil {
			return
		}
		job, err := a.claim(a.ctx)
		if err != nil {
			if !errors.Is(err, sql.ErrNoRows) && a.ctx.Err() == nil {
				a.logFailure("任务领取失败", err, ai.Config{})
			}
			continue
		}
		a.processSafely(job)
	}
}
func (a *App) claim(ctx context.Context) (Job, error) {
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, err
	}
	defer tx.Rollback()
	// 过期的绘图租约意味着上游可能已受理，领取器先隔离再处理其他阶段。
	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET status='UNKNOWN',error_code='GENERATION_LEASE_EXPIRED',reason='绘图服务的受理结果待核实，请联系现场管理员',lease_token=NULL,lease_until=NULL,state_version=state_version+1,updated_at=? WHERE active=1 AND status='GENERATING' AND remote_job_id='' AND (lease_until IS NULL OR lease_until<?) AND id NOT IN (SELECT job_id FROM artworks)`, now(), now()); err != nil {
		return Job{}, err
	}
	var raw string
	var busy int
	if err := tx.QueryRowContext(ctx, `SELECT c.document FROM config_versions c JOIN app_state s ON s.generation_version=c.id WHERE s.id=1`).Scan(&raw); err != nil {
		return Job{}, err
	}
	var gen GenerationConfig
	json.Unmarshal([]byte(raw), &gen)
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE lease_until>?`, now()).Scan(&busy); err != nil {
		return Job{}, err
	}
	if busy >= gen.Concurrency {
		if err := tx.Commit(); err != nil {
			return Job{}, err
		}
		return Job{}, sql.ErrNoRows
	}
	job, err := scanJob(tx.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE active=1 AND status NOT IN ('UNKNOWN','ERROR','DENIED') AND stage<>'DONE' AND (lease_until IS NULL OR lease_until<?) ORDER BY created_at,id LIMIT 1`, now()))
	if errors.Is(err, sql.ErrNoRows) {
		// 即使没有其他工作可领，也提交本轮对过期绘图租约的隔离结果。
		if err := tx.Commit(); err != nil {
			return Job{}, err
		}
		return Job{}, sql.ErrNoRows
	}
	if err != nil {
		return job, err
	}
	job.LeaseToken = newID("lease")
	_, err = tx.ExecContext(ctx, `UPDATE jobs SET lease_token=?,lease_until=? WHERE id=?`, job.LeaseToken, time.Now().Add(6*time.Minute).UTC().Format(time.RFC3339Nano), job.ID)
	if err != nil {
		return job, err
	}
	return job, tx.Commit()
}
func (a *App) processSafely(job Job) {
	started := time.Now()
	a.logger.Info("任务开始处理", "jobId", job.ID, "activityId", job.ActivityID, "stage", job.Stage)
	// 续租覆盖前审、生成和后审的总时长，进程失联后租约才会过期。
	leaseDone := make(chan struct{})
	defer close(leaseDone)
	go func() {
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-leaseDone:
				return
			case <-a.ctx.Done():
				return
			case <-ticker.C:
				a.DB.ExecContext(a.ctx, `UPDATE jobs SET lease_until=? WHERE id=? AND lease_token=?`, time.Now().Add(6*time.Minute).UTC().Format(time.RFC3339Nano), job.ID, job.LeaseToken)
			}
		}
	}()
	defer func() {
		if recover() != nil {
			a.logger.Error("任务处理异常", "jobId", job.ID, "errorCode", "WORKER_PANIC")
			a.failJob(context.Background(), job, "ERROR", "WORKER_PANIC", "创作处理失败，请稍后重试")
		}
		a.DB.ExecContext(context.Background(), `UPDATE jobs SET lease_token=NULL,lease_until=NULL WHERE id=? AND lease_token=?`, job.ID, job.LeaseToken)
		a.logger.Info("任务处理结束", "jobId", job.ID, "durationMs", time.Since(started).Milliseconds())
	}()
	if err := a.process(job); err != nil && a.ctx.Err() == nil && !errors.Is(err, errLeaseLost) {
		a.logFailure("任务阶段失败", err, ai.Config{APIKeys: []string{job.Prompt, job.FinalPrompt, job.Nickname}}, "jobId", job.ID, "stage", job.Stage)
		a.failJob(context.Background(), job, "ERROR", "PROCESSING_ERROR", "创作处理失败，请稍后重试")
	}
}
func (a *App) failJob(ctx context.Context, job Job, status, code, reason string) error {
	active := 0
	if status == "UNKNOWN" {
		active = 1
	}
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if status == "ERROR" && (code == "PROCESSING_ERROR" || code == "WORKER_PANIC") {
		var current string
		if err := tx.QueryRowContext(ctx, `SELECT status FROM jobs WHERE id=? AND lease_token=?`, job.ID, job.LeaseToken).Scan(&current); err != nil {
			return err
		}
		if current == "GENERATING" || current == "UNKNOWN" {
			status, code, reason, active = "UNKNOWN", "GENERATION_RESULT_UNKNOWN", "绘图服务的受理结果待核实，请联系现场管理员", 1
		}
	}
	result, err := tx.ExecContext(ctx, `UPDATE jobs SET status=?,stage=CASE WHEN ?='UNKNOWN' THEN stage ELSE 'DONE' END,error_code=?,reason=?,active=?,updated_at=?,state_version=state_version+1 WHERE id=? AND lease_token=?`, status, status, code, reason, active, now(), job.ID, job.LeaseToken)
	if err != nil {
		return err
	}
	count, _ := result.RowsAffected()
	if count != 1 {
		return errLeaseLost
	}
	if status != "UNKNOWN" {
		if err := releaseGenerationQuota(ctx, tx, job.ID); err != nil {
			return err
		}
	}
	if status == "ERROR" {
		if _, err := tx.ExecContext(ctx, `UPDATE artworks SET status='ERROR',state_version=state_version+1,updated_at=? WHERE job_id=? AND status='PENDING'`, now(), job.ID); err != nil {
			return err
		}
	}
	if status != "UNKNOWN" {
		executionStatus := "SUCCEEDED"
		var verdict any = status
		if status == "ERROR" {
			executionStatus = "ERROR"
			verdict = nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE review_requests SET execution_status=?,verdict=?,reason=?,completed_at=? WHERE id=(SELECT current_review_id FROM jobs WHERE id=?) AND execution_status='RUNNING'`, executionStatus, verdict, reason, now(), job.ID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if status == "DENIED" {
		a.logger.Warn("任务阶段失败", "jobId", job.ID, "stage", job.Stage, "status", status, "errorCode", code)
	} else {
		a.logger.Error("任务阶段失败", "jobId", job.ID, "stage", job.Stage, "status", status, "errorCode", code, "details", reason)
	}
	return nil
}
func validText(value string, multiline bool) bool {
	for _, r := range value {
		if unicode.IsControl(r) && !(multiline && (r == '\n' || r == '\t')) {
			return false
		}
	}
	return true
}
func (a *App) advance(ctx context.Context, job *Job, status, stage string) error {
	result, err := a.DB.ExecContext(ctx, `UPDATE jobs SET status=?,stage=?,updated_at=?,state_version=state_version+1 WHERE id=? AND lease_token=? AND state_version=?`, status, stage, now(), job.ID, job.LeaseToken, job.StateVersion)
	if err != nil {
		return err
	}
	n, _ := result.RowsAffected()
	if n != 1 {
		return errLeaseLost
	}
	job.StateVersion++
	job.Status = status
	job.Stage = stage
	a.logger.Info("任务阶段推进", "jobId", job.ID, "stage", stage, "status", status)
	return nil
}
