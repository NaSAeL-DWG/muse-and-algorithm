package logmonitor

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"ai-gallery/backend/internal/ai"
)

const (
	MaxFileSizeMB = 20
	MaxFiles      = 5
)

var errFileQuota = errors.New("日志文件已达到保存上限，请归档现有文件后重新启用")

type FileConfig struct {
	FileEnabled   bool   `json:"fileEnabled"`
	FileWriting   bool   `json:"fileWriting"`
	FileError     string `json:"fileError,omitempty"`
	MaxFileSizeMB int    `json:"maxFileSizeMB"`
	MaxFiles      int    `json:"maxFiles"`
}

type fileWriter struct {
	mu       sync.Mutex
	dir      string
	enabled  bool
	failure  string
	file     *os.File
	size     int64
	slot     int
	maxBytes int64
	maxFiles int
}

// ConfigureFiles 仅在固定目录追加日志，关闭后保留所有文件；分段额度耗尽时暂停写入。
func (b *Buffer) ConfigureFiles(directory string, enabled bool) error {
	w := &b.files
	w.mu.Lock()
	defer w.mu.Unlock()
	w.close()
	w.dir, w.enabled, w.failure = directory, enabled, ""
	if w.maxBytes == 0 {
		w.maxBytes, w.maxFiles = MaxFileSizeMB<<20, MaxFiles
	}
	if !enabled {
		return nil
	}
	err := w.open()
	if err != nil {
		w.failure = safeFileError(err)
		if errors.Is(err, errFileQuota) {
			return nil
		}
	}
	return err
}

// FileConfig 区分持久化开关与当前实际写入状态，额度或磁盘异常保留可读原因。
func (b *Buffer) FileConfig() FileConfig {
	w := &b.files
	w.mu.Lock()
	defer w.mu.Unlock()
	return FileConfig{FileEnabled: w.enabled, FileWriting: w.enabled && w.file != nil && w.failure == "", FileError: w.failure, MaxFileSizeMB: MaxFileSizeMB, MaxFiles: MaxFiles}
}

func (b *Buffer) CloseFiles() {
	w := &b.files
	w.mu.Lock()
	defer w.mu.Unlock()
	w.close()
}

func safeFileError(err error) string {
	return ai.SanitizeDiagnostic(err.Error(), ai.Config{}, 500)
}

func (w *fileWriter) close() {
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
	}
}

// open 顺序复用尚有容量的分段；固定槽位只追加，避免覆盖历史与无限增长。
func (w *fileWriter) open() error {
	if err := os.MkdirAll(w.dir, 0700); err != nil {
		return err
	}
	last := 0
	for slot := 1; slot <= w.maxFiles; slot++ {
		path := filepath.Join(w.dir, fmt.Sprintf("service-%d.log", slot))
		info, err := os.Lstat(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil {
			if !info.Mode().IsRegular() {
				return errors.New("日志分段路径需要是普通文件")
			}
			last = slot
		}
	}
	w.slot = max(1, last)
	path := filepath.Join(w.dir, fmt.Sprintf("service-%d.log", w.slot))
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return err
	}
	w.file, w.size = file, info.Size()
	if w.size >= w.maxBytes {
		w.close()
		return w.next()
	}
	return nil
}

// append 返回首次停写原因，由调用方写入内存与标准输出，避免错误递归写盘。
func (w *fileWriter) append(entry Entry) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.enabled || w.failure != "" || w.file == nil {
		return ""
	}
	data, _ := json.Marshal(entry)
	data = append(data, '\n')
	if int64(len(data)) > w.maxBytes {
		w.failure = "单条日志超过文件容量上限"
		w.close()
		return w.failure
	}
	if w.size+int64(len(data)) > w.maxBytes {
		w.close()
		if err := w.next(); err != nil {
			w.failure = safeFileError(err)
			return w.failure
		}
	}
	count, err := w.file.Write(data)
	w.size += int64(count)
	if err != nil {
		w.failure = safeFileError(err)
		w.close()
		return w.failure
	}
	return ""
}

func (w *fileWriter) next() error {
	for slot := w.slot + 1; slot <= w.maxFiles; slot++ {
		path := filepath.Join(w.dir, fmt.Sprintf("service-%d.log", slot))
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return err
		}
		w.file, w.slot, w.size = file, slot, 0
		return nil
	}
	return errFileQuota
}
