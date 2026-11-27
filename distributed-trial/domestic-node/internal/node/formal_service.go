package node

import (
	"context"
	"errors"
	"net/url"
	"time"
)

// executeBudget 将次数、截止时间和下次等待落库，重启沿用剩余预算。
func (s *Service) executeBudget(ctx context.Context, id string, state *executionState, budget *executionBudget, cfg ProviderConfig, delays []int, stage time.Duration, generation bool, call func(context.Context) (any, error)) (any, error) {
	if !generation && budget.InFlight {
		if len(budget.Records) > 0 {
			last := &budget.Records[len(budget.Records)-1]
			if last.Verdict == "" && last.ErrorCode == "" {
				last.ErrorCode = "INTERRUPTED"
			}
		}
		budget.InFlight = false
		if err := s.store.saveExecution(id, state); err != nil {
			return nil, err
		}
	}
	if budget.Deadline.IsZero() {
		budget.Deadline = time.Now().UTC().Add(stage)
		if err := s.store.saveExecution(id, state); err != nil {
			return nil, err
		}
	}
	stageCtx, cancel := context.WithDeadline(ctx, budget.Deadline)
	defer cancel()
	for budget.Attempts <= cfg.MaxRetries {
		if stageCtx.Err() != nil {
			return nil, fail("STAGE_TIMEOUT", "供应商执行阶段已到时限")
		}
		if wait := time.Until(budget.Next); wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-stageCtx.Done():
				timer.Stop()
				return nil, stageCtx.Err()
			case <-timer.C:
			}
		}
		budget.Attempts++
		budget.InFlight = true
		budget.Next = time.Time{}
		started := time.Now().UTC()
		if !generation {
			budget.Records = append(budget.Records, ReviewAttempt{AttemptNumber: budget.Attempts, CreatedAt: started})
		}
		if err := s.store.saveExecution(id, state); err != nil {
			return nil, err
		}
		result, err := call(stageCtx)
		if !generation {
			record := &budget.Records[len(budget.Records)-1]
			record.LatencyMS = time.Since(started).Milliseconds()
			if decision, ok := result.(*Review); ok && err == nil {
				record.Verdict = decision.Verdict
				record.ProviderRequestID = decision.ProviderRequestID
			}
			if err != nil {
				record.ErrorCode = "REVIEW_FAILED"
				var failure *providerFailure
				if errors.As(err, &failure) {
					record.ErrorCode = failure.Detail.Code
					if failure.Detail.Details != nil {
						record.ProviderRequestID = failure.Detail.Details.RequestID
					}
				} else {
					var known *Error
					if errors.As(err, &known) {
						record.ErrorCode = known.Code
					}
				}
			}
			budget.InFlight = false
			if saveErr := s.store.saveExecution(id, state); saveErr != nil {
				return nil, saveErr
			}
		}
		if err == nil {
			return result, nil
		}
		var classified *providerFailure
		if !errors.As(err, &classified) {
			classified = &providerFailure{Detail: publicError(err, "PROVIDER_FAILED", "供应商执行失败")}
		}
		budget.InFlight = generation && classified.Unknown
		if classified.ResultURL != "" {
			budget.ResultURL = classified.ResultURL
		}
		if err := s.store.saveExecution(id, state); err != nil {
			return nil, err
		}
		if generation && classified.Unknown {
			return nil, &generationError{detail: classified.Detail, unknown: true}
		}
		if !classified.Retryable || budget.Attempts > cfg.MaxRetries {
			return nil, classified.Detail
		}
		delay := time.Duration(1<<uint(budget.Attempts-1)) * time.Second
		if budget.Attempts-1 < len(delays) {
			delay = time.Duration(delays[budget.Attempts-1]) * time.Millisecond
		}
		if classified.RetryAfter > delay {
			delay = classified.RetryAfter
		}
		budget.Next = time.Now().UTC().Add(delay)
		if !budget.Next.Before(budget.Deadline) {
			return nil, classified.Detail
		}
		if err := s.store.saveExecution(id, state); err != nil {
			return nil, err
		}
	}
	return nil, fail("RETRIES_EXHAUSTED", "供应商执行次数已耗尽")
}

