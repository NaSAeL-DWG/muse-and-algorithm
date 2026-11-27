package main

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"ai-gallery/distributed-trial/domestic-node/internal/node"
)

func main() {
	if err := run(); err != nil {
		slog.Error("国内节点启动或运行失败", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := node.LoadConfig()
	if err != nil {
		return err
	}
	service, err := node.New(cfg)
	if err != nil {
		return err
	}
	defer service.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	api := &http.Server{Addr: cfg.Addr, Handler: service.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second}
	apiListener, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return err
	}
	defer apiListener.Close()
	servers := []*http.Server{api}
	listeners := []net.Listener{apiListener}
	if service.NeedsMockObjects() {
		objectListener, err := net.Listen("tcp", cfg.ObjectAddr)
		if err != nil {
			return err
		}
		defer objectListener.Close()
		objects := &http.Server{Addr: cfg.ObjectAddr, Handler: service.ObjectHandler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second}
		servers = append(servers, objects)
		listeners = append(listeners, objectListener)
	}
	errors := make(chan error, len(servers))
	for i, server := range servers {
		go func(server *http.Server, listener net.Listener) { errors <- server.Serve(listener) }(server, listeners[i])
	}
	service.Start(ctx)
	slog.Info("国内测试节点已启动", "generationMode", cfg.Snapshot.GenerationMode, "storageMode", cfg.Snapshot.StorageMode)
	select {
	case <-ctx.Done():
	case err = <-errors:
		if err == http.ErrServerClosed {
			err = nil
		}
	}
	stop()
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, server := range servers {
		_ = server.Shutdown(shutdown)
	}
	return err
}
