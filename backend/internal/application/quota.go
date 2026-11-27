package application

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ai-gallery/backend/internal/ai"
)

const QuotaExhaustedNotice = "本场活动生图配额已耗尽且自动回退至本地图库，请联系管理员进行配额补给"
const quotaReservedNotice = "本场活动生图配额已被处理中任务占用，已使用本地图库，请联系管理员或稍后重试"

// ActivityQuota 仅由管理员接口返回，公开活动与任务保持数值隔离。
type ActivityQuota struct {
	ActivityID    string `json:"activityId"`
	APIImageQuota *int64 `json:"apiImageQuota"`
	Remaining     *int64 `json:"remaining"`
	Reserved      int64  `json:"reserved"`
	Available     *int64 `json:"available"`
	QuotaVersion  int64  `json:"quotaVersion"`
	Exhausted     bool   `json:"exhausted"`
	Notice        string `json:"notice"`
}

type quotaReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readActivityQuota(ctx context.Context, reader quotaReader, id string) (ActivityQuota, error) {
	value := ActivityQuota{ActivityID: id}
	var limit, remaining sql.NullInt64
	err := reader.QueryRowContext(ctx, `SELECT api_image_quota,api_image_remaining,quota_version,(SELECT count(*) FROM generation_quota_jobs q WHERE q.activity_id=a.id AND q.state='RESERVED') FROM activities a WHERE a.id=?`, id).Scan(&limit, &remaining, &value.QuotaVersion, &value.Reserved)
	if errors.Is(err, sql.ErrNoRows) {
		return value, problem(404, "ACTIVITY_NOT_FOUND", "活动不存在")
	}
	if err != nil {
		return value, err
	}
	if limit.Valid {
		value.APIImageQuota = &limit.Int64
		value.Remaining = &remaining.Int64
		available := remaining.Int64 - value.Reserved
		if available < 0 {
			available = 0
		}
		value.Available = &available
		value.Exhausted = remaining.Int64 == 0
		if value.Exhausted {
			value.Notice = QuotaExhaustedNotice
		}
	}
	return value, nil
}

// ActivityQuota 返回活动的实时余额与预占，额度版本仅随管理配置操作变化。
func (a *App) ActivityQuota(ctx context.Context, id string) (ActivityQuota, error) {
	value, err := readActivityQuota(ctx, a.DB, id)
	if err != nil {
		return value, err
	}
	return quotaDisplayNotice(ctx, a.DB, value)
}

func quotaDisplayNotice(ctx context.Context, reader quotaReader, value ActivityQuota) (ActivityQuota, error) {
	var source string
	if err := reader.QueryRowContext(ctx, `SELECT json_extract(c.document,'$.source') FROM config_versions c JOIN app_state s ON c.id=s.generation_version WHERE s.id=1`).Scan(&source); err != nil {
		return value, err
	}
	if source == "FALLBACK" {
		value.Notice = ""
	}
	return value, nil
}

func setActivityQuota(ctx context.Context, tx *sql.Tx, id string, raw json.RawMessage, expected *int64, creating bool) error {
	if len(raw) == 0 {
		return nil
	}
	var limit *int64
	if err := json.Unmarshal(raw, &limit); err != nil || limit != nil && (*limit < 0 || *limit > 1000000000) {
		return problem(422, "INVALID_API_IMAGE_QUOTA", "生图配额使用0到1000000000的整数，或设为无限制")
	}
	current, err := readActivityQuota(ctx, tx, id)
	if err != nil {
		return err
	}
	if !creating && (expected == nil || *expected != current.QuotaVersion) {
		return versionConflict()
	}
	if limit == nil && current.APIImageQuota == nil || limit != nil && current.APIImageQuota != nil && *limit == *current.APIImageQuota {
		return nil
	}
	if limit != nil && *limit < current.Reserved {
		return problem(422, "INVALID_API_IMAGE_QUOTA", "生图配额需覆盖当前处理中任务，请等待任务结束或设置更高额度")
	}
	_, err = tx.ExecContext(ctx, `UPDATE activities SET api_image_quota=?,api_image_remaining=?,quota_version=quota_version+1 WHERE id=?`, limit, limit, id)
	return err
}

