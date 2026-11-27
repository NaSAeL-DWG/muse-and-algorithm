package application

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"ai-gallery/backend/internal/ai"
	"ai-gallery/backend/internal/domestic"
	"ai-gallery/backend/internal/media"
)

// QRAsset 读取已检查图库或活动二维码的对象索引。
func (a *App) QRAsset(ctx context.Context, id string) (media.Asset, error) {
	if a.options.Node == nil {
		items, err := a.Media.ListPool(ctx)
		if err != nil {
			return media.Asset{}, err
		}
		for _, item := range items {
			if item.Asset.ID == id {
				return item.Asset, nil
			}
		}
		return media.Asset{}, problem(404, "QR_ASSET_NOT_FOUND", "请选择已检查的二维码素材")
	}
	var raw string
	if err := a.DB.QueryRowContext(ctx, `SELECT asset_json FROM remote_media WHERE id=? AND kind IN ('POOL','QR')`, id).Scan(&raw); err != nil {
		return media.Asset{}, problem(404, "QR_ASSET_NOT_FOUND", "请选择已检查的二维码素材")
	}
	var asset media.Asset
	err := json.Unmarshal([]byte(raw), &asset)
	return asset, err
}

// ArtworkLinks 返回经过当前业务权限验证的短期直连地址，浏览器可直接导航下载。
func (a *App) ArtworkLinks(ctx context.Context, id string, admin bool) (map[string]any, error) {
	art, err := a.Artwork(ctx, id, admin)
	if err != nil {
		return nil, err
	}
	if art.Asset.RemoteID == "" {
		return map[string]any{"urls": map[string]string{"original": art.OriginalURL, "display": art.ImageURL, "thumbnail": art.ThumbnailURL}}, nil
	}
	urls := map[string]string{}
	expires := ""
	for _, variant := range []string{"original", "display", "thumbnail"} {
		link, err := a.MediaLink(ctx, art.Asset, variant, art.ID+"."+media.FileExtension(art.Asset.MIME), variant == "original")
		if err != nil {
			return nil, err
		}
		urls[variant] = link.URL
		stamp := link.ExpiresAt.UTC().Format("2006-01-02T15:04:05Z")
		if expires == "" || stamp < expires {
			expires = stamp
		}
	}
	if _, err := a.Artwork(ctx, id, admin); err != nil {
		return nil, err
	}
	return map[string]any{"urls": urls, "expiresAt": expires}, nil
}

// Poster 查询或创建国内海报；稳定摘要固定作品、活动信息与二维码版本。
func (a *App) Poster(ctx context.Context, id string, admin, create bool) (map[string]any, error) {
	art, err := a.Artwork(ctx, id, admin)
	if err != nil {
		return nil, err
	}
	if art.Asset.RemoteID == "" || a.options.Node == nil {
		return nil, problem(409, "LOCAL_POSTER", "当前作品使用浏览器海报")
	}
	if art.Status != "APPROVED" {
		return nil, problem(409, "POSTER_NOT_AVAILABLE", "作品发布后可制作海报")
	}
	activity, err := a.Activity(ctx, art.ActivityID, admin)
	if err != nil {
		return nil, err
	}
	request := map[string]any{"assetId": art.Asset.RemoteID, "contentVersion": art.ContentVersion, "activityId": art.ActivityID, "activityName": activity.Name, "title": art.Title, "nickname": art.Nickname, "inscription": art.Prompt, "prompt": art.Prompt, "collectionNumber": art.ID, "source": art.Source, "qrAssetId": activity.QRAssetID, "qrUrl": activity.QRURL, "allowHttp": a.options.AllowHTTP, "qrVersion": strconv.FormatInt(activity.StateVersion, 10)}
	posterID := "poster-" + digest(encode(request))[:40]
	path := "/internal/v1/posters/" + posterID
	var poster domestic.Poster
	method := "GET"
	var body any
	if create {
		method = "PUT"
		body = request
	}
	if err = a.options.Node.JSON(ctx, method, path, body, &poster); err != nil {
		if value, ok := err.(*domestic.Error); ok && value.Status == 404 && !create {
			return map[string]any{"status": "PENDING"}, nil
		}
		a.logFailure("海报生成失败", err, ai.Config{APIKeys: []string{art.Prompt, art.Nickname, art.Title}}, "artworkId", id)
		return nil, remoteProblem(err)
	}
	status := strings.ToUpper(poster.Status)
	if status == "READY" {
		var link domestic.Link
		if err = a.options.Node.JSON(ctx, "POST", path+"/links", map[string]any{}, &link); err != nil {
			a.logFailure("海报生成失败", err, ai.Config{}, "artworkId", id)
			return nil, remoteProblem(err)
		}
		if !a.validLink(link) {
			return nil, problem(502, "INVALID_NODE_LINK", "海报地址暂不可用")
		}
		if _, err := a.Artwork(ctx, id, admin); err != nil {
			return nil, err
		}
		if create {
			a.logger.Info("海报生成完成", "artworkId", id)
		}
		return map[string]any{"status": "READY", "url": link.URL, "expiresAt": link.ExpiresAt}, nil
	}
	if status == "ERROR" {
		code := "POSTER_FAILED"
		if poster.Error != nil {
			code = poster.Error.Code
			a.logFailure("海报生成失败", poster.Error, ai.Config{APIKeys: []string{art.Prompt, art.Nickname, art.Title}}, "artworkId", id, "errorCode", code)
		}
		return map[string]any{"status": "ERROR", "errorCode": code}, nil
	}
	return map[string]any{"status": "PENDING", "stage": status}, nil
}
