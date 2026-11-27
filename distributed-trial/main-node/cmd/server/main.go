package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"ai-gallery-trial/main-node/internal/trial"
)

func main() {
	if err := run(); err != nil {
		slog.Error("测试主节点退出", "reason", err.Error())
		os.Exit(1)
	}
}

// run 在监听失败时返回错误，供进程管理器按失败退出策略恢复。
func run() error {
	config, err := trial.ConfigFromEnv()
	if err != nil {
		return err
	}
	app, err := trial.New(config)
	if err != nil {
		return errors.New("测试主节点初始化失败")
	}
	defer app.Close()
	listener, err := net.Listen("tcp", config.Addr)
	if err != nil {
		return errors.New("测试主节点监听失败，请检查端口占用与监听地址")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		app.Run(ctx)
	}()
	server := &http.Server{
		Addr: config.Addr, Handler: app.Handler(), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: 20 * time.Second, IdleTimeout: 60 * time.Second,
		MaxHeaderBytes: 16 << 10,
	}
	serverDone := make(chan error, 1)
	go func() { serverDone <- server.Serve(listener) }()
	slog.Info("双节点测试主节点已启动", "addr", config.Addr, "textPrecheckEnabled", config.Precheck.Enabled)
	var exitErr error
	select {
	case <-ctx.Done():
	case err := <-serverDone:
		if !errors.Is(err, http.ErrServerClosed) {
			exitErr = errors.New("测试主节点HTTP服务意外结束")
		}
		stop()
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		_ = server.Close()
	}
	<-workerDone
	return exitErr
}
