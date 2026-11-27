package application

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net"
	"sort"
	"strings"
	"time"

	"ai-gallery/backend/internal/captcha"
)

type CaptchaRecord struct {
	ID             string             `json:"id"`
	CreatedAt      string             `json:"createdAt"`
	Provider       string             `json:"provider"`
	Purpose        string             `json:"purpose"`
	ConfigVersion  int64              `json:"configVersion"`
	ActivityID     string             `json:"activityId"`
	Result         string             `json:"result"`
	DurationMS     int64              `json:"durationMs"`
	Code           string             `json:"code"`
	RequestID      string             `json:"requestId"`
	JobID          string             `json:"jobId"`
	Accepted       bool               `json:"accepted"`
	UpstreamCalled bool               `json:"upstreamCalled"`
	Details        captcha.Diagnostic `json:"details"`
}

const captchaRecordColumns = `id,created_at,provider,purpose,config_version,activity_id,result,duration_ms,code,request_id,job_id,accepted,upstream_called,details`

// 认证记录统一九位小数，时间范围可直接使用索引进行准确的字符串比较。
const captchaTimeLayout = "2006-01-02T15:04:05.000000000Z"

func scanCaptchaRecord(row scanner) (CaptchaRecord, error) {
	var record CaptchaRecord
	var details string
	err := row.Scan(&record.ID, &record.CreatedAt, &record.Provider, &record.Purpose, &record.ConfigVersion, &record.ActivityID, &record.Result, &record.DurationMS, &record.Code, &record.RequestID, &record.JobID, &record.Accepted, &record.UpstreamCalled, &details)
	if err == nil {
		err = json.Unmarshal([]byte(details), &record.Details)
	}
	return record, err
}

// verifyCaptcha 保存安全结果，认证摘要通过唯一约束在供应商调用前占位。
func (a *App) verifyCaptcha(ctx context.Context, service *captcha.Service, proof *captcha.Proof, ip, activity, purpose, requestID string) (CaptchaRecord, error) {
	config := service.Config()
	if requestID == "" {
		requestID = newID("req")
	}
	record := CaptchaRecord{ID: newID("captcha"), CreatedAt: time.Now().UTC().Format(captchaTimeLayout), Provider: config.Provider, Purpose: purpose, ConfigVersion: config.ConfigVersion, ActivityID: activity, RequestID: requestID, Result: "BLOCKED"}
	verifyErr := service.ValidateProof(proof)
	if verifyErr == nil && net.ParseIP(ip) == nil {
		verifyErr = captcha.ErrUnavailable
	}
	if verifyErr != nil && !errors.Is(verifyErr, captcha.ErrRequired) && !errors.Is(verifyErr, captcha.ErrInvalid) && !errors.Is(verifyErr, captcha.ErrConfigChanged) {
		record.Result = "ERROR"
	}
	// 记录和消费摘要同事务保存，数据库只保留不可逆摘要与关联编号。
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return record, err
	}
	defer tx.Rollback()
	var activeVersion int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT version FROM captcha_settings WHERE id=1),0)`).Scan(&activeVersion); err != nil {
		return record, err
	}
	if activeVersion != config.ConfigVersion {
		verifyErr = captcha.ErrConfigChanged
		record.Result = "BLOCKED"
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO captcha_records(`+captchaRecordColumns+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, record.ID, record.CreatedAt, record.Provider, record.Purpose, record.ConfigVersion, record.ActivityID, "BLOCKED", 0, "PENDING", requestID, "", false, false, "{}")
	if err != nil {
		return record, err
	}
	if verifyErr == nil {
		// 摘要不包含版本或用途，切换配置及管理员测试均保持同一凭证的单次消费边界。
		fingerprint := captchaProofDigest(config.Provider, proof)
		result, insertErr := tx.ExecContext(ctx, `INSERT INTO captcha_consumptions(digest,record_id,created_at)VALUES(?,?,?) ON CONFLICT(digest) DO NOTHING`, fingerprint, record.ID, record.CreatedAt)
		if insertErr != nil {
			return record, insertErr
		}
		count, insertErr := result.RowsAffected()
		if insertErr != nil {
			return record, insertErr
		}
		if count == 0 {
			verifyErr = captcha.ErrInvalid
			record.Code = "REPLAYED_PROOF"
		}
	}
	if err := tx.Commit(); err != nil {
		return record, err
	}
	if verifyErr == nil {
		record.UpstreamCalled = true
		started := time.Now()
		verifyErr = service.Verify(ctx, proof, ip)
		record.DurationMS = time.Since(started).Milliseconds()
		switch {
		case verifyErr == nil:
			record.Result = "PASSED"
		case errors.Is(verifyErr, captcha.ErrInvalid):
			record.Result = "REJECTED"
		default:
			record.Result = "ERROR"
		}
	}
	record.Details = captcha.DiagnosticDetails(verifyErr)
	if record.Code == "" {
		record.Code = captcha.DiagnosticCode(verifyErr)
	} else {
		record.Details.Code = record.Code
	}
	// HTTP 取消后仍保留这次供应商调用结果，避免统计遗漏和凭证复用。
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	_, err = a.DB.ExecContext(writeCtx, `UPDATE captcha_records SET result=?,duration_ms=?,code=?,upstream_called=?,details=? WHERE id=?`, record.Result, record.DurationMS, record.Code, record.UpstreamCalled, encode(record.Details), record.ID)
	if err != nil {
		return record, err
	}
	a.logCaptchaRecord(record)
	if verifyErr != nil {
		return record, captchaProblem(verifyErr)
	}
	return record, nil
}

