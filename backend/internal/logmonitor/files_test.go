package logmonitor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFilesToggleSegmentsQuotaAndSafeOutput(t *testing.T) {
	var stdout bytes.Buffer
	logger, buffer := Attach(slog.New(slog.NewJSONHandler(&stdout, nil)))
	directory := t.TempDir()
	buffer.files.maxBytes, buffer.files.maxFiles = 800, 2
	if err := buffer.ConfigureFiles(directory, true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(buffer.CloseFiles)
	logger.Error("绘图调用完成", "jobId", "job_failure", "apiKey", "private-secret", "details", "upstreamStatus=429 upstreamCode=quota_exceeded upstreamRequestId=vendor-123 Bearer private-token https://storage.invalid/image?signature=private-signature")
	first, err := os.ReadFile(filepath.Join(directory, "service-1.log"))
	if err != nil {
		t.Fatal(err)
	}
	var entry Entry
	if err := json.Unmarshal(bytes.TrimSpace(first), &entry); err != nil || entry.Service != "Image_Generation" || entry.Level != "ERROR" || !strings.Contains(entry.Details, "quota_exceeded") {
		t.Fatalf("错误详情未存盘: %+v %v", entry, err)
	}
	if err := buffer.ConfigureFiles(directory, false); err != nil {
		t.Fatal(err)
	}
	logger.Info("任务开始处理", "jobId", "job_disabled")
	disabled, _ := os.ReadFile(filepath.Join(directory, "service-1.log"))
	if !bytes.Equal(first, disabled) || buffer.FileConfig().FileEnabled || buffer.FileConfig().FileWriting {
		t.Fatal("禁用文件日志后仍有写入或历史文件改变")
	}
	if err := buffer.ConfigureFiles(directory, true); err != nil || !buffer.FileConfig().FileWriting {
		t.Fatal(err, buffer.FileConfig())
	}
	for index := 0; index < 30; index++ {
		logger.Info("任务开始处理", "jobId", fmt.Sprintf("job_%d", index))
	}
	state := buffer.FileConfig()
	if !state.FileEnabled || state.FileWriting || state.FileError == "" {
		t.Fatalf("额度耗尽未停写: %+v", state)
	}
	files, err := os.ReadDir(directory)
	if err != nil || len(files) != 2 {
		t.Fatal("分段数量无界", len(files), err)
	}
	for _, file := range files {
		info, _ := file.Info()
		if info.Size() > 800 {
			t.Fatal("分段超出容量", info.Size())
		}
		raw, _ := os.ReadFile(filepath.Join(directory, file.Name()))
		for _, secret := range []string{"private-secret", "private-token", "private-signature", "job_disabled"} {
			if bytes.Contains(raw, []byte(secret)) {
				t.Fatal("文件包含敏感或禁用期间日志", secret)
			}
		}
	}
	page, _ := buffer.Read("", 500)
	warnings := 0
	for _, entry := range page.Items {
		if entry.Message == "日志文件写入暂停" {
			warnings++
		}
	}
	if warnings != 1 || len(page.Items) != 33 || strings.Contains(stdout.String(), "private-token") {
		t.Fatal("停写警告重复、内存丢失或标准输出泄漏", warnings, len(page.Items))
	}
}
