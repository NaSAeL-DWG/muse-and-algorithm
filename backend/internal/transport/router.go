package transport

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"ai-gallery/backend/internal/application"
	"ai-gallery/backend/internal/store"
	"github.com/gin-gonic/gin"
)

type activityResponse struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Status      string  `json:"status"`
	CreatedAt   string  `json:"createdAt"`
	EndedAt     *string `json:"endedAt"`
}

type handler struct {
	db         *sql.DB
	activities store.Activities
	logger     *slog.Logger
}

// NewRouter 组装公开 API，统一请求标识、错误响应和异常恢复。
func NewRouter(db *sql.DB, logger *slog.Logger, apps ...*application.App) *gin.Engine {
	if len(apps) > 0 {
		logger = apps[0].Logger()
	}
	router := gin.New()
	proxies, proxyErr := TrustedProxiesFromEnv()
	if proxyErr != nil {
		// 路由独立组装时也保持直连地址；服务启动入口会拒绝非法代理配置。
		logger.Error("可信代理配置无效", "errorCode", "TRUSTED_PROXIES_INVALID")
		proxies = nil
	}
	router.SetTrustedProxies(proxies)
	router.HandleMethodNotAllowed = true
	// 路径拼写差异也进入统一 JSON 错误处理，保留请求标识与缓存策略。
	router.RedirectTrailingSlash = false
	router.Use(func(c *gin.Context) {
		// 请求标识由服务端生成，避免客户端内容进入日志和响应头。
		requestID := rand.Text()
		c.Set("requestId", requestID)
		c.Header("X-Request-ID", requestID)
		c.Header("Cache-Control", "no-store")
		c.Next()
	})
	router.Use(func(c *gin.Context) {
		defer func() {
			if recovered := recover(); recovered != nil {
				// 不记录请求体和 panic 内容，避免未来带入参与者文本或凭据。
				logger.Error("请求处理异常", "requestId", c.GetString("requestId"))
				fail(c, http.StatusInternalServerError, "INTERNAL_ERROR", "服务暂时不可用")
			}
		}()
		c.Next()
	})
	h := handler{db: db, activities: store.Activities{DB: db}, logger: logger}
	router.GET("/api/health/live", h.live)
	router.GET("/api/health/ready", h.ready)
	if len(apps) > 0 {
		registerApplication(router, apps[0], logger)
	} else {
		router.GET("/api/activities/current", h.currentActivity)
		router.GET("/api/activities/:activityId", h.activityByID)
	}
	router.NoRoute(func(c *gin.Context) {
		fail(c, http.StatusNotFound, "NOT_FOUND", "请求的资源不存在")
	})
	router.NoMethod(func(c *gin.Context) {
		fail(c, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "请求方法不受支持")
	})
	return router
}

// live 返回进程存活状态，独立于数据库可用性。
func (h handler) live(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

// ready 检查当前数据库和结构版本是否可供 API 使用。
func (h handler) ready(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
	defer cancel()
	if err := store.CheckSchema(ctx, h.db); err != nil {
		fail(c, http.StatusServiceUnavailable, "NOT_READY", "服务尚未就绪")
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

// currentActivity 返回公开且开放中的活动，空场返回 404。
func (h handler) currentActivity(c *gin.Context) {
	activity, err := h.activities.Current(c.Request.Context())
	h.writeActivity(c, activity, err)
}

// activityByID 返回指定公开活动，已结束活动供历史入口只读展示。
func (h handler) activityByID(c *gin.Context) {
	activity, err := h.activities.PublicByID(c.Request.Context(), c.Param("activityId"))
	h.writeActivity(c, activity, err)
}

func (h handler) writeActivity(c *gin.Context, activity store.Activity, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		fail(c, http.StatusNotFound, "ACTIVITY_NOT_FOUND", "暂无可访问的活动")
		return
	}
	if err != nil {
		h.logger.Error("活动查询失败", "requestId", c.GetString("requestId"))
		fail(c, http.StatusInternalServerError, "INTERNAL_ERROR", "服务暂时不可用")
		return
	}
	c.JSON(http.StatusOK, activityResponse{
		ID: activity.ID, Name: activity.Name, Description: activity.Description,
		Status: activity.Status, CreatedAt: activity.CreatedAt, EndedAt: activity.EndedAt,
	})
}

func fail(c *gin.Context, status int, code, message string) {
	c.Set("errorCode", code)
	c.AbortWithStatusJSON(status, gin.H{"code": code, "message": message, "requestId": c.GetString("requestId")})
}
