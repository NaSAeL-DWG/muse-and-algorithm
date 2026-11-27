package application

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
)

type Session struct{ Hash, CSRF, Role string }

// Authenticate 根据不可逆Cookie摘要恢复身份，过期凭据视作未登录。
func (a *App) Authenticate(ctx context.Context, token string) (Session, error) {
	var result Session
	result.Hash = digest(token)
	err := a.DB.QueryRowContext(ctx, `SELECT csrf_token,role FROM sessions WHERE token_hash=? AND expires_at>?`, result.Hash, now()).Scan(&result.CSRF, &result.Role)
	return result, err
}

// Session 为浏览器创建或复用服务端匿名身份。
func (a *App) Session(ctx context.Context, existing string) (string, Session, error) {
	if existing != "" {
		if session, err := a.Authenticate(ctx, existing); err == nil && session.Role == "PARTICIPANT" {
			return existing, session, nil
		}
	}
	return a.newSession(ctx, "PARTICIPANT", 365*24*time.Hour)
}
func (a *App) newSession(ctx context.Context, role string, ttl time.Duration) (string, Session, error) {
	token := randToken()
	session := Session{Hash: digest(token), CSRF: randToken(), Role: role}
	_, err := a.DB.ExecContext(ctx, `INSERT INTO sessions(token_hash,csrf_token,role,created_at,expires_at)VALUES(?,?,?,?,?)`, session.Hash, session.CSRF, role, now(), time.Now().Add(ttl).UTC().Format(time.RFC3339Nano))
	return token, session, err
}
func randToken() string { return newID("session") }

// Login 独立验证管理员身份，并限制单个来源的连续尝试。
func (a *App) Login(ctx context.Context, password, ip string) (string, Session, error) {
	if !a.AllowRate("login:"+ip, 10, time.Minute) {
		return "", Session{}, problem(429, "RATE_LIMITED", "登录尝试较多，请稍后重试")
	}
	if bcrypt.CompareHashAndPassword(a.options.PasswordHash, []byte(password)) != nil {
		return "", Session{}, problem(401, "INVALID_CREDENTIALS", "管理员密码不正确")
	}
	return a.newSession(ctx, "ADMIN", 12*time.Hour)
}
func (a *App) Logout(ctx context.Context, session Session) error {
	_, err := a.DB.ExecContext(ctx, `UPDATE sessions SET expires_at=? WHERE token_hash=?`, now(), session.Hash)
	return err
}
func (a *App) AllowRate(key string, limit int, period time.Duration) bool {
	a.rateMu.Lock()
	defer a.rateMu.Unlock()
	current := time.Now()
	window := a.rates[key]
	if window == nil || current.Sub(window.start) > period {
		a.rates[key] = &rateWindow{start: current, count: 1}
		if len(a.rates) > 10000 {
			for k, v := range a.rates {
				if current.Sub(v.start) > time.Hour {
					delete(a.rates, k)
				}
			}
		}
		return true
	}
	window.count++
	return window.count <= limit
}

const activityColumns = `id,name,description,status,created_at,ended_at,qr_url,public_visible,state_version,qr_asset_id`

type scanner interface{ Scan(...any) error }

func scanActivity(row scanner) (Activity, error) {
	var value Activity
	err := row.Scan(&value.ID, &value.Name, &value.Description, &value.Status, &value.CreatedAt, &value.EndedAt, &value.QRURL, &value.PublicVisible, &value.StateVersion, &value.QRAssetID)
	return value, err
}

