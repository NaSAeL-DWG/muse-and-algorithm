package application

import (
	"context"
	"log/slog"
	"path/filepath"

	"ai-gallery/backend/internal/logmonitor"
)

func (a *App) initializeLogs(ctx context.Context) error {
	var enabled bool
	if err := a.DB.QueryRowContext(ctx, `SELECT file_enabled FROM service_log_settings WHERE id=1`).Scan(&enabled); err != nil {
		return err
	}
	if a.options.LogDirectory == "" {
		a.options.LogDirectory = filepath.Join(a.options.MediaRoot, "logs")
	}
	if err := a.logs.ConfigureFiles(a.options.LogDirectory, enabled); err != nil || a.logs.FileConfig().FileError != "" {
		a.logger.Warn("日志文件写入暂停", "details", a.logs.FileConfig().FileError)
	}
	return nil
}

// LogConfig 返回持久化文件开关及当前写入状态。
func (a *App) LogConfig() logmonitor.FileConfig {
	return a.logs.FileConfig()
}

// SaveLogConfig 更新独立日志设置；启动失败时保留原配置，成功后立即生效。
func (a *App) SaveLogConfig(ctx context.Context, enabled bool, actor string) (logmonitor.FileConfig, error) {
	a.logConfigMu.Lock()
	defer a.logConfigMu.Unlock()
	previous := a.logs.FileConfig().FileEnabled
	if err := a.logs.ConfigureFiles(a.options.LogDirectory, enabled); err != nil {
		a.LogServiceError("日志文件写入暂停", err)
		_ = a.logs.ConfigureFiles(a.options.LogDirectory, previous)
		return a.logs.FileConfig(), problem(500, "LOG_FILE_UNAVAILABLE", "日志文件暂时无法写入，请检查数据目录权限与磁盘空间")
	}
	tx, err := a.DB.BeginTx(ctx, nil)
	if err == nil {
		defer tx.Rollback()
		_, err = tx.ExecContext(ctx, `UPDATE service_log_settings SET file_enabled=? WHERE id=1`, enabled)
		if err == nil {
			err = recordAction(ctx, tx, actor, "LOG_FILE_CONFIG", "logs", 0, "")
		}
		if err == nil {
			err = tx.Commit()
		}
	}
	if err != nil {
		_ = a.logs.ConfigureFiles(a.options.LogDirectory, previous)
		return a.logs.FileConfig(), err
	}
	a.logger.Info("日志文件设置已保存", "fileEnabled", enabled)
	if state := a.logs.FileConfig(); state.FileError != "" {
		a.logger.Warn("日志文件写入暂停", "details", state.FileError)
	}
	return a.logs.FileConfig(), nil
}

// Logger 为 HTTP 与工作池提供同一结构化日志流和标准输出。
func (a *App) Logger() *slog.Logger {
	return a.logger
}

// Logs 读取当前进程的脱敏日志，游标异常沿用接口输入错误结构。
func (a *App) Logs(after string, limit int) (logmonitor.Page, error) {
	page, err := a.logs.Read(after, limit)
	if err != nil {
		return logmonitor.Page{}, problem(422, "INVALID_INPUT", "日志游标或读取条数不正确")
	}
	return page, nil
}
