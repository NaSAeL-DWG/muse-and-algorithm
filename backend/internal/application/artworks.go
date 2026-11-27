package application

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

const artworkColumns = `id,job_id,activity_id,title,nickname,prompt,status,source,asset_json,content_version,state_version,published_at,withdrawn_at,display_mode,created_at`

func scanArtwork(row scanner) (Artwork, error) {
	var value Artwork
	var raw string
	err := row.Scan(&value.ID, &value.JobID, &value.ActivityID, &value.Title, &value.Nickname, &value.Prompt, &value.Status, &value.Source, &raw, &value.ContentVersion, &value.StateVersion, &value.PublishedAt, &value.WithdrawnAt, &value.DisplayMode, &value.CreatedAt)
	if err == nil {
		err = json.Unmarshal([]byte(raw), &value.Asset)
	}
	value.Width = value.Asset.Width
	value.Height = value.Asset.Height
	value.ImageURL = "/api/artworks/" + value.ID + "/image?v=" + strconv.FormatInt(value.ContentVersion, 10)
	value.ThumbnailURL = "/api/artworks/" + value.ID + "/image?variant=thumbnail&v=" + strconv.FormatInt(value.ContentVersion, 10)
	value.OriginalURL = "/api/artworks/" + value.ID + "/image?variant=original&download=1"
	value.MediaMode = "local"
	if value.Asset.RemoteID != "" {
		value.MediaMode = "remote"
	}
	return value, err
}
func (a *App) artworkByJob(ctx context.Context, id string) (Artwork, error) {
	return scanArtwork(a.DB.QueryRowContext(ctx, `SELECT `+artworkColumns+` FROM artworks WHERE job_id=?`, id))
}
func (a *App) activityPublic(ctx context.Context, id string) bool {
	var count int
	err := a.DB.QueryRowContext(ctx, `SELECT count(*) FROM activities WHERE id=? AND public_visible=1 AND status IN ('OPEN','ENDED')`, id).Scan(&count)
	return err == nil && count == 1
}

