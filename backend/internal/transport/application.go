package transport

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"ai-gallery/backend/internal/ai"
	"ai-gallery/backend/internal/application"
	"ai-gallery/backend/internal/media"
	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
)

type apiHandler struct {
	app    *application.App
	logger *slog.Logger
}

func registerApplication(router *gin.Engine, app *application.App, logger *slog.Logger) {
	h := apiHandler{app, logger}
	router.POST("/api/session", h.origin, h.session)
	router.POST("/api/admin/login", h.origin, h.login)
	router.GET("/api/admin/session", h.adminSession)
	router.GET("/api/activities/current", h.publicActivity)
	router.GET("/api/activities/:activityId", h.publicActivity)
	router.GET("/api/activities/:activityId/qr", h.qrImage)
	router.GET("/api/styles", h.styles)
	router.GET("/api/captcha/config", h.captchaConfig)
	router.GET("/api/artworks", h.artworks)
	router.GET("/api/artworks/:id", h.artwork)
	router.GET("/api/artworks/:id/image", h.artworkImage)
	router.GET("/api/artworks/:id/links", h.artworkLinks)
	router.GET("/api/artworks/:id/poster", h.poster)
	router.GET("/api/screen/sync", h.sync)
	router.GET("/api/screen/fallback", h.fallback)
	router.GET("/api/screen/fallback/:id/image", h.poolImage)
	router.GET("/ws", h.webSocket)
	participant := router.Group("/api", h.participant)
	participant.POST("/generations", h.submit)
	participant.GET("/generations", h.jobs)
	participant.GET("/generations/:id", h.job)
	participant.POST("/artworks/:id/display", h.display)
	participant.POST("/artworks/:id/poster", h.poster)
	admin := router.Group("/api/admin", h.admin)
	admin.POST("/logout", h.logout)
	admin.GET("/logs", h.logs)
	admin.GET("/logs/config", h.logConfig)
	admin.PUT("/logs/config", h.saveLogConfig)
	admin.GET("/media/status", h.mediaStatus)
	admin.GET("/captcha", h.captchaStatus)
	admin.GET("/captcha/config", h.captchaSettings)
	admin.PUT("/captcha/config", h.saveCaptchaSettings)
	admin.POST("/captcha/restore-env", h.restoreCaptchaEnvironment)
	admin.POST("/captcha/test", h.testCaptcha)
	admin.GET("/captcha/records", h.captchaRecords)
	admin.GET("/captcha/stats", h.captchaStats)
	admin.GET("/activities", h.activities)
	admin.POST("/activities", h.saveActivity)
	admin.PATCH("/activities/:activityId", h.saveActivity)
	admin.GET("/activities/:activityId/quota", h.activityQuota)
	admin.POST("/activities/:activityId/quota/reset", h.resetActivityQuota)
	admin.GET("/styles", h.styles)
	admin.POST("/styles", h.saveStyle)
	admin.PATCH("/styles/:id", h.saveStyle)
	admin.GET("/generations", h.jobs)
	admin.GET("/generations/:id", h.job)
	admin.POST("/generations/:id/resolve-unknown", h.resolveUnknown)
	admin.POST("/generations/:id/recover-result", h.recoverResult)
	admin.GET("/artworks", h.artworks)
	admin.GET("/artworks/:id", h.artwork)
	admin.GET("/artworks/:id/image", h.artworkImage)
	admin.GET("/artworks/:id/links", h.artworkLinks)
	admin.GET("/artworks/:id/poster", h.poster)
	admin.POST("/artworks/:id/poster", h.poster)
	admin.POST("/artworks/:id/:action", h.manageArtwork)
	admin.GET("/moderation/config", h.config)
	admin.PUT("/moderation/config", h.saveConfig)
	admin.POST("/moderation/config/models", h.discoverModels)
	admin.POST("/moderation/config/test", h.testConfig)
	admin.POST("/moderation/config/activate", h.activateConfig)
	admin.GET("/generation/config", h.config)
	admin.PUT("/generation/config", h.saveConfig)
	admin.POST("/generation/config/models", h.discoverModels)
	admin.POST("/generation/config/test", h.testConfig)
	admin.POST("/generation/config/activate", h.activateConfig)
	admin.GET("/moderation/keywords", h.keywords)
	admin.PUT("/moderation/keywords", h.saveKeywords)
	admin.POST("/moderation/keywords/test", h.testKeywords)
	admin.GET("/moderation/records", h.runs)
	admin.POST("/moderation/runs", h.review)
	admin.GET("/moderation/runs/:id", h.run)
	admin.GET("/pool", h.pool)
	admin.GET("/pool/:id/image", h.adminPoolImage)
	admin.POST("/pool", h.uploadPool)
	admin.GET("/emergency", h.emergency)
	admin.POST("/emergency", h.emergency)
	admin.GET("/actions", h.actions)
	admin.GET("/activities/:activityId/export", h.export)
	admin.POST("/activities/:activityId/archive", h.archive)
}
func (h apiHandler) respond(c *gin.Context, value any, err error) {
	if err != nil {
		var apiError *application.APIError
		if errors.As(err, &apiError) {
			if apiError.Details != nil || apiError.Status >= 500 {
				h.app.LogServiceError("接口处理失败", err, "requestId", c.GetString("requestId"), "errorCode", apiError.Code)
			}
			// 诊断信息仅随已认证后台响应公开，参与者沿用统一错误结构。
			if apiError.Details != nil && isAdmin(c) && sessionOf(c).Role == "ADMIN" {
				c.Set("errorCode", apiError.Code)
				c.AbortWithStatusJSON(apiError.Status, gin.H{"code": apiError.Code, "message": apiError.Message, "requestId": c.GetString("requestId"), "details": apiError.Details})
			} else {
				fail(c, apiError.Status, apiError.Code, apiError.Message)
			}
		} else {
			h.app.LogServiceError("接口处理失败", err, "requestId", c.GetString("requestId"))
			fail(c, 500, "INTERNAL_ERROR", "服务暂时不可用")
		}
		return
	}
	c.JSON(http.StatusOK, value)
}
func (h apiHandler) bind(c *gin.Context, target any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2<<20)
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		fail(c, 422, "INVALID_INPUT", "请求字段或格式不正确")
		return false
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		fail(c, 422, "INVALID_INPUT", "请求包含多余内容")
		return false
	}
	return true
}
func isWrite(c *gin.Context) bool {
	return c.Request.Method != "GET" && c.Request.Method != "HEAD" && c.Request.Method != "OPTIONS"
}
func isAdmin(c *gin.Context) bool { return strings.HasPrefix(c.Request.URL.Path, "/api/admin/") }
func sessionOf(c *gin.Context) application.Session {
	value, _ := c.Get("identity")
	session, _ := value.(application.Session)
	return session
}

