package store

import (
	"context"
	"database/sql"
)

type Activity struct {
	ID          string
	Name        string
	Description string
	Status      string
	CreatedAt   string
	EndedAt     *string
}

type Activities struct {
	DB *sql.DB
}

// Current 只读取公开且开放中的活动，隐藏活动保持不可公开查询。
func (s Activities) Current(ctx context.Context) (Activity, error) {
	return readActivity(s.DB.QueryRowContext(ctx, `SELECT id, name, description, status, created_at, ended_at FROM activities WHERE status = 'OPEN' AND public_visible = 1`))
}

// PublicByID 为历史链接提供公开活动；草稿与隐藏活动统一视作不存在。
func (s Activities) PublicByID(ctx context.Context, id string) (Activity, error) {
	return readActivity(s.DB.QueryRowContext(ctx, `SELECT id, name, description, status, created_at, ended_at FROM activities WHERE id = ? AND status IN ('OPEN', 'ENDED') AND public_visible = 1`, id))
}

func readActivity(row *sql.Row) (Activity, error) {
	var activity Activity
	err := row.Scan(&activity.ID, &activity.Name, &activity.Description, &activity.Status, &activity.CreatedAt, &activity.EndedAt)
	return activity, err
}
