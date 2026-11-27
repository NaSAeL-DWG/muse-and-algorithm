package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"ai-gallery/backend/internal/store"
	"ai-gallery/backend/migrations"
	"github.com/pressly/goose/v3"
)

func main() {
	path := flag.String("db", "data/gallery.db", "SQLite 数据库路径")
	flag.Parse()
	if err := run(*path); err != nil {
		slog.Error("数据库迁移失败", "error", err)
		os.Exit(1)
	}
}

func run(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	db, err := store.Open(ctx, path)
	if err != nil {
		return err
	}
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, migrations.Files)
	if err != nil {
		return err
	}
	results, err := provider.Up(ctx)
	if err != nil {
		return err
	}
	slog.Info("数据库结构已就绪", "applied", len(results), "version", migrations.Version)
	return store.CheckSchema(ctx, db)
}