// origin 对Cookie写入与WebSocket连接执行精确同源检查。
func (h apiHandler) origin(c *gin.Context) {
	origin := c.GetHeader("Origin")
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.User != nil {
		fail(c, 403, "ORIGIN_FORBIDDEN", "请求来源不受支持")
		return
	}
	allowed := parsed.Host == c.Request.Host
	if configured := os.Getenv("GALLERY_ALLOWED_ORIGINS"); configured != "" {
		allowed = false
		for _, value := range strings.Split(configured, ",") {
			if strings.TrimSpace(value) == origin {
				allowed = true
			}
		}
	}
	if !allowed {
		fail(c, 403, "ORIGIN_FORBIDDEN", "请求来源不受支持")
		return
	}
}
func (h apiHandler) identity(c *gin.Context, role, cookie string) {
	token, _ := c.Cookie(cookie)
	session, err := h.app.Authenticate(c.Request.Context(), token)
	if err != nil || session.Role != role {
		fail(c, 401, "UNAUTHENTICATED", "请先建立会话或登录")
		return
	}
	if isWrite(c) {
		h.origin(c)
		if c.IsAborted() {
			return
		}
		if subtle.ConstantTimeCompare([]byte(session.CSRF), []byte(c.GetHeader("X-CSRF-Token"))) != 1 {
			fail(c, 403, "CSRF_INVALID", "页面验证已失效，请刷新后重试")
			return
		}
	}
	c.Set("identity", session)
	c.Next()
}

// participant 保护匿名参与者的任务与写操作。
func (h apiHandler) participant(c *gin.Context) { h.identity(c, "PARTICIPANT", "gallery_session") }

// admin 保护所有管理资源和写操作。
func (h apiHandler) admin(c *gin.Context) { h.identity(c, "ADMIN", "gallery_admin") }
func setCookie(c *gin.Context, name, value string, maxAge int) {
	http.SetCookie(c.Writer, &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true, Secure: os.Getenv("GALLERY_COOKIE_SECURE") == "true" || c.Request.TLS != nil, SameSite: http.SameSiteStrictMode})
}

// session 签发可恢复任务的匿名Cookie与CSRF令牌。
func (h apiHandler) session(c *gin.Context) {
	existing, _ := c.Cookie("gallery_session")
	token, session, err := h.app.Session(c.Request.Context(), existing)
	if err != nil {
		h.respond(c, nil, err)
		return
	}
	setCookie(c, "gallery_session", token, 365*24*3600)
	c.JSON(200, gin.H{"csrfToken": session.CSRF})
}