// Activity 统一处理当前活动与历史活动的公开可见性。
func (a *App) Activity(ctx context.Context, id string, admin bool) (Activity, error) {
	query := `SELECT ` + activityColumns + ` FROM activities WHERE id=?`
	args := []any{id}
	if id == "current" && !admin {
		query = `SELECT ` + activityColumns + ` FROM activities WHERE status='OPEN' AND public_visible=1`
		args = nil
	} else if !admin {
		query += ` AND public_visible=1 AND status IN ('OPEN','ENDED')`
	}
	value, err := scanActivity(a.DB.QueryRowContext(ctx, query, args...))
	value.MediaMode = a.MediaMode()
	if errors.Is(err, sql.ErrNoRows) {
		err = problem(404, "ACTIVITY_NOT_FOUND", "暂无可访问的活动")
	}
	return value, err
}
func (a *App) Activities(ctx context.Context) ([]Activity, error) {
	rows, err := a.DB.QueryContext(ctx, `SELECT `+activityColumns+` FROM activities ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Activity{}
	for rows.Next() {
		item, err := scanActivity(rows)
		if err != nil {
			return nil, err
		}
		item.MediaMode = a.MediaMode()
		items = append(items, item)
	}
	return items, rows.Err()
}

type ActivityInput struct {
	APIImageQuota        json.RawMessage `json:"apiImageQuota"`
	ExpectedQuotaVersion *int64          `json:"expectedQuotaVersion"`
	Name                 *string         `json:"name"`
	Description          *string         `json:"description"`
	QRURL                *string         `json:"qrUrl"`
	QRAssetID            *string         `json:"qrAssetId"`
	Status               *string         `json:"status"`
	PublicVisible        *bool           `json:"publicVisible"`
	ExpectedVersion      int64           `json:"expectedVersion"`
}

// SaveActivity 原子维护单场开放约束与活动版本。
func (a *App) SaveActivity(ctx context.Context, id string, input ActivityInput, actor string) (Activity, error) {
	value := Activity{ID: newID("act"), Status: "DRAFT", CreatedAt: now(), StateVersion: 1}
	value.MediaMode = a.MediaMode()
	if id == "" && ((input.Status != nil && *input.Status != "DRAFT") || (input.PublicVisible != nil && *input.PublicVisible)) {
		return value, problem(422, "INVALID_ACTIVITY", "新活动以私有草稿创建，请保存后开放")
	}
	if id != "" {
		var err error
		value, err = a.Activity(ctx, id, true)
		if err != nil {
			return value, err
		}
		if value.StateVersion != input.ExpectedVersion {
			return value, versionConflict()
		}
	}
	if input.Name != nil {
		value.Name = strings.TrimSpace(*input.Name)
	}
	if input.Description != nil {
		value.Description = strings.TrimSpace(*input.Description)
	}
	if input.QRURL != nil {
		value.QRURL = strings.TrimSpace(*input.QRURL)
		if value.QRURL != "" {
			parsed, err := url.Parse(value.QRURL)
			if err != nil || parsed.Hostname() == "" || parsed.User != nil || (parsed.Scheme != "https" && !(a.options.AllowHTTP && parsed.Scheme == "http")) {
				return value, problem(422, "INVALID_QR_URL", "请输入有效的HTTPS二维码图片地址")
			}
			if input.QRAssetID == nil {
				value.QRAssetID = ""
			}
		}
	}
	if input.QRAssetID != nil {
		value.QRAssetID = strings.TrimSpace(*input.QRAssetID)
		if value.QRAssetID != "" {
			if _, err := a.QRAsset(ctx, value.QRAssetID); err != nil {
				return value, err
			}
			if input.QRURL == nil {
				value.QRURL = ""
			}
		}
	}
	if input.QRURL != nil && input.QRAssetID != nil && value.QRURL != "" && value.QRAssetID != "" {
		return value, problem(422, "INVALID_QR_SOURCE", "请选择二维码链接或已上传素材其中一种来源")
	}
	if value.Name == "" || utf8.RuneCountInString(value.Name) > 100 || utf8.RuneCountInString(value.Description) > 2000 {
		return value, problem(422, "INVALID_ACTIVITY", "活动名称或说明长度不合适")
	}
	if input.Status != nil && *input.Status != value.Status {
		next := *input.Status
		if !((value.Status == "DRAFT" && next == "OPEN") || (value.Status == "OPEN" && next == "ENDED")) {
			return value, problem(409, "INVALID_TRANSITION", "活动状态变更不适用")
		}
		value.Status = next
		if next == "ENDED" {
			ended := now()
			value.EndedAt = &ended
		}
	}
	if input.PublicVisible != nil {
		value.PublicVisible = *input.PublicVisible
	}
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return value, err
	}
	defer tx.Rollback()
	if id == "" {
		_, err = tx.ExecContext(ctx, `INSERT INTO activities(id,name,description,status,public_visible,created_at,ended_at,qr_url,qr_asset_id)VALUES(?,?,?,?,?,?,?,?,?)`, value.ID, value.Name, value.Description, value.Status, value.PublicVisible, value.CreatedAt, value.EndedAt, value.QRURL, value.QRAssetID)
	} else {
		result, updateErr := tx.ExecContext(ctx, `UPDATE activities SET name=?,description=?,status=?,public_visible=?,ended_at=?,qr_url=?,qr_asset_id=?,state_version=state_version+1 WHERE id=? AND state_version=?`, value.Name, value.Description, value.Status, value.PublicVisible, value.EndedAt, value.QRURL, value.QRAssetID, value.ID, input.ExpectedVersion)
		err = updateErr
		if err == nil {
			n, _ := result.RowsAffected()
			if n != 1 {
				return value, versionConflict()
			}
			value.StateVersion++
		}
	}
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return value, problem(409, "ACTIVITY_ALREADY_OPEN", "请先结束当前开放的活动")
		}
		return value, err
	}
	if err := recordAction(ctx, tx, actor, "ACTIVITY_SAVE", value.ID, value.StateVersion, ""); err != nil {
		return value, err
	}
	if err := setActivityQuota(ctx, tx, value.ID, input.APIImageQuota, input.ExpectedQuotaVersion, id == ""); err != nil {
		return value, err
	}
	if err := tx.Commit(); err != nil {
		return value, err
	}
	if !value.PublicVisible {
		a.broadcast(Event{EventID: newID("evt"), Type: "activity:hidden", ActivityID: value.ID, StateVersion: value.StateVersion, OccurredAt: now(), Payload: map[string]string{"id": value.ID}})
	}
	return value, nil
}

const styleColumns = `id,activity_id,name,description,prompt_template,aspect_ratio,enabled,state_version`

func scanStyle(row scanner) (Style, error) {
	var value Style
	err := row.Scan(&value.ID, &value.ActivityID, &value.Name, &value.Description, &value.PromptTemplate, &value.AspectRatio, &value.Enabled, &value.StateVersion)
	return value, err
}

func (a *App) Styles(ctx context.Context, activityID string, admin bool) ([]Style, error) {
	if !admin {
		if _, err := a.Activity(ctx, activityID, false); err != nil {
			return nil, err
		}
	}
	query := `SELECT ` + styleColumns + ` FROM styles WHERE (?='' OR activity_id=?)`
	if !admin {
		query += ` AND enabled=1`
	}
	query += ` ORDER BY name,id`
	rows, err := a.DB.QueryContext(ctx, query, activityID, activityID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Style{}
	for rows.Next() {
		item, err := scanStyle(rows)
		if err != nil {
			return nil, err
		}
		if !admin {
			item.PromptTemplate = ""
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

type StyleInput struct {
	ActivityID      string  `json:"activityId"`
	Name            *string `json:"name"`
	Description     *string `json:"description"`
	PromptTemplate  *string `json:"promptTemplate"`
	AspectRatio     *string `json:"aspectRatio"`
	Enabled         *bool   `json:"enabled"`
	ExpectedVersion int64   `json:"expectedVersion"`
}

// SaveStyle 保存画风配置，生成任务会固定模板快照。
func (a *App) SaveStyle(ctx context.Context, id string, input StyleInput, actor string) (Style, error) {
	value := Style{ID: newID("style"), ActivityID: input.ActivityID, Enabled: true, AspectRatio: "1:1", StateVersion: 1}
	if id != "" {
		var err error
		value, err = scanStyle(a.DB.QueryRowContext(ctx, `SELECT `+styleColumns+` FROM styles WHERE id=?`, id))
		if err != nil {
			return value, problem(404, "NOT_FOUND", "画风不存在")
		}
		if value.StateVersion != input.ExpectedVersion {
			return value, versionConflict()
		}
	}
	if _, err := a.Activity(ctx, value.ActivityID, true); err != nil {
		return value, err
	}
	if input.Name != nil {
		value.Name = strings.TrimSpace(*input.Name)
	}
	if input.Description != nil {
		value.Description = *input.Description
	}
	if input.PromptTemplate != nil {
		value.PromptTemplate = *input.PromptTemplate
	}
	if input.AspectRatio != nil {
		value.AspectRatio = *input.AspectRatio
	}
	if input.Enabled != nil {
		value.Enabled = *input.Enabled
	}
	if value.Name == "" || utf8.RuneCountInString(value.Name) > 80 || utf8.RuneCountInString(value.PromptTemplate) > 4000 || value.PromptTemplate == "" {
		return value, problem(422, "INVALID_STYLE", "请填写画风名称和绘图模板")
	}
	if value.AspectRatio != "1:1" && value.AspectRatio != "3:2" && value.AspectRatio != "2:3" && value.AspectRatio != "16:9" && value.AspectRatio != "9:16" {
		return value, problem(422, "INVALID_STYLE", "图片比例不受支持")
	}
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return value, err
	}
	defer tx.Rollback()
	if id == "" {
		_, err = tx.ExecContext(ctx, `INSERT INTO styles(id,activity_id,name,description,prompt_template,aspect_ratio,enabled)VALUES(?,?,?,?,?,?,?)`, value.ID, value.ActivityID, value.Name, value.Description, value.PromptTemplate, value.AspectRatio, value.Enabled)
	} else {
		result, e := tx.ExecContext(ctx, `UPDATE styles SET name=?,description=?,prompt_template=?,aspect_ratio=?,enabled=?,state_version=state_version+1 WHERE id=? AND state_version=?`, value.Name, value.Description, value.PromptTemplate, value.AspectRatio, value.Enabled, id, input.ExpectedVersion)
		err = e
		if err == nil {
			n, _ := result.RowsAffected()
			if n != 1 {
				return value, versionConflict()
			}
			value.StateVersion++
		}
	}
	if err != nil {
		return value, err
	}
	if err := recordAction(ctx, tx, actor, "STYLE_SAVE", value.ID, value.StateVersion, ""); err != nil {
		return value, err
	}
	return value, tx.Commit()
}

func decodeDocument(raw string, target any) error { return json.Unmarshal([]byte(raw), target) }