// Artwork 每次读取均重新校验活动可见性和作品发布状态。
func (a *App) Artwork(ctx context.Context, id string, admin bool) (Artwork, error) {
	item, err := scanArtwork(a.DB.QueryRowContext(ctx, `SELECT `+artworkColumns+` FROM artworks WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return item, problem(404, "NOT_FOUND", "作品不可访问")
	}
	if err != nil {
		return item, err
	}
	if !admin && (item.Status != "APPROVED" || !a.activityPublic(ctx, item.ActivityID)) {
		return Artwork{}, problem(404, "NOT_FOUND", "作品不可访问")
	}
	if admin {
		item.ImageURL = "/api/admin/artworks/" + item.ID + "/image"
		item.ThumbnailURL = item.ImageURL + "?variant=thumbnail"
		item.OriginalURL = item.ImageURL + "?variant=original&download=1"
	}
	return item, nil
}

func (a *App) Artworks(ctx context.Context, activityID, status, cursor string, admin bool) ([]Artwork, string, error) {
	if !admin {
		if _, err := a.Activity(ctx, activityID, false); err != nil {
			return nil, "", err
		}
		status = "APPROVED"
	}
	query := `SELECT ` + artworkColumns + ` FROM artworks WHERE (?='' OR activity_id=?) AND (?='' OR status=?) AND (?='' OR id<?) ORDER BY id DESC LIMIT 51`
	rows, err := a.DB.QueryContext(ctx, query, activityID, activityID, status, status, cursor, cursor)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	items := []Artwork{}
	for rows.Next() {
		item, err := scanArtwork(rows)
		if err != nil {
			return nil, "", err
		}
		if admin {
			item.ImageURL = "/api/admin/artworks/" + item.ID + "/image"
			item.ThumbnailURL = item.ImageURL + "?variant=thumbnail"
			item.OriginalURL = item.ImageURL + "?variant=original&download=1"
		}
		items = append(items, item)
	}
	next := ""
	if len(items) > 50 {
		items = items[:50]
		next = items[49].ID
	}
	return items, next, rows.Err()
}

func insertEvent(ctx context.Context, tx *sql.Tx, eventType string, art Artwork) (Event, error) {
	payload := any(art)
	if eventType == "artwork:removed" {
		payload = map[string]string{"id": art.ID}
	}
	event := Event{Type: eventType, ActivityID: art.ActivityID, ArtworkID: art.ID, StateVersion: art.StateVersion, OccurredAt: now(), Payload: payload}
	result, err := tx.ExecContext(ctx, `INSERT INTO publication_events(activity_id,artwork_id,state_version,type,payload,occurred_at)VALUES(?,?,?,?,?,?)`, event.ActivityID, event.ArtworkID, event.StateVersion, event.Type, encode(payload), event.OccurredAt)
	if err != nil {
		return event, err
	}
	id, err := result.LastInsertId()
	event.EventID = strconv.FormatInt(id, 10)
	return event, err
}

// ManageArtwork 只接受已发布作品的巡视动作，恢复沿用同一内容的有效自动结论。
func (a *App) ManageArtwork(ctx context.Context, id, action, reason, key string, expected int64, actor string) (Artwork, error) {
	if len([]rune(reason)) > 300 || ((action == "withdraw" || action == "restore") && strings.TrimSpace(reason) == "") {
		return Artwork{}, problem(422, "REASON_REQUIRED", "请填写300字以内的操作原因")
	}
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return Artwork{}, err
	}
	defer tx.Rollback()
	if action == "reveal" {
		if key == "" || len(key) > 128 {
			return Artwork{}, problem(422, "IDEMPOTENCY_REQUIRED", "请提供幂等键")
		}
		var hash string
		err := tx.QueryRowContext(ctx, `SELECT request_hash FROM operation_keys WHERE scope=? AND key=?`, "reveal:"+id, key).Scan(&hash)
		if err == nil {
			if hash != digest(encode(expected)) {
				return Artwork{}, problem(409, "IDEMPOTENCY_CONFLICT", "幂等键对应的揭幕请求已变化")
			}
			tx.Rollback()
			return a.Artwork(ctx, id, true)
		}
		if err != sql.ErrNoRows {
			return Artwork{}, err
		}
	}
	art, err := scanArtwork(tx.QueryRowContext(ctx, `SELECT `+artworkColumns+` FROM artworks WHERE id=?`, id))
	if err != nil {
		return art, problem(404, "NOT_FOUND", "作品不存在")
	}
	if art.StateVersion != expected {
		return art, versionConflict()
	}
	newStatus := art.Status
	eventType := "artwork:published"
	var withdrawn any
	switch action {
	case "withdraw":
		if art.Status != "APPROVED" {
			return art, problem(409, "INVALID_TRANSITION", "仅已发布作品可以撤展")
		}
		newStatus = "WITHDRAWN"
		eventType = "artwork:removed"
		withdrawn = now()
	case "restore":
		if art.Status != "WITHDRAWN" || art.PublishedAt == nil {
			return art, problem(409, "RESTORE_NOT_ALLOWED", "作品不满足误撤恢复条件")
		}
		var valid int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM moderation_runs WHERE id=(SELECT current_run_id FROM artworks WHERE id=?) AND execution_status='SUCCEEDED' AND verdict IN ('PASS','SKIPPED') AND content_version=?`, id, art.ContentVersion).Scan(&valid); err != nil {
			return art, err
		}
		if valid != 1 {
			return art, problem(409, "RESTORE_NOT_ALLOWED", "当前内容缺少有效的自动发布结论")
		}
		newStatus = "APPROVED"
	case "reveal":
		if art.Status != "APPROVED" {
			return art, problem(409, "INVALID_TRANSITION", "仅已发布作品可以重新揭幕")
		}
		eventType = "artwork:reveal"
	default:
		return art, problem(422, "INVALID_ACTION", "操作不受支持")
	}
	result, err := tx.ExecContext(ctx, `UPDATE artworks SET status=?,withdrawn_at=?,state_version=state_version+1,display_mode=CASE WHEN ?='WITHDRAWN' THEN 'REMOVED' ELSE 'QUEUED' END,updated_at=? WHERE id=? AND state_version=?`, newStatus, withdrawn, newStatus, now(), id, expected)
	if err != nil {
		return art, err
	}
	n, _ := result.RowsAffected()
	if n != 1 {
		return art, versionConflict()
	}
	art.Status = newStatus
	art.StateVersion++
	if newStatus == "WITHDRAWN" {
		stamp := withdrawn.(string)
		art.WithdrawnAt = &stamp
		art.DisplayMode = "REMOVED"
	} else {
		art.WithdrawnAt = nil
		art.DisplayMode = "QUEUED"
	}
	event, err := insertEvent(ctx, tx, eventType, art)
	if err != nil {
		return art, err
	}
	if action == "reveal" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO operation_keys(scope,key,request_hash,result_id)VALUES(?,?,?,?)`, "reveal:"+id, key, digest(encode(expected)), event.EventID); err != nil {
			return art, err
		}
	}
	if err := recordAction(ctx, tx, actor, strings.ToUpper(action), id, art.StateVersion, reason); err != nil {
		return art, err
	}
	if err := tx.Commit(); err != nil {
		return art, err
	}
	a.broadcast(event)
	art.ImageURL = "/api/admin/artworks/" + art.ID + "/image"
	art.ThumbnailURL = art.ImageURL + "?variant=thumbnail"
	art.OriginalURL = art.ImageURL + "?variant=original&download=1"
	return art, nil
}

// Display 保存实际展示方式，旧版本反馈不会覆盖撤展或重新揭幕。
func (a *App) Display(ctx context.Context, id, mode string, expected int64) error {
	if mode != "REVEAL" && mode != "WALL" {
		return problem(422, "INVALID_MODE", "展示方式不受支持")
	}
	art, err := a.Artwork(ctx, id, false)
	if err != nil {
		return err
	}
	if art.StateVersion != expected {
		return versionConflict()
	}
	result, err := a.DB.ExecContext(ctx, `UPDATE artworks SET display_mode=? WHERE id=? AND state_version=? AND status='APPROVED'`, mode, id, expected)
	if err != nil {
		return err
	}
	n, _ := result.RowsAffected()
	if n != 1 {
		return versionConflict()
	}
	return nil
}

// Sync 在同一读取事务中取得作品快照和事件游标。
func (a *App) Sync(ctx context.Context, activityID, cursor string) (map[string]any, error) {
	tx, err := a.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var public int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM activities WHERE id=? AND public_visible=1 AND status IN ('OPEN','ENDED')`, activityID).Scan(&public); err != nil {
		return nil, err
	}
	if public != 1 {
		return nil, problem(404, "ACTIVITY_NOT_FOUND", "暂无可访问的活动")
	}
	var latest int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id),0) FROM publication_events WHERE activity_id=?`, activityID).Scan(&latest); err != nil {
		return nil, err
	}
	result := map[string]any{"cursor": strconv.FormatInt(latest, 10), "events": []Event{}}
	if cursor == "" {
		rows, err := tx.QueryContext(ctx, `SELECT `+artworkColumns+` FROM artworks WHERE activity_id=? AND status='APPROVED' ORDER BY created_at DESC LIMIT 300`, activityID)
		if err != nil {
			return nil, err
		}
		items := []Artwork{}
		for rows.Next() {
			item, err := scanArtwork(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			items = append(items, item)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
		result["items"] = items
	} else {
		after, err := strconv.ParseInt(cursor, 10, 64)
		if err != nil || after < 0 || after > latest {
			return nil, problem(409, "CURSOR_EXPIRED", "请重新获取画廊快照")
		}
		rows, err := tx.QueryContext(ctx, `SELECT id,type,activity_id,artwork_id,state_version,occurred_at,payload FROM publication_events WHERE activity_id=? AND id>? ORDER BY id LIMIT 201`, activityID, after)
		if err != nil {
			return nil, err
		}
		events := []Event{}
		for rows.Next() {
			var event Event
			var id int64
			var raw string
			if err := rows.Scan(&id, &event.Type, &event.ActivityID, &event.ArtworkID, &event.StateVersion, &event.OccurredAt, &raw); err != nil {
				rows.Close()
				return nil, err
			}
			event.EventID = strconv.FormatInt(id, 10)
			event.Payload = json.RawMessage(raw)
			events = append(events, event)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
		if len(events) > 200 {
			events = events[:200]
			result["cursor"] = events[199].EventID
		}
		result["events"] = events
	}
	return result, tx.Commit()
}

func (a *App) Subscribe(activityID string, admin bool) (<-chan Event, func()) {
	channel := make(chan Event, 32)
	scope := activityID
	if admin {
		scope = "admin:" + activityID
	}
	a.mu.Lock()
	a.subscribers[channel] = scope
	a.mu.Unlock()
	return channel, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if _, exists := a.subscribers[channel]; exists {
			delete(a.subscribers, channel)
			close(channel)
		}
	}
}
func (a *App) broadcast(event Event) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for channel, scope := range a.subscribers {
		admin := strings.HasPrefix(scope, "admin:")
		activity := strings.TrimPrefix(scope, "admin:")
		if event.Type == "moderation:updated" && !admin {
			continue
		}
		if activity != "" && event.ActivityID != activity {
			continue
		}
		select {
		case channel <- event:
		default:
			close(channel)
			delete(a.subscribers, channel)
		}
	}
}