// login 使用独立管理员密码签发短期会话。
func (h apiHandler) login(c *gin.Context) {
	var input struct {
		Password string `json:"password"`
	}
	if !h.bind(c, &input) {
		return
	}
	token, session, err := h.app.Login(c.Request.Context(), input.Password, c.ClientIP())
	if err != nil {
		h.logger.Warn("管理员登录失败", "requestId", c.GetString("requestId"))
		h.respond(c, nil, err)
		return
	}
	if err := h.app.Audit(c.Request.Context(), session.Hash, "ADMIN_LOGIN", "session", 0, ""); err != nil {
		h.respond(c, nil, err)
		return
	}
	setCookie(c, "gallery_admin", token, 12*3600)
	h.logger.Info("管理员登录成功", "requestId", c.GetString("requestId"))
	c.JSON(200, gin.H{"csrfToken": session.CSRF})
}

// adminSession 恢复后台登录状态和当前CSRF令牌。
func (h apiHandler) adminSession(c *gin.Context) {
	token, _ := c.Cookie("gallery_admin")
	session, err := h.app.Authenticate(c.Request.Context(), token)
	if err != nil || session.Role != "ADMIN" {
		c.JSON(200, gin.H{"authenticated": false, "csrfToken": ""})
		return
	}
	c.JSON(200, gin.H{"authenticated": true, "csrfToken": session.CSRF})
}

// logout 使当前管理员会话立即失效。
func (h apiHandler) logout(c *gin.Context) {
	err := h.app.Logout(c.Request.Context(), sessionOf(c))
	if err == nil {
		err = h.app.Audit(c.Request.Context(), sessionOf(c).Hash, "ADMIN_LOGOUT", "session", 0, "")
	}
	setCookie(c, "gallery_admin", "", -1)
	if err == nil {
		h.logger.Info("管理员退出", "requestId", c.GetString("requestId"))
	}
	h.respond(c, gin.H{"ok": true}, err)
}

// publicActivity 返回当前或指定的可见活动。
func (h apiHandler) publicActivity(c *gin.Context) {
	id := c.Param("activityId")
	if id == "" {
		id = "current"
	}
	value, err := h.app.Activity(c.Request.Context(), id, false)
	h.respond(c, value, err)
}

// activities 列出管理员可见的所有活动。
func (h apiHandler) activities(c *gin.Context) {
	items, err := h.app.Activities(c.Request.Context())
	h.respond(c, gin.H{"items": items}, err)
}

// saveActivity 保存活动资料、开放状态及历史公开设置。
func (h apiHandler) saveActivity(c *gin.Context) {
	var input application.ActivityInput
	if !h.bind(c, &input) {
		return
	}
	value, err := h.app.SaveActivity(c.Request.Context(), c.Param("activityId"), input, sessionOf(c).Hash)
	if err == nil {
		h.logger.Info("活动配置已保存", "activityId", value.ID, "requestId", c.GetString("requestId"))
	}
	h.respond(c, value, err)
}

// styles 按调用身份列出可选画风或后台画风配置。
func (h apiHandler) styles(c *gin.Context) {
	items, err := h.app.Styles(c.Request.Context(), c.Query("activityId"), isAdmin(c))
	h.respond(c, gin.H{"items": items}, err)
}

// saveStyle 保存版本化任务使用的画风模板。
func (h apiHandler) saveStyle(c *gin.Context) {
	var input application.StyleInput
	if !h.bind(c, &input) {
		return
	}
	value, err := h.app.SaveStyle(c.Request.Context(), c.Param("id"), input, sessionOf(c).Hash)
	if err == nil {
		h.logger.Info("画风配置已保存", "activityId", value.ActivityID, "requestId", c.GetString("requestId"))
	}
	h.respond(c, value, err)
}

// submit 只负责受理持久化任务，处理由应用生命周期工作池接续。
func (h apiHandler) submit(c *gin.Context) {
	if !h.app.AllowRate("generation:"+c.ClientIP(), 60, time.Minute) {
		fail(c, 429, "RATE_LIMITED", "提交较频繁，请稍后重试")
		return
	}
	var input application.GenerationInput
	if !h.bind(c, &input) {
		return
	}
	id, err := h.app.Submit(c.Request.Context(), sessionOf(c), c.GetHeader("Idempotency-Key"), input, c.ClientIP(), c.GetString("requestId"))
	if err != nil {
		h.respond(c, nil, err)
		return
	}
	job, err := h.app.Job(c.Request.Context(), id, sessionOf(c).Hash, false)
	if err != nil {
		h.respond(c, nil, err)
		return
	}
	result := gin.H{"jobId": id}
	if job.QuotaFallback != "" {
		result["quotaFallback"] = job.QuotaFallback
		result["notice"] = job.Notice
	}
	c.JSON(202, result)
}

