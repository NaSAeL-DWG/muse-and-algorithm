package transport

import (
	"strconv"
	"time"

	"ai-gallery/backend/internal/application"
	"ai-gallery/backend/internal/captcha"
	"github.com/gin-gonic/gin"
)

// captchaConfig 只公开启用状态与验证码应用编号，沿用 no-store 策略。
func (h apiHandler) captchaConfig(c *gin.Context) {
	c.JSON(200, h.app.CaptchaConfig())
}

// captchaStatus 在管理员鉴权后返回安全配置诊断代码。
func (h apiHandler) captchaStatus(c *gin.Context) {
	c.JSON(200, h.app.CaptchaStatus())
}

// captchaSettings 返回配置来源、版本及安全的凭据存在标志。
func (h apiHandler) captchaSettings(c *gin.Context) {
	value, err := h.app.CaptchaSettings(c.Request.Context())
	h.respond(c, value, err)
}

// saveCaptchaSettings 保存完整配置并立即激活新版本。
func (h apiHandler) saveCaptchaSettings(c *gin.Context) {
	var input application.CaptchaSettingsInput
	if !h.bind(c, &input) {
		return
	}
	value, err := h.app.SaveCaptchaSettings(c.Request.Context(), input, sessionOf(c).Hash)
	h.respond(c, value, err)
}

// restoreCaptchaEnvironment 把当前进程环境配置保存为新版本。
func (h apiHandler) restoreCaptchaEnvironment(c *gin.Context) {
	var input struct {
		ConfigVersion *int64 `json:"configVersion"`
	}
	if !h.bind(c, &input) {
		return
	}
	if input.ConfigVersion == nil {
		fail(c, 422, "INVALID_INPUT", "请提供当前配置版本")
		return
	}
	value, err := h.app.RestoreCaptchaEnvironment(c.Request.Context(), *input.ConfigVersion, sessionOf(c).Hash)
	h.respond(c, value, err)
}

// testCaptcha 通过限频的独立挑战诊断当前表单。
func (h apiHandler) testCaptcha(c *gin.Context) {
	if !h.app.AllowRate("captcha-test:"+sessionOf(c).Hash, 10, time.Minute) {
		fail(c, 429, "RATE_LIMITED", "体验验证较频繁，请稍后重试")
		return
	}
	var input struct {
		Config  application.CaptchaSettingsInput `json:"config"`
		Captcha *captcha.Proof                   `json:"captcha"`
	}
	if !h.bind(c, &input) {
		return
	}
	value, err := h.app.TestCaptcha(c.Request.Context(), input.Config, input.Captcha, c.ClientIP(), c.GetString("requestId"))
	h.respond(c, value, err)
}

func captchaQuery(c *gin.Context) (application.CaptchaQuery, bool) {
	query := application.CaptchaQuery{Start: c.Query("start"), End: c.Query("end"), Provider: c.Query("provider"), Result: c.Query("result"), ActivityID: c.Query("activityId"), RequestID: c.Query("requestId"), JobID: c.Query("jobId"), Purpose: c.Query("purpose"), Interval: c.Query("interval")}
	for _, field := range []struct {
		name   string
		target *int
	}{{"page", &query.Page}, {"pageSize", &query.PageSize}} {
		if raw, exists := c.GetQuery(field.name); exists {
			value, err := strconv.Atoi(raw)
			if err != nil || value < 1 {
				fail(c, 422, "INVALID_INPUT", "分页参数不正确")
				return query, false
			}
			*field.target = value
		}
	}
	if raw, exists := c.GetQuery("includeTests"); exists {
		value, err := strconv.ParseBool(raw)
		if err != nil {
			fail(c, 422, "INVALID_INPUT", "统计筛选参数不正确")
			return query, false
		}
		query.IncludeTests = value
	}
	return query, true
}

// captchaRecords 分页查询持久化认证历史。
func (h apiHandler) captchaRecords(c *gin.Context) {
	query, ok := captchaQuery(c)
	if !ok {
		return
	}
	value, err := h.app.CaptchaRecords(c.Request.Context(), query)
	h.respond(c, value, err)
}

// captchaStats 聚合服务端认证次数、耗时及趋势。
func (h apiHandler) captchaStats(c *gin.Context) {
	query, ok := captchaQuery(c)
	if !ok {
		return
	}
	value, err := h.app.CaptchaStats(c.Request.Context(), query)
	h.respond(c, value, err)
}