func captchaProofDigest(provider string, proof *captcha.Proof) string {
	// 腾讯票据、阿里流水号分别是认证凭证身份；附带签名变化不会绕过消费约束。
	if provider == "ALIYUN_PNVS" {
		return digest(provider + ":" + proof.LotNumber)
	}
	return digest(provider + ":" + proof.Ticket)
}

func (a *App) logCaptchaRecord(record CaptchaRecord) {
	args := []any{"provider", record.Provider, "purpose", record.Purpose, "activityId", record.ActivityID, "configVersion", record.ConfigVersion, "durationMs", record.DurationMS, "errorCode", record.Code, "requestId", record.RequestID, "details", encode(record.Details)}
	if record.Result == "PASSED" {
		a.logger.Info("人机验证通过", args...)
	} else if record.Result == "ERROR" || strings.HasPrefix(record.Code, "CONFIGURATION_") || record.Code == "UNAVAILABLE" {
		a.logger.Error("人机验证服务异常", args...)
	} else {
		a.logger.Warn("人机验证未通过", args...)
	}
}

// TestCaptcha 使用管理员当前表单独立核验，不生成任务或修改活动配额。
func (a *App) TestCaptcha(ctx context.Context, input CaptchaSettingsInput, proof *captcha.Proof, ip, requestID string) (CaptchaRecord, error) {
	a.captchaMu.RLock()
	config, err := mergeCaptchaSettings(a.options.Captcha.Config(), input)
	service := a.options.Captcha
	a.captchaMu.RUnlock()
	if err != nil {
		return CaptchaRecord{}, err
	}
	config.Enabled = true
	if err := validateCaptchaSettings(config); err != nil {
		return CaptchaRecord{}, err
	}
	record, err := a.verifyCaptcha(ctx, service.WithConfig(config), proof, ip, "", "ADMIN_TEST", requestID)
	var apiErr *APIError
	if errors.As(err, &apiErr) && (apiErr.Code == "CAPTCHA_REQUIRED" || apiErr.Code == "CAPTCHA_INVALID" || apiErr.Code == "CAPTCHA_UNAVAILABLE") {
		return record, nil
	}
	return record, err
}

type CaptchaQuery struct {
	Start, End, Provider, Result, ActivityID, RequestID, JobID, Purpose string
	Page, PageSize                                                      int
	IncludeTests                                                        bool
	Interval                                                            string
}

type CaptchaRecordPage struct {
	Items    []CaptchaRecord `json:"items"`
	Total    int64           `json:"total"`
	Page     int             `json:"page"`
	PageSize int             `json:"pageSize"`
}

func normalizeCaptchaQuery(query CaptchaQuery) (CaptchaQuery, error) {
	end := time.Now().UTC()
	start := end.AddDate(0, 0, -30)
	var err error
	if query.Start != "" {
		start, err = time.Parse(time.RFC3339Nano, query.Start)
		if err != nil {
			return query, problem(422, "INVALID_INPUT", "认证记录开始时间格式不正确")
		}
	}
	if query.End != "" {
		end, err = time.Parse(time.RFC3339Nano, query.End)
		if err != nil {
			return query, problem(422, "INVALID_INPUT", "认证记录结束时间格式不正确")
		}
	}
	if !start.Before(end) || end.Sub(start) > 366*24*time.Hour {
		return query, problem(422, "INVALID_INPUT", "查询时间范围应在366天以内")
	}
	query.Start, query.End = start.UTC().Format(captchaTimeLayout), end.UTC().Format(captchaTimeLayout)
	if query.Page == 0 {
		query.Page = 1
	}
	if query.PageSize == 0 {
		query.PageSize = 50
	}
	if query.Interval == "" {
		query.Interval = "day"
	}
	if query.Page < 1 || query.Page > 1000000 || query.PageSize < 1 || query.PageSize > 100 || (query.Interval != "day" && query.Interval != "hour") || (query.Provider != "" && query.Provider != "TENCENT" && query.Provider != "ALIYUN_PNVS") || (query.Result != "" && query.Result != "PASSED" && query.Result != "REJECTED" && query.Result != "ERROR" && query.Result != "BLOCKED") || (query.Purpose != "" && query.Purpose != "SUBMIT" && query.Purpose != "ADMIN_TEST") {
		return query, problem(422, "INVALID_INPUT", "认证查询筛选条件不正确")
	}
	for _, value := range []string{query.ActivityID, query.RequestID, query.JobID} {
		if len(value) > 128 {
			return query, problem(422, "INVALID_INPUT", "查询编号过长")
		}
	}
	return query, nil
}