// job 只向任务所有者或管理员返回处理状态。
func (h apiHandler) job(c *gin.Context) {
	value, err := h.app.Job(c.Request.Context(), c.Param("id"), sessionOf(c).Hash, isAdmin(c))
	h.respond(c, value, err)
}

// jobs 恢复个人任务历史或查询后台任务。
func (h apiHandler) jobs(c *gin.Context) {
	items, next, err := h.app.Jobs(c.Request.Context(), c.Query("activityId"), c.Query("status"), c.Query("cursor"), sessionOf(c).Hash, isAdmin(c))
	h.respond(c, page(items, next), err)
}

// artworks 查询公开馆藏或后台作品状态。
func (h apiHandler) artworks(c *gin.Context) {
	items, next, err := h.app.Artworks(c.Request.Context(), c.Query("activityId"), c.Query("status"), c.Query("cursor"), isAdmin(c))
	h.respond(c, page(items, next), err)
}

// artwork 读取单件作品的当前状态。
func (h apiHandler) artwork(c *gin.Context) {
	item, err := h.app.Artwork(c.Request.Context(), c.Param("id"), isAdmin(c))
	h.respond(c, item, err)
}
func page(items any, next string) gin.H {
	result := gin.H{"items": items}
	if next != "" {
		result["nextCursor"] = next
	}
	return result
}

// artworkImage 在校验最新公开状态后交付私有媒体，支持Nginx内部传输。
func (h apiHandler) artworkImage(c *gin.Context) {
	art, err := h.app.Artwork(c.Request.Context(), c.Param("id"), isAdmin(c))
	if err != nil {
		h.respond(c, nil, err)
		return
	}
	h.serveAsset(c, art.Asset, isAdmin(c), art.Asset.SHA256+":"+strconv.FormatInt(art.StateVersion, 10)+":"+c.Query("variant"))
}
func (h apiHandler) serveMedia(c *gin.Context, key string, admin bool, etag string) {
	filename, err := h.app.Media.Path(key)
	if err != nil {
		fail(c, 404, "NOT_FOUND", "图片不可访问")
		return
	}
	if admin {
		c.Header("Cache-Control", "no-store")
	} else {
		c.Header("Cache-Control", "no-cache, must-revalidate")
		tag := `"` + etag + `"`
		c.Header("ETag", tag)
		if c.GetHeader("If-None-Match") == tag {
			c.Status(304)
			return
		}
	}
	c.Header("X-Content-Type-Options", "nosniff")
	if prefix := os.Getenv("GALLERY_ACCEL_PREFIX"); prefix != "" {
		c.Header("X-Accel-Redirect", strings.TrimRight(prefix, "/")+"/"+key)
		if strings.HasSuffix(filename, ".png") {
			c.Header("Content-Type", "image/png")
		} else if strings.HasSuffix(filename, ".webp") {
			c.Header("Content-Type", "image/webp")
		} else {
			c.Header("Content-Type", "image/jpeg")
		}
		c.Status(200)
		return
	}
	c.File(filename)
}

// manageArtwork 提供撤展、误撤恢复与幂等重新揭幕。
func (h apiHandler) manageArtwork(c *gin.Context) {
	var input struct {
		Reason          string `json:"reason"`
		ExpectedVersion int64  `json:"expectedVersion"`
	}
	if !h.bind(c, &input) {
		return
	}
	value, err := h.app.ManageArtwork(c.Request.Context(), c.Param("id"), c.Param("action"), input.Reason, c.GetHeader("Idempotency-Key"), input.ExpectedVersion, sessionOf(c).Hash)
	if err == nil {
		h.logger.Info("作品管理完成", "artworkId", c.Param("id"), "action", strings.ToUpper(c.Param("action")), "status", value.Status, "requestId", c.GetString("requestId"))
	}
	h.respond(c, value, err)
}

// display 记录大屏真实采用的揭幕或直接入墙方式。
func (h apiHandler) display(c *gin.Context) {
	var input struct {
		Mode            string `json:"mode"`
		ExpectedVersion int64  `json:"expectedVersion"`
	}
	if !h.bind(c, &input) {
		return
	}
	err := h.app.Display(c.Request.Context(), c.Param("id"), input.Mode, input.ExpectedVersion)
	h.respond(c, gin.H{"ok": true}, err)
}