// ResetActivityQuota 将余额补满至配置额度，保留在途预占并拒绝重复版本操作。
func (a *App) ResetActivityQuota(ctx context.Context, id string, expected int64, actor string) (ActivityQuota, error) {
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return ActivityQuota{}, err
	}
	defer tx.Rollback()
	current, err := readActivityQuota(ctx, tx, id)
	if err != nil {
		return current, err
	}
	if expected != current.QuotaVersion {
		return current, versionConflict()
	}
	if _, err := tx.ExecContext(ctx, `UPDATE activities SET api_image_remaining=api_image_quota,quota_version=quota_version+1 WHERE id=?`, id); err != nil {
		return current, err
	}
	if err := recordAction(ctx, tx, actor, "API_IMAGE_QUOTA_RESET", id, expected+1, ""); err != nil {
		return current, err
	}
	value, err := readActivityQuota(ctx, tx, id)
	if err != nil {
		return value, err
	}
	value, err = quotaDisplayNotice(ctx, tx, value)
	if err != nil {
		return value, err
	}
	return value, tx.Commit()
}

func quotaFallback(value ActivityQuota) (string, string) {
	if value.Remaining == nil {
		return "", ""
	}
	if *value.Remaining == 0 {
		return "EXHAUSTED", QuotaExhaustedNotice
	}
	if *value.Available == 0 {
		return "RESERVED", quotaReservedNotice
	}
	return "", ""
}

// reserveGenerationQuota 在受理事务中预占单个任务，重试复用同一记录。
func reserveGenerationQuota(ctx context.Context, tx *sql.Tx, jobID, activityID string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO generation_quota_jobs(job_id,activity_id,state)VALUES(?,?,'RESERVED') ON CONFLICT(job_id) DO UPDATE SET state='RESERVED' WHERE state='RELEASED'`, jobID, activityID)
	return err
}

func releaseGenerationQuota(ctx context.Context, tx *sql.Tx, jobID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE generation_quota_jobs SET state='RELEASED' WHERE job_id=? AND state='RESERVED'`, jobID)
	return err
}

// consumeGenerationQuota 与有效图片作品入库同事务，仅 RESERVED 可以消费一次。
func consumeGenerationQuota(ctx context.Context, tx *sql.Tx, jobID string) error {
	var activityID, state string
	if err := tx.QueryRowContext(ctx, `SELECT activity_id,state FROM generation_quota_jobs WHERE job_id=?`, jobID).Scan(&activityID, &state); err != nil {
		return err
	}
	if state == "CONSUMED" {
		return nil
	}
	if state != "RESERVED" {
		return &ai.CallError{Code: "QUOTA_RESERVATION_LOST", Unknown: true}
	}
	result, err := tx.ExecContext(ctx, `UPDATE activities SET api_image_remaining=CASE WHEN api_image_remaining IS NULL THEN NULL ELSE api_image_remaining-1 END WHERE id=? AND (api_image_remaining IS NULL OR api_image_remaining>0)`, activityID)
	if err != nil {
		return err
	}
	count, _ := result.RowsAffected()
	if count != 1 {
		return &ai.CallError{Code: "QUOTA_RESERVATION_LOST", Unknown: true}
	}
	_, err = tx.ExecContext(ctx, `UPDATE generation_quota_jobs SET state='CONSUMED' WHERE job_id=?`, jobID)
	return err
}

// prepareGenerationQuota 兼容历史任务和输入复审，生成前固定其有效来源。
func (a *App) prepareGenerationQuota(ctx context.Context, job *Job, gen *GenerationConfig) error {
	if gen.Source == "FALLBACK" {
		return nil
	}
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var valid int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE id=? AND lease_token=? AND state_version=?`, job.ID, job.LeaseToken, job.StateVersion).Scan(&valid); err != nil {
		return err
	}
	if valid != 1 {
		return errLeaseLost
	}
	var state string
	err = tx.QueryRowContext(ctx, `SELECT state FROM generation_quota_jobs WHERE job_id=?`, job.ID).Scan(&state)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if state == "RESERVED" {
		return tx.Commit()
	}
	if state == "CONSUMED" {
		return &ai.CallError{Code: "IMAGE_ALREADY_GENERATED"}
	}
	quota, err := readActivityQuota(ctx, tx, job.ActivityID)
	if err != nil {
		return err
	}
	job.QuotaFallback, job.Notice = quotaFallback(quota)
	if job.QuotaFallback != "" {
		gen.Source = "FALLBACK"
		job.GenerationSnapshot = encode(gen)
		if _, err := tx.ExecContext(ctx, `UPDATE jobs SET generation_snapshot=?,quota_fallback=?,quota_notice=? WHERE id=?`, job.GenerationSnapshot, job.QuotaFallback, job.Notice, job.ID); err != nil {
			return err
		}
	} else if err := reserveGenerationQuota(ctx, tx, job.ID, job.ActivityID); err != nil {
		return err
	}
	return tx.Commit()
}