func captchaWhere(query CaptchaQuery) (string, []any) {
	where := `created_at>=? AND created_at<?`
	args := []any{query.Start, query.End}
	for _, filter := range []struct{ column, value string }{
		{"provider", query.Provider}, {"result", query.Result}, {"activity_id", query.ActivityID},
		{"request_id", query.RequestID}, {"job_id", query.JobID}, {"purpose", query.Purpose},
	} {
		if filter.value != "" {
			where += " AND " + filter.column + "=?"
			args = append(args, filter.value)
		}
	}
	return where, args
}

// CaptchaRecords 按索引分页读取持久化历史，默认覆盖最近30天。
func (a *App) CaptchaRecords(ctx context.Context, input CaptchaQuery) (CaptchaRecordPage, error) {
	query, err := normalizeCaptchaQuery(input)
	if err != nil {
		return CaptchaRecordPage{}, err
	}
	page := CaptchaRecordPage{Items: []CaptchaRecord{}, Page: query.Page, PageSize: query.PageSize}
	where, args := captchaWhere(query)
	if err := a.DB.QueryRowContext(ctx, `SELECT count(*) FROM captcha_records WHERE `+where, args...).Scan(&page.Total); err != nil {
		return page, err
	}
	args = append(args, query.PageSize, (query.Page-1)*query.PageSize)
	rows, err := a.DB.QueryContext(ctx, `SELECT `+captchaRecordColumns+` FROM captcha_records WHERE `+where+` ORDER BY created_at DESC,id DESC LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		record, err := scanCaptchaRecord(rows)
		if err != nil {
			return page, err
		}
		page.Items = append(page.Items, record)
	}
	return page, rows.Err()
}

type CaptchaTrend struct {
	Bucket   string `json:"bucket"`
	Passed   int64  `json:"passed"`
	Rejected int64  `json:"rejected"`
	Errors   int64  `json:"errors"`
	Blocked  int64  `json:"blocked"`
}

type CaptchaStatistics struct {
	Start             string         `json:"start"`
	End               string         `json:"end"`
	Interval          string         `json:"interval"`
	Total             int64          `json:"total"`
	Passed            int64          `json:"passed"`
	Rejected          int64          `json:"rejected"`
	Errors            int64          `json:"errors"`
	Blocked           int64          `json:"blocked"`
	PassRate          float64        `json:"passRate"`
	AverageDurationMS float64        `json:"averageDurationMs"`
	P95DurationMS     int64          `json:"p95DurationMs"`
	Trend             []CaptchaTrend `json:"trend"`
}

// CaptchaStats 按实际服务端调用计算通过率，入口拦截与管理员测试独立统计。
func (a *App) CaptchaStats(ctx context.Context, input CaptchaQuery) (CaptchaStatistics, error) {
	query, err := normalizeCaptchaQuery(input)
	if err != nil {
		return CaptchaStatistics{}, err
	}
	stats := CaptchaStatistics{Start: query.Start, End: query.End, Interval: query.Interval, Trend: []CaptchaTrend{}}
	if !query.IncludeTests {
		query.Purpose = "SUBMIT"
	}
	where, args := captchaWhere(query)
	rows, err := a.DB.QueryContext(ctx, `SELECT created_at,result,duration_ms,upstream_called FROM captcha_records WHERE `+where+` ORDER BY created_at,id`, args...)
	if err != nil {
		return stats, err
	}
	defer rows.Close()
	var durations []int64
	var durationSum int64
	for rows.Next() {
		var timestamp, result string
		var duration int64
		var called bool
		if err := rows.Scan(&timestamp, &result, &duration, &called); err != nil {
			return stats, err
		}
		instant, err := time.Parse(time.RFC3339Nano, timestamp)
		if err != nil {
			return stats, err
		}
		layout := "2006-01-02"
		if query.Interval == "hour" {
			layout = "2006-01-02T15:00:00Z"
		}
		bucket := instant.UTC().Format(layout)
		if len(stats.Trend) == 0 || stats.Trend[len(stats.Trend)-1].Bucket != bucket {
			stats.Trend = append(stats.Trend, CaptchaTrend{Bucket: bucket})
		}
		trend := &stats.Trend[len(stats.Trend)-1]
		if called {
			stats.Total++
			durationSum += duration
			durations = append(durations, duration)
		}
		switch result {
		case "PASSED":
			stats.Passed++
			trend.Passed++
		case "REJECTED":
			stats.Rejected++
			trend.Rejected++
		case "ERROR":
			stats.Errors++
			trend.Errors++
		default:
			stats.Blocked++
			trend.Blocked++
		}
	}
	if err := rows.Err(); err != nil {
		return stats, err
	}
	if stats.Passed+stats.Rejected > 0 {
		stats.PassRate = float64(stats.Passed) / float64(stats.Passed+stats.Rejected)
	}
	if len(durations) > 0 {
		stats.AverageDurationMS = float64(durationSum) / float64(len(durations))
		sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
		stats.P95DurationMS = durations[int(math.Ceil(float64(len(durations))*.95))-1]
	}
	return stats, nil
}
