package store

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"

	"ai-gallery/backend/migrations"
	_ "modernc.org/sqlite"
)

// Open 为每次建立的连接启用外键、WAL 和锁等待，并限制单实例写并发。
// 数据库父目录由部署或迁移命令预先创建。
func Open(ctx context.Context, path string) (*sql.DB, error) {
	absolutePath, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve database path: %w", err)
	}
	filePath := filepath.ToSlash(absolutePath)
	if !filepath.IsAbs(filePath) || filePath[0] != '/' {
		filePath = "/" + filePath
	}
	databaseURL := url.URL{Scheme: "file", Path: filePath}
	query := url.Values{}
	query.Add("_pragma", "foreign_keys(1)")
	query.Add("_pragma", "busy_timeout(5000)")
	query.Add("_pragma", "journal_mode(WAL)")
	databaseURL.RawQuery = query.Encode()
	db, err := sql.Open("sqlite", databaseURL.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("open database: %w", err)
	}
	return db, nil
}

// CheckSchema 在启动及就绪检查时验证数据库版本，迁移由独立命令执行。
func CheckSchema(ctx context.Context, db *sql.DB) error {
	var version int64
	err := db.QueryRowContext(ctx, `SELECT version_id FROM goose_db_version WHERE is_applied = 1 ORDER BY id DESC LIMIT 1`).Scan(&version)
	if err != nil {
		return fmt.Errorf("read schema version (run migrate first): %w", err)
	}
	if version != migrations.Version {
		return fmt.Errorf("schema version %d, expected %d", version, migrations.Version)
	}
	return nil
}
