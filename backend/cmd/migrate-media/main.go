// migrate-media 在业务服务停止后迁移旧本地媒体，输出只包含处理计数。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"ai-gallery/backend/internal/application"
	"ai-gallery/backend/internal/domestic"
	"ai-gallery/backend/internal/store"
)

func main() {
	dbPath := flag.String("db", "data/gallery.db", "SQLite 数据库路径")
	mediaRoot := flag.String("media", "data/media", "旧私有媒体根目录")
	envPath := flag.String("env", "../.env", "服务端环境文件")
	secretsPath := flag.String("secrets", "data/secrets.json", "服务端秘密文件")
	archive := flag.Bool("archive-local", true, "索引切换后将本地图片移动到媒体目录的 .deletedfiles")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *dbPath, *mediaRoot, *envPath, *secretsPath, *archive); err != nil {
		code := "MIGRATION_FAILED"
		var apiError *application.APIError
		if errors.As(err, &apiError) {
			code = apiError.Code
		}
		fmt.Fprintf(os.Stderr, "媒体迁移未完成（%s）；保留已上传对象与迁移检查点，可再次运行恢复\n", code)
		os.Exit(1)
	}
}
func run(ctx context.Context, dbPath, mediaRoot, envPath, secretsPath string, archive bool) error {
	if err := application.LoadEnv(envPath); err != nil {
		return err
	}
	node, err := domestic.New(os.Getenv("GALLERY_NODE_URL"), os.Getenv("GALLERY_NODE_TOKEN"))
	if err != nil {
		return err
	}
	key, password, err := application.ReadSecrets(secretsPath)
	if err != nil {
		return err
	}
	db, err := store.Open(ctx, dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := store.CheckSchema(ctx, db); err != nil {
		return err
	}
	app, err := application.New(db, application.Options{Node: node, MediaRoot: mediaRoot, MasterKey: key, PasswordHash: password, AllowHTTP: os.Getenv("GALLERY_ALLOW_HTTP") == "true"})
	if err != nil {
		return err
	}
	report, err := app.MigrateMedia(ctx, archive)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(report)
}
