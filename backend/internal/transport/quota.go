package transport

import "github.com/gin-gonic/gin"

// activityQuota 仅向管理员返回当前活动的生图余额与在途预占。
func (h apiHandler) activityQuota(c *gin.Context) {
	value, err := h.app.ActivityQuota(c.Request.Context(), c.Param("activityId"))
	h.respond(c, value, err)
}

// resetActivityQuota 校验独立额度版本后补满配置额度。
func (h apiHandler) resetActivityQuota(c *gin.Context) {
	var input struct {
		ExpectedVersion int64 `json:"expectedVersion"`
	}
	if !h.bind(c, &input) {
		return
	}
	value, err := h.app.ResetActivityQuota(c.Request.Context(), c.Param("activityId"), input.ExpectedVersion, sessionOf(c).Hash)
	if err == nil {
		h.logger.Info("生图配额已补给", "activityId", c.Param("activityId"), "requestId", c.GetString("requestId"))
	}
	h.respond(c, value, err)
}
