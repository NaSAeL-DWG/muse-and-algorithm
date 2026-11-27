package application

import (
	"context"
	"net/url"
	"strings"
	"time"

	"ai-gallery/backend/internal/media"
)

// RecoverResult 只重新下载供应商已经返回的结果URL，整个流程不会再次调用绘图。
func (a *App) RecoverResult(ctx context.Context, id, reason string, expected int64, actor string) error {
	if a.options.Node != nil {
		return a.recoverRemoteResult(ctx, id, reason, expected, actor)
	}
	if strings.TrimSpace(reason) == "" {
		return problem(422, "REASON_REQUIRED", "请填写结果恢复依据")
	}
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	job, err := scanJob(tx.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE id=?`, id))
	if err != nil {
		return problem(404, "NOT_FOUND", "任务不存在")
	}
	if job.StateVersion != expected {
		return versionConflict()
	}
	if job.Status != "UNKNOWN" {
		return problem(409, "INVALID_TRANSITION", "仅不确定结果可以恢复下载")
	}
	var resultURL string
	if err := tx.QueryRowContext(ctx, `SELECT upstream_result_url FROM jobs WHERE id=?`, id).Scan(&resultURL); err != nil {
		return err
	}
	if resultURL == "" {
		return problem(409, "RECOVERY_UNSUPPORTED", "供应商未返回可恢复的图片地址，请先向供应商核实结果")
	}
	job.LeaseToken = newID("recovery")
	job.StateVersion++
	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET lease_token=?,lease_until=?,state_version=state_version+1,updated_at=? WHERE id=? AND state_version=?`, job.LeaseToken, time.Now().Add(6*time.Minute).UTC().Format(time.RFC3339Nano), now(), id, expected); err != nil {
		return err
	}
	if err := recordAction(ctx, tx, actor, "RESULT_RECOVERY", id, job.StateVersion, reason); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	defer a.DB.ExecContext(context.Background(), `UPDATE jobs SET lease_token=NULL,lease_until=NULL WHERE id=? AND lease_token=?`, id, job.LeaseToken)
	var gen GenerationConfig
	if err := decodeDocument(job.GenerationSnapshot, &gen); err != nil {
		return err
	}
	hosts := append([]string{}, gen.AllowedImageHosts...)
	if base, err := url.Parse(gen.BaseURL); err == nil && base.Host != "" {
		hosts = append(hosts, base.Host)
	}
	raw, _, err := a.options.Download(ctx, resultURL, media.DownloadOptions{AllowedHosts: hosts, AllowHTTP: a.options.AllowHTTP, Timeout: time.Duration(gen.TimeoutMS) * time.Millisecond})
	if err != nil {
		return problem(422, "RESULT_DOWNLOAD_FAILED", "已知绘图结果仍无法下载，请核实供应商链接有效期")
	}
	asset, err := a.Media.Save(ctx, raw)
	if err != nil {
		return problem(422, "INVALID_IMAGE", "供应商结果不是有效图片")
	}
	tx, err = a.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var valid int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE id=? AND lease_token=? AND state_version=? AND status='UNKNOWN'`, id, job.LeaseToken, job.StateVersion).Scan(&valid); err != nil {
		return err
	}
	if valid != 1 {
		return versionConflict()
	}
	artID := newID("art")
	title := []rune(job.Prompt)
	if len(title) > 20 {
		title = title[:20]
	}
	timestamp := now()
	if _, err := tx.ExecContext(ctx, `INSERT INTO artworks(id,job_id,activity_id,title,nickname,prompt,status,source,asset_json,created_at,updated_at)VALUES(?,?,?,?,?,?,'PENDING','AI',?,?,?)`, artID, id, job.ActivityID, string(title), job.Nickname, job.Prompt, encode(asset), timestamp, timestamp); err != nil {
		return err
	}
	if err := consumeGenerationQuota(ctx, tx, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET status='SUCCEEDED',stage='IMAGE_AI',reason='',error_code='',lease_token=NULL,lease_until=NULL,state_version=state_version+1,updated_at=? WHERE id=? AND lease_token=? AND state_version=?`, timestamp, id, job.LeaseToken, job.StateVersion); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	a.wake()
	return nil
}