// sync 返回与游标一致的画廊快照或增量事件。
func (h apiHandler) sync(c *gin.Context) {
	value, err := h.app.Sync(c.Request.Context(), c.Query("activityId"), c.Query("cursor"))
	h.respond(c, value, err)
}
func configKind(c *gin.Context) string {
	if strings.Contains(c.FullPath(), "/generation/") {
		return "GENERATION"
	}
	return "MODERATION"
}

// config 返回脱敏生效配置及草稿。
func (h apiHandler) config(c *gin.Context) {
	value, err := h.app.ConfigView(c.Request.Context(), configKind(c))
	h.respond(c, value, err)
}

// saveConfig 保存配置草稿并使旧草稿测试结果失效。
func (h apiHandler) saveConfig(c *gin.Context) {
	input := map[string]json.RawMessage{}
	if !h.bind(c, &input) {
		return
	}
	version, err := h.app.SaveConfig(c.Request.Context(), configKind(c), input, sessionOf(c).Hash)
	if err == nil {
		h.logger.Info("配置草稿已保存", "configKind", configKind(c), "configVersion", version, "requestId", c.GetString("requestId"))
	}
	h.respond(c, gin.H{"draftVersion": version}, err)
}

// discoverModels 使用当前表单和版本绑定的服务端凭据查询供应商模型。
func (h apiHandler) discoverModels(c *gin.Context) {
	var input application.ModelDiscoveryInput
	if !h.bind(c, &input) {
		return
	}
	items, err := h.app.DiscoverModels(c.Request.Context(), configKind(c), input)
	h.respond(c, gin.H{"items": items}, err)
}

// testConfig 使用固定样例检查草稿连接、视觉和结构化结果。
func (h apiHandler) testConfig(c *gin.Context) {
	var input struct {
		DraftVersion int64 `json:"draftVersion"`
	}
	if !h.bind(c, &input) {
		return
	}
	tested, err := h.app.TestConfig(c.Request.Context(), configKind(c), input.DraftVersion)
	result := "PASS"
	if err != nil {
		result = "FAILED"
	}
	auditErr := h.app.Audit(c.Request.Context(), sessionOf(c).Hash, "CONFIG_TEST", configKind(c), input.DraftVersion, result)
	if err == nil {
		err = auditErr
	}
	if err != nil {
		h.app.LogServiceError("配置能力测试完成", err, "configKind", configKind(c), "configVersion", input.DraftVersion, "requestId", c.GetString("requestId"))
	} else {
		h.logger.Info("配置能力测试完成", "configKind", configKind(c), "configVersion", input.DraftVersion, "requestId", c.GetString("requestId"))
	}
	h.respond(c, gin.H{"tested": tested}, err)
}

// activateConfig 校验当前版本后激活不可变配置。
func (h apiHandler) activateConfig(c *gin.Context) {
	var input struct {
		DraftVersion          int64 `json:"draftVersion"`
		ExpectedActiveVersion int64 `json:"expectedActiveVersion"`
	}
	if !h.bind(c, &input) {
		return
	}
	value, err := h.app.ActivateConfig(c.Request.Context(), configKind(c), input.DraftVersion, input.ExpectedActiveVersion, sessionOf(c).Hash)
	if err != nil {
		h.respond(c, nil, err)
		return
	}
	c.JSON(200, gin.H{"active": value, "configVersion": input.DraftVersion})
	h.logger.Info("配置已激活", "configKind", configKind(c), "configVersion", input.DraftVersion, "requestId", c.GetString("requestId"))
}

// keywords 查询当前或指定不可变词库。
func (h apiHandler) keywords(c *gin.Context) {
	version, _ := strconv.ParseInt(c.Query("version"), 10, 64)
	value, err := h.app.Keywords(c.Request.Context(), version)
	h.respond(c, value, err)
}

// saveKeywords 保存词条、来源许可与归一化版本。
func (h apiHandler) saveKeywords(c *gin.Context) {
	var input struct {
		application.KeywordConfig
		ExpectedVersion int64 `json:"expectedVersion"`
	}
	if !h.bind(c, &input) {
		return
	}
	value, err := h.app.SaveKeywords(c.Request.Context(), input.KeywordConfig, input.ExpectedVersion, sessionOf(c).Hash)
	if err == nil {
		h.logger.Info("关键词配置已保存", "requestId", c.GetString("requestId"))
	}
	h.respond(c, value, err)
}

// testKeywords 用指定词库检查样例，不修改任务和判定。
func (h apiHandler) testKeywords(c *gin.Context) {
	var input struct {
		Text    string `json:"text"`
		Version int64  `json:"version"`
	}
	if !h.bind(c, &input) {
		return
	}
	cfg, err := h.app.Keywords(c.Request.Context(), input.Version)
	if err != nil {
		h.respond(c, nil, err)
		return
	}
	matched, matches := ai.CheckKeywordList(input.Text, cfg.Terms)
	h.respond(c, gin.H{"matched": matched, "matches": matches, "normalized": ai.NormalizeKeyword(input.Text)}, nil)
}

