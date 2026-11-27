package application

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"time"

	"ai-gallery/backend/internal/ai"
	"ai-gallery/backend/internal/media"
)

type reviewRun struct {
	ID, Kind, Status, Verdict, Reason, Deadline, NextAttempt string
	Attempts                                                 int
	TargetVersion                                            int64
	Owner                                                    Job
	ArtworkID                                                string
}

var errLeaseLost = errors.New("execution lease changed")

func (a *App) process(job Job) error {
	var mod ModerationConfig
	var gen GenerationConfig
	var keys KeywordConfig
	if err := decodeDocument(job.ModerationSnapshot, &mod); err != nil {
		return err
	}
	if err := decodeDocument(job.GenerationSnapshot, &gen); err != nil {
		return err
	}
	if err := decodeDocument(job.KeywordsSnapshot, &keys); err != nil {
		return err
	}
	if job.Stage == "KEYWORD" {
		if job.Status == "QUEUED" {
			if err := a.advance(a.ctx, &job, "CHECKING_INPUT", "KEYWORD"); err != nil {
				return err
			}
		}
		outcome, err := a.check(a.ctx, job, mod, keys, "KEYWORD", mod.Precheck.KeywordEnabled, nil)
		if err != nil {
			return err
		}
		if outcome != "PASS" && outcome != "SKIPPED" {
			return a.inputStopped(job, outcome, "KEYWORD")
		}
		if err := a.advance(a.ctx, &job, "CHECKING_INPUT", "PROMPT_AI"); err != nil {
			return err
		}
	}
	if job.Stage == "PROMPT_AI" {
		outcome, err := a.check(a.ctx, job, mod, keys, "PROMPT_AI", mod.Precheck.AIEnabled, nil)
		if err != nil {
			return err
		}
		if outcome != "PASS" && outcome != "SKIPPED" {
			return a.inputStopped(job, outcome, "PROMPT_AI")
		}
		if err := a.advance(a.ctx, &job, "CHECKING_INPUT", "GENERATE"); err != nil {
			return err
		}
	}
	if job.Stage == "GENERATE" {
		if err := a.prepareGenerationQuota(a.ctx, &job, &gen); err != nil {
			return err
		}
		started := time.Now()
		a.logger.Info("绘图调用开始", "jobId", job.ID, "source", gen.Source)
		var asset media.Asset
		var err error
		if a.options.Node != nil {
			asset, err = a.remoteGenerate(a.ctx, job, gen, mod)
		} else {
			var data []byte
			data, _, err = a.generate(a.ctx, job, gen)
			if err == nil {
				asset, err = a.Media.Save(a.ctx, data)
				if err != nil {
					a.logFailure("媒体访问失败", err, ai.Config{}, "jobId", job.ID)
				}
			}
		}
		code := ""
		if err != nil {
			code = "GENERATION_FAILED"
			var call *ai.CallError
			if errors.As(err, &call) {
				code = call.Code
			}
		}
		if err != nil {
			cfg := a.generationProvider(gen, job.ID)
			cfg.APIKeys = append(cfg.APIKeys, job.Prompt, job.FinalPrompt, job.Nickname)
			a.logFailure("绘图调用完成", err, cfg, "jobId", job.ID, "source", gen.Source, "durationMs", time.Since(started).Milliseconds(), "errorCode", code)
		} else {
			a.logger.Info("绘图调用完成", "jobId", job.ID, "source", gen.Source, "durationMs", time.Since(started).Milliseconds())
			a.logger.Info("媒体已存储", "jobId", job.ID, "assetId", asset.ID)
		}
		source := "AI"
		if gen.Source == "FALLBACK" {
			source = "FALLBACK"
		}
		if a.ctx.Err() != nil {
			return a.ctx.Err()
		}
		if err != nil {
			status := "ERROR"
			code := "GENERATION_FAILED"
			reason := "绘图服务暂时不可用，请稍后重试"
			if gen.Source == "FALLBACK" {
				code = "LOCAL_POOL_UNAVAILABLE"
				reason = "本地图库暂无可用素材，请联系管理员补充"
			}
			var call *ai.CallError
			if errors.As(err, &call) {
				code = call.Code
				if call.Unknown {
					status = "UNKNOWN"
					reason = "绘图服务的受理结果待核实，请联系现场管理员"
				}
				a.DB.ExecContext(a.ctx, `UPDATE jobs SET upstream_request_id=?,upstream_task_id=?,upstream_result_url=? WHERE id=? AND lease_token=? AND state_version=?`, call.ProviderRequestID, call.TaskID, call.ResultURL, job.ID, job.LeaseToken, job.StateVersion)
			}
			return a.failJob(a.ctx, job, status, code, reason)
		}
		tx, err := a.DB.BeginTx(a.ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		var lease string
		var version int64
		if err := tx.QueryRowContext(a.ctx, `SELECT COALESCE(lease_token,''),state_version FROM jobs WHERE id=?`, job.ID).Scan(&lease, &version); err != nil {
			return err
		}
		if lease != job.LeaseToken || version != job.StateVersion {
			return nil
		}
		id := newID("art")
		title := []rune(job.Prompt)
		if len(title) > 20 {
			title = title[:20]
		}
		timestamp := now()
		_, err = tx.ExecContext(a.ctx, `INSERT INTO artworks(id,job_id,activity_id,title,nickname,prompt,status,source,asset_json,created_at,updated_at)VALUES(?,?,?,?,?,?,'PENDING',?,?,?,?)`, id, job.ID, job.ActivityID, string(title), job.Nickname, job.Prompt, source, encode(asset), timestamp, timestamp)
		if err != nil {
			return err
		}
		if source == "AI" {
			if err := consumeGenerationQuota(a.ctx, tx, job.ID); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(a.ctx, `UPDATE jobs SET status='SUCCEEDED',stage='IMAGE_AI',state_version=state_version+1,updated_at=? WHERE id=? AND lease_token=? AND state_version=?`, timestamp, job.ID, job.LeaseToken, job.StateVersion)
		if err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		job.StateVersion++
		job.Status = "SUCCEEDED"
		job.Stage = "IMAGE_AI"
	}
	if job.Stage == "IMAGE_AI" {
		art, err := a.artworkByJob(a.ctx, job.ID)
		if err != nil {
			return err
		}
		if art.Status != "PENDING" {
			return a.finishWithoutPublication(a.ctx, job)
		}
		var outcome string
		if a.options.Node != nil {
			outcome, err = a.remoteCheck(a.ctx, job, mod, &art)
		} else {
			outcome, err = a.check(a.ctx, job, mod, keys, "IMAGE_AI", mod.Postcheck.AIEnabled, &art)
		}
		if err != nil {
			return err
		}
		return a.finalize(a.ctx, job, art, outcome)
	}
	return nil
}

func (a *App) inputStopped(job Job, outcome, kind string) error {
	status := "ERROR"
	reason := "审核服务调用失败，请稍后重试"
	code := "MODERATION_ERROR"
	if outcome == "DENIED" {
		status = "DENIED"
		reason = "内容未通过校园活动规则，请调整描述后重试"
		code = "CONTENT_DENIED"
	}
	return a.failJob(a.ctx, job, status, code, reason)
}

func (a *App) ensureRun(ctx context.Context, job Job, mod ModerationConfig, kind string, art *Artwork) (reviewRun, error) {
	target := job.StateVersion
	artID := ""
	if art != nil {
		target = art.StateVersion
		artID = art.ID
	}
	var run reviewRun
	run.Kind = kind
	run.Owner = job
	run.ArtworkID = artID
	err := a.DB.QueryRowContext(ctx, `SELECT id,execution_status,COALESCE(verdict,''),reason,deadline,attempt_count,COALESCE(next_attempt_at,''),target_version FROM moderation_runs WHERE job_id=? AND check_kind=? AND target_version=? ORDER BY started_at DESC LIMIT 1`, job.ID, kind, target).Scan(&run.ID, &run.Status, &run.Verdict, &run.Reason, &run.Deadline, &run.Attempts, &run.NextAttempt, &run.TargetVersion)
	if err == nil {
		return run, nil
	}
	if err != sql.ErrNoRows {
		return run, err
	}
	run.ID = newID("run")
	run.Status = "RUNNING"
	run.TargetVersion = target
	run.Deadline = time.Now().Add(time.Duration(mod.StageTimeoutMS) * time.Millisecond).UTC().Format(time.RFC3339Nano)
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return run, err
	}
	defer tx.Rollback()
	var actor, reviewID sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT review_actor,current_review_id FROM jobs WHERE id=? AND lease_token=? AND state_version=?`, job.ID, job.LeaseToken, job.StateVersion).Scan(&actor, &reviewID); err != nil {
		return run, err
	}
	trigger := "AUTOMATIC"
	by := "SYSTEM"
	if actor.Valid {
		trigger = "REVIEW"
		by = actor.String
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO moderation_runs(id,job_id,artwork_id,check_kind,execution_status,config_snapshot,trigger_kind,trigger_by,review_id,target_version,started_at,deadline)VALUES(?,?,?,?,'RUNNING',?,?,?,?,?,?,?)`, run.ID, job.ID, nullable(artID), kind, encode(mod), trigger, by, reviewID, target, now(), run.Deadline)
	if err != nil {
		return run, err
	}
	if art != nil {
		_, err = tx.ExecContext(ctx, `UPDATE artworks SET current_run_id=? WHERE id=? AND state_version=? AND status='PENDING'`, run.ID, art.ID, art.StateVersion)
		if err != nil {
			return run, err
		}
	}
	return run, tx.Commit()
}
func nullable(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func (a *App) check(ctx context.Context, job Job, mod ModerationConfig, keys KeywordConfig, kind string, enabled bool, art *Artwork) (string, error) {
	run, err := a.ensureRun(ctx, job, mod, kind, art)
	if err != nil {
		return "", err
	}
	if run.Status != "RUNNING" {
		if run.Status == "ERROR" {
			return "ERROR", nil
		}
		return run.Verdict, nil
	}
	if !enabled {
		return "SKIPPED", a.completeRun(ctx, run, "SKIPPED", "检查按任务快照关闭", nil)
	}
	// AI 文本前审和输入复审只审核参与者提示词；绘图模板保留在生成快照中。
	text := job.Prompt
	if kind == "KEYWORD" {
		matched, matches := ai.CheckKeywordList(job.Nickname+"\n"+job.Prompt+"\n"+job.FinalPrompt, keys.Terms)
		verdict := "PASS"
		reason := "关键词检查通过"
		if matched {
			verdict = "DENIED"
			reason = "命中明确词条"
		}
		return verdict, a.completeRun(ctx, run, verdict, reason, matches)
	}
	deadline, err := time.Parse(time.RFC3339Nano, run.Deadline)
	if err != nil {
		return "", err
	}
	stageCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	var imageBytes []byte
	if art != nil {
		path, err := a.Media.Path(art.Asset.DisplayPath)
		if err != nil {
			return "", err
		}
		imageBytes, err = os.ReadFile(path)
		if err != nil {
			return "", err
		}
		text = ""
	}
	for run.Attempts <= mod.MaxRetries {
		if stageCtx.Err() != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "ERROR", a.completeRun(ctx, run, "ERROR", "审核阶段时限已耗尽", nil)
		}
		if run.NextAttempt != "" {
			next, _ := time.Parse(time.RFC3339Nano, run.NextAttempt)
			if wait := time.Until(next); wait > 0 {
				timer := time.NewTimer(wait)
				select {
				case <-stageCtx.Done():
					timer.Stop()
					if ctx.Err() != nil {
						return "", ctx.Err()
					}
					return "ERROR", a.completeRun(ctx, run, "ERROR", "审核阶段时限已耗尽", nil)
				case <-timer.C:
				}
			}
		}
		// 调用前持久化次数，进程重启后沿用剩余预算。
		run.Attempts++
		if err := a.reserveAttempt(ctx, run); err != nil {
			return "", err
		}
		start := time.Now()
		decision, callErr := a.options.Moderate(stageCtx, a.providerConfig(mod), text, imageBytes)
		latency := time.Since(start).Milliseconds()
		code := ""
		requestID := decision.ProviderRequestID
		verdict := ""
		retryable := false
		retryAfter := time.Duration(0)
		if callErr != nil {
			code = "UPSTREAM_ERROR"
			var call *ai.CallError
			if errors.As(callErr, &call) {
				code = call.Code
				requestID = call.ProviderRequestID
				retryable = call.Retryable
				retryAfter = call.RetryAfter
			}
		} else {
			if decision.Allowed {
				verdict = "PASS"
			} else {
				verdict = "DENIED"
			}
		}
		// 取消时仍保留已发出的尝试；阶段保持RUNNING供下次恢复。
		writeCtx := ctx
		if ctx.Err() != nil {
			var writeCancel context.CancelFunc
			writeCtx, writeCancel = context.WithTimeout(context.Background(), 3*time.Second)
			defer writeCancel()
		}
		terminal := true
		resultVerdict := verdict
		resultReason := decision.Reason
		run.NextAttempt = ""
		if callErr != nil {
			resultVerdict = "ERROR"
			resultReason = code
			if retryable && run.Attempts <= mod.MaxRetries {
				delay := time.Duration(mod.RetryDelaysMS[run.Attempts-1]) * time.Millisecond
				if retryAfter > delay {
					delay = retryAfter
				}
				next := time.Now().Add(delay)
				if next.Before(deadline) {
					terminal = false
					run.NextAttempt = next.UTC().Format(time.RFC3339Nano)
				} else {
					resultReason = "审核阶段剩余时限不足"
				}
			}
			if ctx.Err() != nil {
				terminal = false
			}
		}
		// 调用留痕、最终结论或429等待在同一事务落库，恢复不会丢失退避。
		if err := a.persistAttempt(writeCtx, run, requestID, verdict, code, latency, terminal, resultVerdict, resultReason, decision.Categories); err != nil {
			return "", err
		}
		if callErr != nil {
			cfg := a.providerConfig(mod)
			cfg.APIKeys = append(cfg.APIKeys, job.Prompt, job.FinalPrompt, job.Nickname)
			a.logFailure("审核调用完成", callErr, cfg, "jobId", job.ID, "runId", run.ID, "checkKind", kind, "attempt", run.Attempts, "verdict", resultVerdict, "errorCode", code, "durationMs", latency)
		} else {
			a.logger.Info("审核调用完成", "jobId", job.ID, "runId", run.ID, "checkKind", kind, "attempt", run.Attempts, "verdict", resultVerdict, "durationMs", latency)
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if terminal {
			return resultVerdict, nil
		}
	}
	return "ERROR", a.completeRun(ctx, run, "ERROR", "审核重试次数已耗尽", nil)
}

func (a *App) persistAttempt(ctx context.Context, run reviewRun, requestID, verdict, code string, latency int64, terminal bool, resultVerdict, reason string, matches any) error {
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE moderation_attempts SET provider_request_id=?,verdict=?,error_code=?,latency_ms=? WHERE run_id=? AND attempt_number=?`, requestID, nullable(verdict), nullable(code), latency, run.ID, run.Attempts); err != nil {
		return err
	}
	var result sql.Result
	if terminal {
		status := "SUCCEEDED"
		var stored any = resultVerdict
		if resultVerdict == "ERROR" {
			status = "ERROR"
			stored = nil
		}
		result, err = tx.ExecContext(ctx, `UPDATE moderation_runs SET execution_status=?,verdict=?,reason=?,matches_json=?,completed_at=?,next_attempt_at=NULL WHERE id=? AND execution_status='RUNNING' AND target_version=? AND EXISTS(SELECT 1 FROM jobs WHERE id=? AND lease_token=? AND state_version=?) AND (?='' OR EXISTS(SELECT 1 FROM artworks WHERE id=? AND state_version=? AND status='PENDING' AND current_run_id=?))`, status, stored, reason, encode(matches), now(), run.ID, run.TargetVersion, run.Owner.ID, run.Owner.LeaseToken, run.Owner.StateVersion, run.ArtworkID, run.ArtworkID, run.TargetVersion, run.ID)
	} else {
		result, err = tx.ExecContext(ctx, `UPDATE moderation_runs SET next_attempt_at=? WHERE id=? AND execution_status='RUNNING' AND EXISTS(SELECT 1 FROM jobs WHERE id=? AND lease_token=? AND state_version=?)`, nullable(run.NextAttempt), run.ID, run.Owner.ID, run.Owner.LeaseToken, run.Owner.StateVersion)
	}
	if err != nil {
		return err
	}
	count, _ := result.RowsAffected()
	if err := tx.Commit(); err != nil {
		return err
	}
	if count != 1 {
		return errLeaseLost
	}
	if terminal {
		a.broadcast(Event{EventID: newID("moderation_evt"), Type: "moderation:updated", ActivityID: run.Owner.ActivityID, ArtworkID: run.ArtworkID, StateVersion: run.TargetVersion, OccurredAt: now(), Payload: map[string]string{"runId": run.ID}})
	}
	return nil
}
func (a *App) completeRun(ctx context.Context, run reviewRun, verdict, reason string, matches any) error {
	status := "SUCCEEDED"
	var stored any = verdict
	if verdict == "ERROR" {
		status = "ERROR"
		stored = nil
	}
	result, err := a.DB.ExecContext(ctx, `UPDATE moderation_runs SET execution_status=?,verdict=?,reason=?,matches_json=?,completed_at=? WHERE id=? AND execution_status='RUNNING' AND target_version=? AND EXISTS(SELECT 1 FROM jobs WHERE id=? AND lease_token=? AND state_version=?) AND (?='' OR EXISTS(SELECT 1 FROM artworks WHERE id=? AND state_version=? AND status='PENDING' AND current_run_id=?))`, status, stored, reason, encode(matches), now(), run.ID, run.TargetVersion, run.Owner.ID, run.Owner.LeaseToken, run.Owner.StateVersion, run.ArtworkID, run.ArtworkID, run.TargetVersion, run.ID)
	if err != nil {
		return err
	}
	count, _ := result.RowsAffected()
	if count != 1 {
		return errLeaseLost
	}
	a.broadcast(Event{EventID: newID("moderation_evt"), Type: "moderation:updated", ActivityID: run.Owner.ActivityID, ArtworkID: run.ArtworkID, StateVersion: run.TargetVersion, OccurredAt: now(), Payload: map[string]string{"runId": run.ID}})
	a.logger.Info("审核检查完成", "jobId", run.Owner.ID, "runId", run.ID, "checkKind", run.Kind, "verdict", verdict)
	return nil
}

func (a *App) reserveAttempt(ctx context.Context, run reviewRun) error {
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE moderation_runs SET attempt_count=?,next_attempt_at=NULL WHERE id=? AND execution_status='RUNNING' AND attempt_count=? AND EXISTS(SELECT 1 FROM jobs WHERE id=? AND lease_token=? AND state_version=?)`, run.Attempts, run.ID, run.Attempts-1, run.Owner.ID, run.Owner.LeaseToken, run.Owner.StateVersion)
	if err != nil {
		return err
	}
	count, _ := result.RowsAffected()
	if count != 1 {
		return errLeaseLost
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO moderation_attempts(run_id,attempt_number,error_code,latency_ms,created_at)VALUES(?,?,'CALL_IN_PROGRESS',0,?)`, run.ID, run.Attempts, now()); err != nil {
		return err
	}
	return tx.Commit()
}

func (a *App) finishWithoutPublication(ctx context.Context, job Job) error {
	_, err := a.DB.ExecContext(ctx, `UPDATE jobs SET stage='DONE',active=0,state_version=state_version+1,updated_at=? WHERE id=? AND lease_token=?`, now(), job.ID, job.LeaseToken)
	return err
}

func (a *App) finalize(ctx context.Context, job Job, art Artwork, outcome string) error {
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var runID, verdict, status string
	var version int64
	var lease string
	var jobVersion int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(lease_token,''),state_version FROM jobs WHERE id=?`, job.ID).Scan(&lease, &jobVersion); err != nil {
		return err
	}
	if lease != job.LeaseToken || jobVersion != job.StateVersion {
		return nil
	}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(current_run_id,''),status,state_version FROM artworks WHERE id=?`, art.ID).Scan(&runID, &status, &version); err != nil {
		return err
	}
	if status != "PENDING" || version != art.StateVersion {
		return nil
	}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(verdict,'ERROR') FROM moderation_runs WHERE id=? AND target_version=?`, runID, version).Scan(&verdict); err != nil {
		return err
	}
	if verdict != outcome {
		return nil
	}
	newStatus := "ERROR"
	reason := "审核服务调用失败，请稍后重试"
	displayMode := "QUEUED"
	if outcome == "DENIED" {
		newStatus = "DENIED"
		reason = "内容未通过校园活动规则"
	}
	var published any
	if outcome == "PASS" || outcome == "SKIPPED" {
		newStatus = "APPROVED"
		reason = ""
		published = now()
		var pending int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM artworks WHERE activity_id=? AND status='APPROVED' AND display_mode='QUEUED'`, art.ActivityID).Scan(&pending); err != nil {
			return err
		}
		if pending*8 >= 120 {
			displayMode = "WALL"
		}
	}
	result, err := tx.ExecContext(ctx, `UPDATE artworks SET status=?,state_version=state_version+1,published_at=?,display_mode=?,updated_at=? WHERE id=? AND status='PENDING' AND state_version=? AND current_run_id=?`, newStatus, published, displayMode, now(), art.ID, art.StateVersion, runID)
	if err != nil {
		return err
	}
	n, _ := result.RowsAffected()
	if n != 1 {
		return nil
	}
	errorCode := ""
	if newStatus == "ERROR" {
		errorCode = "MODERATION_ERROR"
	}
	if newStatus == "DENIED" {
		errorCode = "CONTENT_DENIED"
	}
	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET stage='DONE',active=0,reason=?,error_code=?,state_version=state_version+1,updated_at=? WHERE id=? AND lease_token=?`, reason, errorCode, now(), job.ID, job.LeaseToken); err != nil {
		return err
	}
	reviewStatus := "SUCCEEDED"
	var reviewVerdict any = "PASS"
	if newStatus == "DENIED" {
		reviewVerdict = "DENIED"
	}
	if newStatus == "ERROR" {
		reviewStatus = "ERROR"
		reviewVerdict = nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE review_requests SET execution_status=?,verdict=?,reason=?,completed_at=? WHERE id=(SELECT current_review_id FROM jobs WHERE id=?) AND execution_status='RUNNING'`, reviewStatus, reviewVerdict, reason, now(), job.ID); err != nil {
		return err
	}
	var event Event
	if newStatus == "APPROVED" {
		art.Status = newStatus
		art.StateVersion++
		stamp := published.(string)
		art.PublishedAt = &stamp
		art.DisplayMode = displayMode
		event, err = insertEvent(ctx, tx, "artwork:published", art)
		if err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if event.EventID != "" {
		a.broadcast(event)
	}
	a.logger.Info("作品处理完成", "jobId", job.ID, "artworkId", art.ID, "status", newStatus, "verdict", outcome)
	return nil
}
