package application

import (
	"context"
	"encoding/json"
	"strings"

	"ai-gallery/backend/internal/ai"
)

// preflightCaptchaSubmission 在外部核验前完成可判定的本地业务校验；受理事务再次检查并发变化。
func (a *App) preflightCaptchaSubmission(ctx context.Context, session Session, input GenerationInput) error {
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var status string
	var visible bool
	if err := tx.QueryRowContext(ctx, `SELECT status,public_visible FROM activities WHERE id=?`, input.ActivityID).Scan(&status, &visible); err != nil || status != "OPEN" || !visible {
		return problem(409, "ACTIVITY_CLOSED", "本场活动暂未开放创作")
	}
	var active int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE session_hash=? AND active=1`, session.Hash).Scan(&active); err != nil {
		return err
	}
	if active > 0 {
		return problem(429, "SESSION_BUSY", "当前创作仍在处理中，请先等待结果")
	}
	var raw string
	if err := tx.QueryRowContext(ctx, `SELECT document FROM config_versions WHERE id=(SELECT generation_version FROM app_state WHERE id=1)`).Scan(&raw); err != nil {
		return err
	}
	var gen GenerationConfig
	if err := json.Unmarshal([]byte(raw), &gen); err != nil {
		return err
	}
	var queued int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE active=1 AND status<>'UNKNOWN' AND (lease_until IS NULL OR lease_until<?)`, now()).Scan(&queued); err != nil {
		return err
	}
	if queued >= gen.QueueLimit {
		return problem(429, "QUEUE_FULL", "当前排队人数较多，请稍后再试")
	}
	style, err := scanStyle(tx.QueryRowContext(ctx, `SELECT `+styleColumns+` FROM styles WHERE id=? AND activity_id=? AND enabled=1`, input.StyleID, input.ActivityID))
	if err != nil {
		return problem(422, "INVALID_STYLE", "请选择本场活动可用的画风")
	}
	if gen.Source != "FALLBACK" {
		quota, err := readActivityQuota(ctx, tx, input.ActivityID)
		if err != nil {
			return err
		}
		if reason, _ := quotaFallback(quota); reason != "" {
			gen.Source = "FALLBACK"
		}
	}
	if gen.Source == "AI" {
		if gen.ImageSizes == nil {
			gen.ImageSizes = map[string]string{"1:1": "1024x1024"}
		}
		if gen.ImageSizes[style.AspectRatio] == "" {
			return problem(422, "UNSUPPORTED_ASPECT_RATIO", "当前绘图配置尚未验证该画风的图片比例")
		}
		final := strings.ReplaceAll(style.PromptTemplate, "{{prompt}}", input.Prompt)
		if !strings.Contains(style.PromptTemplate, "{{prompt}}") {
			final = style.PromptTemplate + "\n" + input.Prompt
		}
		final += "\n图片宽高比：" + style.AspectRatio
		if err := ai.ValidateGenerationPrompt(ai.Config{Provider: ai.NormalizeGenerationProvider(gen.Provider)}, final); err != nil {
			return problem(422, "GENERATION_PROMPT_TOO_LONG", "当前绘图服务要求提示词与画风合计不超过800个字符，请缩短描述或联系管理员调整画风")
		}
	}
	return nil
}