// runs 分页查询审核结论、调用错误与每次尝试。
func (h apiHandler) runs(c *gin.Context) {
	items, next, err := h.app.Runs(c.Request.Context(), c.Query("activityId"), c.Query("checkKind"), c.Query("verdict"), c.Query("cursor"))
	h.respond(c, page(items, next), err)
}

// run 查询一次检查或显式复审的当前结果。
func (h apiHandler) run(c *gin.Context) {
	value, err := h.app.Run(c.Request.Context(), c.Param("id"))
	h.respond(c, value, err)
}

// review 发起使用当前配置的自动输入或输出复审。
func (h apiHandler) review(c *gin.Context) {
	var input application.ReviewInput
	if !h.bind(c, &input) {
		return
	}
	id, err := h.app.Review(c.Request.Context(), input, c.GetHeader("Idempotency-Key"), sessionOf(c).Hash)
	if err != nil {
		h.respond(c, nil, err)
		return
	}
	c.JSON(202, gin.H{"runId": id})
}

// resolveUnknown 记录供应商已确认未生成的依据后释放占位。
func (h apiHandler) resolveUnknown(c *gin.Context) {
	var input struct {
		ExpectedVersion int64  `json:"expectedVersion"`
		Reason          string `json:"reason"`
	}
	if !h.bind(c, &input) {
		return
	}
	h.respond(c, gin.H{"ok": true}, h.app.ResolveUnknown(c.Request.Context(), c.Param("id"), input.Reason, input.ExpectedVersion, sessionOf(c).Hash))
}

// recoverResult 重新下载已知结果地址并接续原任务的自动后审。
func (h apiHandler) recoverResult(c *gin.Context) {
	var input struct {
		ExpectedVersion int64  `json:"expectedVersion"`
		Reason          string `json:"reason"`
	}
	if !h.bind(c, &input) {
		return
	}
	if err := h.app.RecoverResult(c.Request.Context(), c.Param("id"), input.Reason, input.ExpectedVersion, sessionOf(c).Hash); err != nil {
		h.respond(c, nil, err)
		return
	}
	c.JSON(202, gin.H{"jobId": c.Param("id")})
}

// pool 列出仅管理员可见的已检查本地素材。
func (h apiHandler) pool(c *gin.Context) {
	items, err := h.app.ListPool(c.Request.Context())
	result := []gin.H{}
	for _, item := range items {
		base := "/api/admin/pool/" + item.Asset.ID + "/image"
		result = append(result, gin.H{"id": item.Asset.ID, "mediaMode": h.app.MediaMode(), "imageUrl": base, "thumbnailUrl": base + "?variant=thumbnail", "checked": true, "sha256": item.Asset.SHA256, "review": item.Review})
	}
	h.respond(c, gin.H{"items": result}, err)
}

// adminPoolImage 支持草稿活动配置阶段预览已检查素材。
func (h apiHandler) adminPoolImage(c *gin.Context) {
	items, err := h.app.ListPool(c.Request.Context())
	if err != nil {
		h.respond(c, nil, err)
		return
	}
	for _, item := range items {
		if item.Asset.ID == c.Param("id") {
			h.serveAsset(c, item.Asset, true, "")
			return
		}
	}
	fail(c, 404, "NOT_FOUND", "素材不存在")
}

// uploadPool 在管理员提供预先检查依据后登记活动素材。
func (h apiHandler) uploadPool(c *gin.Context) {
	if h.app.MediaMode() == "remote" {
		h.uploadRemotePool(c)
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, media.MaxImageBytes+1<<20)
	if err := c.Request.ParseMultipartForm(media.MaxImageBytes + 1<<20); err != nil {
		fail(c, 422, "INVALID_UPLOAD", "图片上传格式或大小不合适")
		return
	}
	if c.PostForm("checked") != "true" || strings.TrimSpace(c.PostForm("reason")) == "" {
		fail(c, 422, "POOL_REVIEW_REQUIRED", "请先检查图片并填写检查依据")
		return
	}
	file, _, err := c.Request.FormFile("image")
	if err != nil {
		fail(c, 422, "INVALID_UPLOAD", "请选择图片")
		return
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, media.MaxImageBytes+1))
	if err != nil {
		h.respond(c, nil, err)
		return
	}
	asset, err := h.app.Media.RegisterPool(c.Request.Context(), raw, media.PoolReview{Allowed: true, CheckedBy: sessionOf(c).Hash, Method: "ADMIN_MATERIAL_REVIEW", PolicyVersion: "salon-v1", Reason: c.PostForm("reason"), CheckedAt: time.Now().UTC()})
	if err == nil {
		err = h.app.Audit(c.Request.Context(), sessionOf(c).Hash, "POOL_REGISTER", asset.ID, 1, c.PostForm("reason"))
	}
	if err == nil {
		h.logger.Info("素材已入库", "assetId", asset.ID, "requestId", c.GetString("requestId"))
	}
	h.respond(c, asset, err)
}