func (s *Service) generateFormal(ctx context.Context, snapshot Snapshot, r *record) ([]byte, error) {
	if r.Job.Source == "FALLBACK" {
		asset, storageConfig, err := s.resolveAsset(ctx, r.Request.PoolAssetID)
		if err != nil {
			return nil, err
		}
		if asset.Kind != "POOL" || asset.Status != "READY" {
			return nil, fail("POOL_UNAVAILABLE", "选定图库素材不可用")
		}
		return s.assetBytes(ctx, asset, storageConfig, "original")
	}
	if snapshot.Generation == nil {
		return nil, fail("INVALID_CONFIG", "正式任务缺少生成快照")
	}
	cfg := *snapshot.Generation
	cfg.diagnosticRedactions = []string{r.Request.Prompt, r.Request.FinalPrompt}
	state, err := s.store.execution("job:" + r.Job.ID)
	if err != nil {
		return nil, err
	}
	stage := min(15*time.Minute, time.Duration(cfg.TimeoutMS)*time.Millisecond*time.Duration(cfg.MaxRetries+1)+7*time.Second)
	value, err := s.executeBudget(ctx, "job:"+r.Job.ID, state, &state.Generation, cfg, nil, stage, true, func(ctx context.Context) (any, error) {
		return generateFormalOnce(ctx, cfg, r.Request.FinalPrompt, r.Job.ID)
	})
	if err != nil {
		return nil, err
	}
	return value.([]byte), nil
}

func (s *Service) reviewFormal(ctx context.Context, id string, cfg ModerationConfig, raw []byte) (*Review, error) {
	if !cfg.Enabled {
		return &Review{Verdict: "SKIPPED", Reason: "图片后审已关闭"}, nil
	}
	state, err := s.store.execution(id)
	if err != nil {
		return nil, err
	}
	stage := time.Duration(cfg.StageTimeoutMS) * time.Millisecond
	if stage <= 0 {
		stage = 50 * time.Second
	}
	value, err := s.executeBudget(ctx, id, state, &state.Moderation, cfg.ProviderConfig, cfg.RetryDelaysMS, stage, false, func(ctx context.Context) (any, error) { return moderateFormalOnce(ctx, cfg, raw) })
	if err != nil {
		return nil, err
	}
	review := value.(*Review)
	review.Attempts = state.Moderation.Attempts
	review.AttemptRecords = append([]ReviewAttempt(nil), state.Moderation.Records...)
	return review, nil
}

func (s *Service) assetBytes(ctx context.Context, asset *RemoteAsset, snapshot Snapshot, variant string) ([]byte, error) {
	if asset.Status != "READY" {
		return nil, fail("OBJECTS_UNAVAILABLE", "素材图片尚未上传完成")
	}
	if asset.Manifest == nil {
		return nil, fail("OBJECTS_UNAVAILABLE", "图片对象清单尚不可用")
	}
	for _, obj := range asset.Manifest.Objects {
		if obj.Variant == variant {
			raw, err := s.readStaged(obj)
			if err == nil {
				return raw, nil
			}
			return s.storage(snapshot).Get(ctx, obj)
		}
	}
	return nil, fail("OBJECTS_UNAVAILABLE", "请求的图片变体不存在")
}

func (s *Service) processRemoteReview(ctx context.Context, r *reviewRecord) {
	asset, snapshot, err := s.resolveAsset(ctx, r.Input.AssetID)
	var raw []byte
	if err == nil {
		raw, err = s.assetBytes(ctx, asset, snapshot, "original")
	}
	if err == nil {
		cfg := r.Input.Moderation
		cfg.Enabled = true
		r.Result.Review, err = s.reviewFormal(ctx, "review:"+r.Result.ID, cfg, raw)
	}
	r.Claimed = false
	if ctx.Err() != nil {
		r.Result.Status = "QUEUED"
	} else if err != nil {
		r.Result.Status = "ERROR"
		r.Result.Error = taskError(publicError(err, "REVIEW_FAILED", "图片复审执行失败"))
		if state, stateErr := s.store.execution("review:" + r.Result.ID); stateErr == nil {
			r.Result.Review = &Review{Verdict: "ERROR", Reason: "图片复审执行失败", Attempts: state.Moderation.Attempts, AttemptRecords: state.Moderation.Records}
		}
	} else {
		r.Result.Status = "COMPLETED"
		r.Result.Error = nil
	}
	_ = s.store.saveRemoteReview(r)
}

func allowedImageHosts(cfg ProviderConfig) []string {
	if len(cfg.AllowedImageHosts) > 0 {
		return cfg.AllowedImageHosts
	}
	base, err := url.Parse(cfg.BaseURL)
	if err == nil {
		return []string{base.Host}
	}
	return nil
}
