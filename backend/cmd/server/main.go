package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"ai-gallery/backend/internal/application"
	"ai-gallery/backend/internal/captcha"
	"ai-gallery/backend/internal/domestic"
	"ai-gallery/backend/internal/logmonitor"
	"ai-gallery/backend/internal/store"
	"ai-gallery/backend/internal/transport"
	"github.com/gin-gonic/gin"
)

func main() {
	address := flag.String("addr", "127.0.0.1:8080", "HTTP 监听地址")
	path := flag.String("db", "data/gallery.db", "SQLite 数据库路径")
	mediaRoot := flag.String("media", "data/media", "私有媒体目录")
	envPath := flag.String("env", "../.env", "仅服务端读取的环境文件")
	secretsPath := flag.String("secrets", "data/secrets.json", "服务端秘密文件")
	flag.Parse()
	logger, _ := logmonitor.Attach(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	if err := application.LoadEnv(*envPath); err != nil {
		logger.Error("环境文件读取失败", "details", err.Error())
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *address, *path, *mediaRoot, *secretsPath, logger); err != nil {
		logger.Error("服务退出", "errorCode", "SERVICE_EXIT", "details", err.Error())
		os.Exit(1)
	}
}

func run(ctx context.Context, address, path, mediaRoot, secretsPath string, logger *slog.Logger) error {
	if _, err := transport.TrustedProxiesFromEnv(); err != nil {
		return err
	}
	startupCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	db, err := store.Open(startupCtx, path)
	if err != nil {
		cancel()
		return err
	}
	defer db.Close()
	err = store.CheckSchema(startupCtx, db)
	cancel()
	if err != nil {
		return err
	}
	masterKey, passwordHash, err := application.ReadSecrets(secretsPath)
	if err != nil {
		return err
	}
	node, err := domestic.New(os.Getenv("GALLERY_NODE_URL"), os.Getenv("GALLERY_NODE_TOKEN"))
	if err != nil {
		return err
	}
	app, err := application.New(db, application.Options{Node: node, MediaRoot: mediaRoot, LogDirectory: filepath.Join(filepath.Dir(path), "logs"), MasterKey: masterKey, PasswordHash: passwordHash, DefaultAI: application.DefaultAIFromEnv(), AllowHTTP: os.Getenv("GALLERY_ALLOW_HTTP") == "true", Logger: logger, Captcha: captcha.FromEnv()})
	if err != nil {
		return err
	}
	if err := app.Start(ctx); err != nil {
		return err
	}
	defer app.Close()
	gin.SetMode(gin.ReleaseMode)
	server := &http.Server{
		Addr:              address,
		Handler:           transport.NewRouter(db, logger, app),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      330 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	finished := make(chan error, 1)
	go func() {
		logger.Info("HTTP服务启动", "address", address)
		finished <- server.ListenAndServe()
	}()
	select {
	case err := <-finished:
		return err
	case <-ctx.Done():
		app.BeginShutdown()
		// 独立关闭时限允许正在处理的请求完成，再释放数据库。
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutdownCancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			server.Close()
			return err
		}
		err := <-finished
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}
