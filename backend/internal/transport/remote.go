package transport

import (
	"io"
	"net/http"
	"strings"
	"time"

	"ai-gallery/backend/internal/media"
	"github.com/gin-gonic/gin"
)

// serveAsset 按已授权媒体索引选择本地交付或短期对象链接跳转。
func (h apiHandler) serveAsset(c *gin.Context, asset media.Asset, admin bool, etag string) {
	variant := c.Query("variant")
	if variant == "" {
		variant = "display"
	}
	key := asset.DisplayPath
	switch variant {
	case "thumbnail":
		key = asset.ThumbnailPath
	case "original":
		key = asset.OriginalPath
	case "display":
	default:
		fail(c, 422, "INVALID_VARIANT", "图片版本不受支持")
		return
	}
	if asset.RemoteID != "" {
		link, err := h.app.MediaLink(c.Request.Context(), asset, variant, asset.ID+"."+media.FileExtension(asset.MIME), c.Query("download") == "1")
		if err != nil {
			h.respond(c, nil, err)
			return
		}
		// 签名调用期间管理员可能撤展或关闭活动，跳转前再校验一次当前业务权限。
		if strings.Contains(c.FullPath(), "/artworks/") {
			if _, err := h.app.Artwork(c.Request.Context(), c.Param("id"), admin); err != nil {
				h.respond(c, nil, err)
				return
			}
		}
		if !admin && strings.Contains(c.FullPath(), "/fallback/") {
			if _, err := h.app.Activity(c.Request.Context(), c.Query("activityId"), false); err != nil {
				h.respond(c, nil, err)
				return
			}
		}
		if !admin && strings.HasSuffix(c.FullPath(), "/qr") {
			if _, err := h.app.Activity(c.Request.Context(), c.Param("activityId"), false); err != nil {
				h.respond(c, nil, err)
				return
			}
		}
		c.Header("Cache-Control", "no-store")
		c.Header("Referrer-Policy", "no-referrer")
		c.Redirect(http.StatusFound, link.URL)
		return
	}
	if c.Query("download") == "1" {
		c.Header("Content-Disposition", `attachment; filename="`+asset.ID+"."+media.FileExtension(asset.MIME)+`"`)
	}
	h.serveMedia(c, key, admin, etag)
}

// artworkLinks 签发当前可见作品的短期直连下载链接。
func (h apiHandler) artworkLinks(c *gin.Context) {
	value, err := h.app.ArtworkLinks(c.Request.Context(), c.Param("id"), isAdmin(c))
	c.Header("Cache-Control", "no-store")
	h.respond(c, value, err)
}

// poster 创建或查询独立国内海报，写操作沿用匿名会话或管理员的 CSRF 校验。
func (h apiHandler) poster(c *gin.Context) {
	value, err := h.app.Poster(c.Request.Context(), c.Param("id"), isAdmin(c), c.Request.Method == "POST")
	c.Header("Cache-Control", "no-store")
	h.respond(c, value, err)
}

// mediaStatus 返回图片节点的脱敏可用性与海报支持情况。
func (h apiHandler) mediaStatus(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	h.respond(c, h.app.MediaStatus(c.Request.Context()), nil)
}

// uploadRemotePool 使用 multipart 流读取器，图片从请求直达国内节点，主节点只保存检查记录。
func (h apiHandler) uploadRemotePool(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, media.MaxImageBytes+(1<<20))
	reader, err := c.Request.MultipartReader()
	if err != nil {
		fail(c, 422, "INVALID_UPLOAD", "图片上传格式不正确")
		return
	}
	fields := map[string]string{}
	var asset media.Asset
	for parts := 0; parts < 12; parts++ {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			fail(c, 422, "INVALID_UPLOAD", "图片上传格式或大小不合适")
			return
		}
		if part.FormName() == "image" {
			if asset.ID != "" {
				part.Close()
				fail(c, 422, "INVALID_UPLOAD", "每次请选择一张图片")
				return
			}
			asset, err = h.app.UploadPoolAsset(c.Request.Context(), part)
			part.Close()
			if err != nil {
				h.respond(c, nil, err)
				return
			}
		} else {
			raw, readErr := io.ReadAll(io.LimitReader(part, 4097))
			part.Close()
			if readErr != nil || len(raw) > 4096 {
				fail(c, 422, "INVALID_UPLOAD", "素材说明过长")
				return
			}
			fields[part.FormName()] = string(raw)
		}
	}
	if fields["checked"] != "true" || strings.TrimSpace(fields["reason"]) == "" || asset.ID == "" {
		fail(c, 422, "POOL_REVIEW_REQUIRED", "请检查图片并填写检查依据")
		return
	}
	review := media.PoolReview{Allowed: true, CheckedBy: sessionOf(c).Hash, Method: "ADMIN_MATERIAL_REVIEW", PolicyVersion: "salon-v1", Reason: fields["reason"], CheckedAt: time.Now().UTC()}
	err = h.app.RegisterRemotePool(c.Request.Context(), asset, review)
	if err == nil {
		err = h.app.Audit(c.Request.Context(), sessionOf(c).Hash, "POOL_REGISTER", asset.ID, 1, fields["reason"])
	}
	if err == nil {
		h.logger.Info("素材已入库", "assetId", asset.ID, "requestId", c.GetString("requestId"))
	}
	base := "/api/admin/pool/" + asset.ID + "/image"
	h.respond(c, gin.H{"id": asset.ID, "mediaMode": "remote", "imageUrl": base, "thumbnailUrl": base + "?variant=thumbnail", "checked": true, "sha256": asset.SHA256, "width": asset.Width, "height": asset.Height, "review": review}, err)
}
