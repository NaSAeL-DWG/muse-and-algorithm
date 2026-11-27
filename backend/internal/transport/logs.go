package transport

import "github.com/gin-gonic/gin"

// logConfig 返回管理员文件日志保存意图、实际写入状态与固定容量。
func (h apiHandler) logConfig(c *gin.Context) {
	c.JSON(200, h.app.LogConfig())
}

// saveLogConfig 持久化文件保存开关，目录与容量由服务端固定。
func (h apiHandler) saveLogConfig(c *gin.Context) {
	var input struct {
		FileEnabled *bool `json:"fileEnabled"`
	}
	if !h.bind(c, &input) {
		return
	}
	if input.FileEnabled == nil {
		fail(c, 422, "INVALID_INPUT", "请提供文件日志开关")
		return
	}
	value, err := h.app.SaveLogConfig(c.Request.Context(), *input.FileEnabled, sessionOf(c).Hash)
	h.respond(c, value, err)
}
