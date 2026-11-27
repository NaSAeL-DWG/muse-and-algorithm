package logmonitor

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func appendTestEntry(buffer *Buffer, number int) {
	record := slog.NewRecord(time.Now(), slog.LevelInfo, "任务开始处理", 0)
	record.Add("jobId", "job_"+strconv.Itoa(number))
	buffer.append(record, nil)
}

func TestContinuousPagesExpiryAndRestart(t *testing.T) {
	buffer := NewBuffer(3)
	empty, err := buffer.Read("", 1)
	if err != nil || len(empty.Items) != 0 || empty.NextCursor == "" {
		t.Fatalf("空缓冲缺少水位: %+v %v", empty, err)
	}
	for number := 1; number <= 5; number++ {
		appendTestEntry(buffer, number)
	}
	first, err := buffer.Read("", 1)
	if err != nil || len(first.Items) != 1 || first.Items[0].Attributes["jobId"] != "job_3" || !first.HasMore || first.Reset || first.Capacity != 3 {
		t.Fatalf("首批记录不正确: %+v %v", first, err)
	}
	next, err := buffer.Read(first.NextCursor, 500)
	if err != nil || len(next.Items) != 2 || next.Items[0].Attributes["jobId"] != "job_4" || next.Items[1].Attributes["jobId"] != "job_5" || next.HasMore {
		t.Fatalf("增量存在遗漏或重复: %+v %v", next, err)
	}
	idle, err := buffer.Read(next.NextCursor, 2)
	if err != nil || len(idle.Items) != 0 || idle.NextCursor != next.NextCursor {
		t.Fatalf("无新日志时水位改变: %+v %v", idle, err)
	}
	expired, err := buffer.Read(empty.NextCursor, 2)
	if err != nil || !expired.Reset || expired.ResetReason != "expired" || len(expired.Items) != 2 || !expired.HasMore {
		t.Fatalf("过期游标未明确重置: %+v %v", expired, err)
	}
	boundary, err := buffer.Read(buffer.cursor(2), 3)
	if err != nil || boundary.Reset || len(boundary.Items) != 3 {
		t.Fatalf("完整保留的增量被误判丢失: %+v %v", boundary, err)
	}
	restarted := NewBuffer(3)
	appendTestEntry(restarted, 6)
	reset, err := restarted.Read(next.NextCursor, 2)
	if err != nil || !reset.Reset || reset.ResetReason != "restart" || len(reset.Items) != 1 {
		t.Fatalf("进程重启未明确重置: %+v %v", reset, err)
	}
	first.Items[0].Attributes["jobId"] = "changed"
	unchanged, _ := buffer.Read("", 1)
	if unchanged.Items[0].Attributes["jobId"] != "job_3" {
		t.Fatal("响应改写了缓冲区")
	}
}

func TestInvalidCursorAndLimit(t *testing.T) {
	buffer := NewBuffer(3)
	for _, cursor := range []string{"wrong", "short:1", strings.Repeat("a", 70) + ":0", buffer.instance + ":-1", buffer.instance + ":18446744073709551616", buffer.instance + ":1", buffer.instance + ":0:1"} {
		if _, err := buffer.Read(cursor, 1); !errors.Is(err, ErrInvalidCursor) {
			t.Fatalf("非法游标通过: %q %v", cursor, err)
		}
	}
	for _, limit := range []int{-1, 0, 501} {
		if _, err := buffer.Read("", limit); !errors.Is(err, ErrInvalidCursor) {
			t.Fatalf("非法条数通过: %d %v", limit, err)
		}
	}
	if len(NewBuffer(Capacity+1).entries) != Capacity {
		t.Fatal("缓冲区超过固定容量")
	}
}

func TestSafeProjectionSanitizesEveryOutputAndBoundsFields(t *testing.T) {
	var output bytes.Buffer
	logger, buffer := Attach(slog.New(slog.NewJSONHandler(&output, nil)))
	logger.Info("任务开始处理", "jobId", "job_safe", "apiKey", "sk-private-key", "error", errors.New("upstream-secret"), "requestId", "https://user:password@provider.invalid", "stage", strings.Repeat("A", 1000), "body", map[string]string{"password": "body-secret"}, "durationMs", 10)
	logger.Error("upstream-secret-response", "authorization", "Bearer private-token", "cookie", "private-cookie")
	logger.With("activityId", "activity_safe").WithGroup("request").With("jobId", "private-group").Info("审核检查完成", "route", "/private-group")
	logger.Info("HTTP请求完成", "route", "/api/artworks")
	page, err := buffer.Read("", 10)
	if err != nil || len(page.Items) != 3 {
		t.Fatal(page, err)
	}
	raw, _ := json.Marshal(page)
	for _, forbidden := range []string{"sk-private-key", "upstream-secret", "password", "body-secret", "private-token", "private-cookie", "private-group", strings.Repeat("A", 65)} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("内存日志含敏感或越界内容: %s", forbidden)
		}
		if strings.Contains(output.String(), forbidden) {
			t.Fatalf("标准输出含敏感或越界内容: %s", forbidden)
		}
	}
	if page.Items[0].Message != "任务开始处理" || page.Items[0].Attributes["jobId"] != "job_safe" || page.Items[0].Attributes["durationMs"] != int64(10) || len(page.Items[0].Attributes) != 2 {
		t.Fatalf("安全字段投影不正确: %+v", page.Items[0])
	}
	if page.Items[1].Message != "应用日志" || page.Items[2].Attributes["activityId"] != "activity_safe" || len(page.Items[2].Attributes) != 1 {
		t.Fatal("动态消息或分组字段未隔离")
	}
	if !strings.Contains(output.String(), "任务开始处理") {
		t.Fatal("标准日志输出丢失")
	}
	if page.Items[0].Service != "Image_Generation" || page.Items[0].Operation != "Start" || !strings.Contains(output.String(), "INFO: [Image_Generation](Start): 任务开始处理") {
		t.Fatal("核心服务格式缺失")
	}
	if _, again := Attach(logger.With("jobId", "job_other")); again != buffer {
		t.Fatal("重复附加创建了独立日志流")
	}
}

func TestConcurrentBufferRemainsBoundedAndOrdered(t *testing.T) {
	logger, buffer := Attach(slog.New(slog.NewJSONHandler(io.Discard, nil)))
	var workers sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for number := 0; number < 250; number++ {
				logger.Info("任务开始处理", "jobId", "job_concurrent")
				if _, err := buffer.Read("", 10); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	workers.Wait()
	page, err := buffer.Read("", 500)
	if err != nil || len(page.Items) != 500 || !page.HasMore || buffer.size != Capacity || len(buffer.entries) != Capacity {
		t.Fatalf("并发后容量或分页异常: %+v %v", page, err)
	}
	previous := uint64(1000)
	for {
		for _, entry := range page.Items {
			_, raw, _ := strings.Cut(entry.ID, ":")
			sequence, err := strconv.ParseUint(raw, 10, 64)
			if err != nil || sequence != previous+1 {
				t.Fatalf("日志序号重复或缺失: %d -> %d", previous, sequence)
			}
			previous = sequence
		}
		if !page.HasMore {
			break
		}
		page, err = buffer.Read(page.NextCursor, 500)
		if err != nil {
			t.Fatal(err)
		}
	}
	if previous != 2000 {
		t.Fatalf("并发日志未完整保存最近1000条: %d", previous)
	}
}
