package application

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"ai-gallery/backend/internal/media"
)

// Export 输出活动业务记录与审核结果，秘密和匿名会话凭据保持服务端私有。
func (a *App) Export(ctx context.Context, id string) (map[string]any, error) {
	activity, err := a.Activity(ctx, id, true)
	if err != nil {
		return nil, err
	}
	styles, err := a.Styles(ctx, id, true)
	if err != nil {
		return nil, err
	}
	artworks := []Artwork{}
	jobs := []Job{}
	runs := []Run{}
	cursor := ""
	for {
		items, next, err := a.Artworks(ctx, id, "", cursor, true)
		if err != nil {
			return nil, err
		}
		artworks = append(artworks, items...)
		if next == "" {
			break
		}
		cursor = next
	}
	cursor = ""
	for {
		items, next, err := a.Jobs(ctx, id, "", cursor, "", true)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, items...)
		if next == "" {
			break
		}
		cursor = next
	}
	cursor = ""
	for {
		items, next, err := a.Runs(ctx, id, "", "", cursor)
		if err != nil {
			return nil, err
		}
		runs = append(runs, items...)
		if next == "" {
			break
		}
		cursor = next
	}
	mediaIndex := []map[string]any{}
	for _, art := range artworks {
		mediaIndex = append(mediaIndex, map[string]any{"artworkId": art.ID, "asset": art.Asset})
	}
	result := map[string]any{"activity": activity, "styles": styles, "artworks": artworks, "jobs": jobs, "moderationRecords": runs, "mediaIndex": mediaIndex, "exportedAt": now()}
	if activity.QRAssetID != "" {
		asset, err := a.QRAsset(ctx, activity.QRAssetID)
		if err != nil {
			return nil, err
		}
		result["qrAsset"] = asset
	}
	return result, nil
}