// fallback 为离线展示提供预先检查素材的同源访问链接。
func (h apiHandler) fallback(c *gin.Context) {
	if _, err := h.app.Activity(c.Request.Context(), c.Query("activityId"), false); err != nil {
		h.respond(c, nil, err)
		return
	}
	items, err := h.app.ListPool(c.Request.Context())
	result := []gin.H{}
	for _, item := range items {
		base := "/api/screen/fallback/" + item.Asset.ID + "/image?activityId=" + url.QueryEscape(c.Query("activityId"))
		result = append(result, gin.H{"id": item.Asset.ID, "mediaMode": h.app.MediaMode(), "imageUrl": base, "thumbnailUrl": base + "&variant=thumbnail"})
	}
	h.respond(c, gin.H{"items": result}, err)
}

// poolImage 只交付预先检查素材，并校验活动仍可公开访问。
func (h apiHandler) poolImage(c *gin.Context) {
	if _, err := h.app.Activity(c.Request.Context(), c.Query("activityId"), false); err != nil {
		h.respond(c, nil, err)
		return
	}
	items, err := h.app.ListPool(c.Request.Context())
	if err != nil {
		h.respond(c, nil, err)
		return
	}
	for _, item := range items {
		if item.Asset.ID == c.Param("id") {
			h.serveAsset(c, item.Asset, false, item.Asset.SHA256)
			return
		}
	}
	fail(c, 404, "NOT_FOUND", "素材不存在")
}

// emergency 读取或原子切换应急预设与恢复点。
func (h apiHandler) emergency(c *gin.Context) {
	if c.Request.Method == "GET" {
		value, err := h.app.ReadState(c.Request.Context())
		h.respond(c, value, err)
		return
	}
	var input struct {
		Enabled bool `json:"enabled"`
	}
	if !h.bind(c, &input) {
		return
	}
	value, err := h.app.Emergency(c.Request.Context(), input.Enabled, sessionOf(c).Hash)
	h.respond(c, value, err)
}

// actions 分页读取管理操作记录。
func (h apiHandler) actions(c *gin.Context) {
	cursor, _ := strconv.ParseInt(c.Query("cursor"), 10, 64)
	items, next, err := h.app.Actions(c.Request.Context(), cursor)
	h.respond(c, page(items, next), err)
}

// logs 返回受管理员会话保护的进程内日志增量。
func (h apiHandler) logs(c *gin.Context) {
	limit := 200
	if values, exists := c.Request.URL.Query()["limit"]; exists {
		if len(values) != 1 {
			fail(c, 422, "INVALID_INPUT", "日志读取条数应为1到500")
			return
		}
		parsed, err := strconv.Atoi(values[0])
		if err != nil || parsed < 1 || parsed > 500 {
			fail(c, 422, "INVALID_INPUT", "日志读取条数应为1到500")
			return
		}
		limit = parsed
	}
	value, err := h.app.Logs(c.Query("after"), limit)
	h.respond(c, value, err)
}

// export 输出不含凭据的活动留档附件。
func (h apiHandler) export(c *gin.Context) {
	value, err := h.app.Export(c.Request.Context(), c.Param("activityId"))
	if err == nil {
		err = h.app.Audit(c.Request.Context(), sessionOf(c).Hash, "EXPORT", c.Param("activityId"), 0, "")
	}
	c.Header("Content-Disposition", `attachment; filename="activity-export.json"`)
	h.respond(c, value, err)
}

// archive 整理已结束活动媒体与索引，历史公开规则保持生效。
func (h apiHandler) archive(c *gin.Context) {
	var input struct {
		ExpectedVersion int64  `json:"expectedVersion"`
		Reason          string `json:"reason"`
	}
	if !h.bind(c, &input) {
		return
	}
	id, err := h.app.Archive(c.Request.Context(), c.Param("activityId"), input.Reason, sessionOf(c).Hash, input.ExpectedVersion)
	h.respond(c, gin.H{"archiveId": id}, err)
}

