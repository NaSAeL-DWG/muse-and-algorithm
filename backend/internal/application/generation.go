package application

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"ai-gallery/backend/internal/ai"
)

var errGenerationExecutionChanged = errLeaseLost

// generate 沿用数据库中的生成预算，明确未受理的临时错误才进入下一次调用。
func (a *App) generate(ctx context.Context, job Job, config GenerationConfig) ([]byte, string, error) {
	if config.Source == "FALLBACK" {
		return a.Media.Pick(ctx)
	}
	if config.TimeoutMS <= 0 || config.MaxRetries < 0 || config.MaxRetries > 3 {
		return nil, "", &ai.CallError{Code: "INVALID_CONFIG"}
	}
	var attempts int
	var deadlineValue, nextValue, lastCode string
	err := a.DB.QueryRowContext(ctx, `
		SELECT generation_attempt_count, COALESCE(generation_deadline,''),
		       COALESCE(generation_next_attempt,''), error_code
		FROM jobs WHERE id=? AND lease_token=? AND state_version=?`,
		job.ID, job.LeaseToken, job.StateVersion,
	).Scan(&attempts, &deadlineValue, &nextValue, &lastCode)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", errGenerationExecutionChanged
	}
	if err != nil {
		return nil, "", err
	}
	if deadlineValue == "" {
		budget := time.Duration(config.TimeoutMS)*time.Millisecond*time.Duration(config.MaxRetries+1) + 7*time.Second
		if budget > 15*time.Minute {
			budget = 15 * time.Minute
		}
		deadlineValue = time.Now().Add(budget).UTC().Format(time.RFC3339Nano)
		if err := a.generationUpdate(ctx, job, `generation_deadline=?`, deadlineValue); err != nil {
			return nil, "", err
		}
	}
	deadline, err := time.Parse(time.RFC3339Nano, deadlineValue)
	if err != nil {
		return nil, "", &ai.CallError{Code: "INVALID_GENERATION_DEADLINE"}
	}
	stageCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	for attempts <= config.MaxRetries {
		if stageCtx.Err() != nil {
			return nil, "", generationDeadlineError(ctx)
		}
		if nextValue != "" {
			next, err := time.Parse(time.RFC3339Nano, nextValue)
			if err != nil {
				return nil, "", &ai.CallError{Code: "INVALID_GENERATION_DEADLINE"}
			}
			if wait := time.Until(next); wait > 0 {
				// 等待期间保持确定未受理的状态，重启后可安全恢复这次等待。
				if err := a.generationUpdate(ctx, job, `status='CHECKING_INPUT', stage='GENERATE'`); err != nil {
					return nil, "", err
				}
				timer := time.NewTimer(wait)
				select {
				case <-stageCtx.Done():
					timer.Stop()
					return nil, "", generationDeadlineError(ctx)
				case <-timer.C:
				}
			}
		}
		attempts++
		// 先持久化受理不确定边界，硬崩溃时由启动恢复转为 UNKNOWN。
		if err := a.generationUpdate(ctx, job,
			`status='GENERATING', stage='GENERATE', generation_attempt_count=?, generation_next_attempt=NULL`, attempts,
		); err != nil {
			return nil, "", err
		}
		data, mime, callErr := a.options.Generate(stageCtx, a.generationProvider(config, job.ID), job.FinalPrompt)
		if callErr == nil {
			if err := a.generationUpdate(ctx, job, `error_code=''`); err != nil {
				return nil, "", err
			}
			return data, mime, nil
		}
		var classified *ai.CallError
		if !errors.As(callErr, &classified) {
			// 未分类的外部异常保留未知受理语义，避免同一任务再次绘图。
			classified = &ai.CallError{Code: "GENERATION_RESULT_UNKNOWN", Unknown: true}
			callErr = classified
		}
		writeCtx := ctx
		var writeCancel context.CancelFunc
		if ctx.Err() != nil {
			writeCtx, writeCancel = context.WithTimeout(context.Background(), 3*time.Second)
			defer writeCancel()
		}
		retry := classified.Retryable && !classified.Unknown && attempts <= config.MaxRetries
		delay := time.Duration(1<<uint(attempts-1)) * time.Second
		if classified.RetryAfter > delay {
			delay = classified.RetryAfter
		}
		next := time.Now().Add(delay)
		if !next.Before(deadline) {
			retry = false
		}
		nextValue = ""
		if retry {
			nextValue = next.UTC().Format(time.RFC3339Nano)
		}
		status := "CHECKING_INPUT"
		stage := "GENERATE"
		active := 1
		if classified.Unknown {
			status = "UNKNOWN"
		} else if !retry {
			// 终止状态与错误一并持久化，重启不会重新调用明确失败的任务。
			status = "ERROR"
			stage = "DONE"
			active = 0
		}
		// 错误分类和下次开始时间一起提交，429等待不会因重启丢失。
		if err := a.generationUpdate(writeCtx, job, `
			status=?, stage=?, active=?, error_code=?, generation_next_attempt=?,
			upstream_request_id=?, upstream_task_id=?, upstream_result_url=?`,
			status, stage, active, classified.Code, nullable(nextValue), classified.ProviderRequestID, classified.TaskID, classified.ResultURL,
		); err != nil {
			return nil, "", err
		}
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		if !retry {
			return nil, "", callErr
		}
		lastCode = classified.Code
	}
	if lastCode == "" {
		lastCode = "GENERATION_RETRIES_EXHAUSTED"
	}
	return nil, "", &ai.CallError{Code: lastCode}
}

// generationUpdate 对预算和受理状态写入使用同一执行租约及版本栅栏。
func (a *App) generationUpdate(ctx context.Context, job Job, assignments string, values ...any) error {
	values = append(values, now(), job.ID, job.LeaseToken, job.StateVersion)
	result, err := a.DB.ExecContext(ctx,
		`UPDATE jobs SET `+assignments+`, updated_at=? WHERE id=? AND lease_token=? AND state_version=?`,
		values...,
	)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return errGenerationExecutionChanged
	}
	return nil
}

func generationDeadlineError(parent context.Context) error {
	if parent.Err() != nil {
		return parent.Err()
	}
	return &ai.CallError{Code: "GENERATION_STAGE_TIMEOUT"}
}