// Archive 把结束活动的独立媒体集移动到归档目录，并保存索引与操作记录。
func (a *App) Archive(ctx context.Context, id, reason, actor string, expected int64) (string, error) {
	activity, err := a.Activity(ctx, id, true)
	if err != nil {
		return "", err
	}
	if activity.StateVersion != expected {
		return "", versionConflict()
	}
	if activity.Status != "ENDED" {
		return "", problem(409, "ACTIVITY_NOT_ENDED", "请在活动结束后归档")
	}
	if strings.TrimSpace(reason) == "" {
		return "", problem(422, "REASON_REQUIRED", "请填写归档原因")
	}
	if a.options.Node != nil {
		return a.archiveRemote(ctx, activity, reason, actor)
	}
	if filepath.Base(id) != id || id == "." || id == ".." || strings.ContainsAny(id, "\\/:") {
		return "", problem(422, "INVALID_ACTIVITY", "活动编号不适用于归档路径")
	}
	archiveID := newID("archive")
	relative := filepath.ToSlash(filepath.Join("archive", id, archiveID))
	root := filepath.Join(a.Media.Root, filepath.FromSlash(relative))
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	data, err := a.Export(ctx, id)
	if err != nil {
		return "", err
	}
	manifestPath := filepath.Join(root, "manifest.json")
	if err := os.WriteFile(manifestPath, []byte(encode(data)), 0600); err != nil {
		return "", err
	}
	// 复制在事务外执行。原媒体保持可访问，失败时暂存清单可追溯。
	rows, err := a.DB.QueryContext(ctx, `SELECT id,asset_json FROM artworks WHERE activity_id=?`, id)
	if err != nil {
		return "", err
	}
	type entry struct {
		ID       string
		Old, New media.Asset
	}
	entries := []entry{}
	for rows.Next() {
		var item entry
		var raw string
		if err := rows.Scan(&item.ID, &raw); err != nil {
			rows.Close()
			return "", err
		}
		if err := json.Unmarshal([]byte(raw), &item.Old); err != nil {
			rows.Close()
			return "", err
		}
		item.New = item.Old
		entries = append(entries, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return "", err
	}
	manifest := map[string]any{"activity": data, "mediaIndex": entries, "archiveId": archiveID, "state": "COPYING"}
	if err := os.WriteFile(manifestPath, []byte(encode(manifest)), 0600); err != nil {
		return "", err
	}
	for i := range entries {
		item := &entries[i]
		pairs := []struct {
			old    string
			target *string
		}{{item.Old.OriginalPath, &item.New.OriginalPath}, {item.Old.DisplayPath, &item.New.DisplayPath}, {item.Old.ThumbnailPath, &item.New.ThumbnailPath}}
		for _, pair := range pairs {
			source, err := a.Media.Path(pair.old)
			if err != nil {
				return "", err
			}
			*pair.target = filepath.ToSlash(filepath.Join(relative, item.Old.ID, filepath.Base(pair.old)))
			target := filepath.Join(root, item.Old.ID, filepath.Base(pair.old))
			if err := copyArchiveFile(source, target); err != nil {
				return "", err
			}
		}
	}
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE activities SET archived_at=?,state_version=state_version+1 WHERE id=? AND state_version=? AND status='ENDED'`, now(), id, expected)
	if err != nil {
		return "", err
	}
	count, _ := result.RowsAffected()
	if count != 1 {
		return "", versionConflict()
	}
	for _, item := range entries {
		if _, err := tx.ExecContext(ctx, `UPDATE artworks SET asset_json=? WHERE id=?`, encode(item.New), item.ID); err != nil {
			return "", err
		}
	}
	manifest["state"] = "INDEXED"
	if _, err := tx.ExecContext(ctx, `INSERT INTO archive_records(id,activity_id,path,manifest,created_at)VALUES(?,?,?,?,?)`, archiveID, id, relative, encode(manifest), now()); err != nil {
		return "", err
	}
	if err := recordAction(ctx, tx, actor, "ARCHIVE", id, expected+1, reason); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	manifest["mediaIndex"] = entries
	manifest["state"] = "INDEXED"
	if err := os.WriteFile(manifestPath, []byte(encode(manifest)), 0600); err != nil {
		a.logger.Error("归档清单状态保留待核对", "archiveId", archiveID)
	}
	// 索引提交后，独占的旧集合转移到归档中的retired；共有集合继续保留。
	pool, _ := a.Media.ListPool(ctx)
	referenced := map[string]bool{}
	for _, item := range pool {
		referenced[item.Asset.ID] = true
	}
	for _, item := range entries {
		if referenced[item.Old.ID] {
			continue
		}
		var references int
		if err := a.DB.QueryRowContext(ctx, `SELECT count(*) FROM artworks WHERE asset_json LIKE ?`, "%"+item.Old.OriginalPath+"%").Scan(&references); err != nil || references != 0 {
			continue
		}
		original, err := a.Media.Path(item.Old.OriginalPath)
		if err != nil {
			continue
		}
		source := filepath.Dir(original)
		destination := filepath.Join(root, "retired", item.Old.ID)
		if err := os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
			continue
		}
		if _, err := os.Stat(destination); os.IsNotExist(err) {
			if err := os.Rename(source, destination); err != nil {
				a.logger.Error("归档旧媒体保留原位", "assetId", item.Old.ID)
			}
		}
	}
	return archiveID, nil
}
func copyArchiveFile(source, target string) error {
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return err
	}
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(output, input)
	closeErr := output.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

// Actions 分页查询管理员操作依据和目标版本。
func (a *App) Actions(ctx context.Context, cursor int64) ([]map[string]any, string, error) {
	rows, err := a.DB.QueryContext(ctx, `SELECT id,actor,action,target_id,target_version,reason,created_at FROM admin_actions WHERE (?=0 OR id<?) ORDER BY id DESC LIMIT 51`, cursor, cursor)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var id, version int64
		var actor, action, target, reason, created string
		if err := rows.Scan(&id, &actor, &action, &target, &version, &reason, &created); err != nil {
			return nil, "", err
		}
		items = append(items, map[string]any{"id": fmtInt(id), "actor": actor, "action": action, "targetId": target, "targetVersion": version, "reason": reason, "createdAt": created})
	}
	next := ""
	if len(items) > 50 {
		items = items[:50]
		next = items[49]["id"].(string)
	}
	return items, next, rows.Err()
}

func fmtInt(value int64) string { return strconv.FormatInt(value, 10) }