// qrImage 验证活动后交付上传二维码；远程部署的外部二维码直接跳转到既有 CDN。
func (h apiHandler) qrImage(c *gin.Context) {
	activity, err := h.app.Activity(c.Request.Context(), c.Param("activityId"), false)
	if err != nil {
		h.respond(c, nil, err)
		return
	}
	if activity.QRAssetID != "" {
		asset, err := h.app.QRAsset(c.Request.Context(), activity.QRAssetID)
		if err != nil {
			h.respond(c, nil, err)
			return
		}
		h.serveAsset(c, asset, false, asset.SHA256)
		return
	}
	parsed, err := url.Parse(activity.QRURL)
	if err != nil || parsed.Hostname() == "" {
		fail(c, 404, "NOT_FOUND", "活动尚未配置二维码")
		return
	}
	if h.app.MediaMode() == "remote" {
		c.Header("Cache-Control", "no-store")
		c.Redirect(http.StatusFound, activity.QRURL)
		return
	}
	raw, mime, err := media.Download(c.Request.Context(), activity.QRURL, media.DownloadOptions{AllowedHosts: []string{parsed.Host}, Timeout: 10 * time.Second, AllowHTTP: os.Getenv("GALLERY_ALLOW_HTTP") == "true"})
	if err != nil {
		fail(c, 422, "QR_UNAVAILABLE", "活动二维码暂不可用")
		return
	}
	c.Header("Cache-Control", "no-cache, must-revalidate")
	c.Data(200, mime, raw)
}

// webSocket 按服务端身份分配事件组，有界队列与HTTP同步共同保证恢复。
func (h apiHandler) webSocket(c *gin.Context) {
	h.origin(c)
	if c.IsAborted() {
		return
	}
	activityID := c.Query("activityId")
	token, _ := c.Cookie("gallery_admin")
	session, err := h.app.Authenticate(c.Request.Context(), token)
	admin := err == nil && session.Role == "ADMIN"
	if !admin {
		if _, err := h.app.Activity(c.Request.Context(), activityID, false); err != nil {
			h.respond(c, nil, err)
			return
		}
	}
	// coder先写101再劫持连接，底层Hijack保留Gin的响应状态并兼容这一顺序。
	rawWriter := http.ResponseWriter(c.Writer)
	if unwrapper, ok := rawWriter.(interface{ Unwrap() http.ResponseWriter }); ok {
		rawWriter = unwrapper.Unwrap()
	}
	writer := webSocketResponseWriter{ResponseWriter: c.Writer, underlying: rawWriter}
	connection, err := websocket.Accept(writer, c.Request, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer connection.CloseNow()
	connection.SetReadLimit(1024)
	ctx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()
	go func() {
		defer cancel()
		for {
			if _, _, err := connection.Read(ctx); err != nil {
				return
			}
		}
	}()
	events, unsubscribe := h.app.Subscribe(activityID, admin)
	defer unsubscribe()
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case event, ok := <-events:
			if !ok {
				return
			}
			if admin {
				identity, err := h.app.Authenticate(ctx, token)
				if err != nil || identity.Role != "ADMIN" {
					connection.Close(websocket.StatusPolicyViolation, "管理员会话已失效")
					return
				}
			}
			if !admin {
				if _, err := h.app.Activity(ctx, activityID, false); err != nil {
					writeCtx, writeCancel := context.WithTimeout(ctx, 5*time.Second)
					connection.Write(writeCtx, websocket.MessageText, []byte(mustJSON(gin.H{"type": "activity:hidden", "activityId": activityID})))
					writeCancel()
					connection.Close(websocket.StatusPolicyViolation, "活动已关闭公开访问")
					return
				}
			}
			writeCtx, writeCancel := context.WithTimeout(ctx, 5*time.Second)
			err := connection.Write(writeCtx, websocket.MessageText, []byte(mustJSON(event)))
			writeCancel()
			if err != nil {
				return
			}
		case <-ticker.C:
			if admin {
				identity, err := h.app.Authenticate(ctx, token)
				if err != nil || identity.Role != "ADMIN" {
					connection.Close(websocket.StatusPolicyViolation, "管理员会话已失效")
					return
				}
			}
			if !admin {
				if _, err := h.app.Activity(ctx, activityID, false); err != nil {
					connection.Close(websocket.StatusPolicyViolation, "活动已关闭公开访问")
					return
				}
			}
			pingCtx, pingCancel := context.WithTimeout(ctx, 5*time.Second)
			err := connection.Ping(pingCtx)
			pingCancel()
			if err != nil {
				return
			}
		}
	}
}

type webSocketResponseWriter struct {
	gin.ResponseWriter
	underlying http.ResponseWriter
}

func (w webSocketResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(w.underlying).Hijack()
}
func mustJSON(value any) string { data, _ := json.Marshal(value); return string(data) }
