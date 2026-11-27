package logmonitor

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"ai-gallery/backend/internal/ai"
)

const Capacity = 1000

var ErrInvalidCursor = errors.New("invalid log cursor")

type Entry struct {
	ID         string         `json:"id"`
	Time       string         `json:"time"`
	Level      string         `json:"level"`
	Service    string         `json:"service"`
	Operation  string         `json:"operation"`
	Message    string         `json:"message"`
	Details    string         `json:"details,omitempty"`
	Attributes map[string]any `json:"attributes"`
}

type Page struct {
	Items       []Entry `json:"items"`
	NextCursor  string  `json:"nextCursor"`
	HasMore     bool    `json:"hasMore"`
	Reset       bool    `json:"reset"`
	ResetReason string  `json:"resetReason"`
	Capacity    int     `json:"capacity"`
}

// Buffer 仅保存当前进程最近的有界日志，游标包含进程标识和单调序号。
type Buffer struct {
	mu       sync.RWMutex
	instance string
	entries  []Entry
	start    int
	size     int
	sequence uint64
	files    fileWriter
}

func NewBuffer(capacity int) *Buffer {
	if capacity < 1 || capacity > Capacity {
		capacity = Capacity
	}
	return &Buffer{instance: rand.Text(), entries: make([]Entry, capacity)}
}

// Attach 为已有输出增加内存日志投影，重复调用沿用同一缓冲区。
func Attach(logger *slog.Logger) (*slog.Logger, *Buffer) {
	if logger == nil {
		logger = slog.Default()
	}
	if existing, ok := logger.Handler().(*handler); ok {
		return logger, existing.buffer
	}
	buffer := NewBuffer(Capacity)
	return slog.New(&handler{output: logger.Handler(), buffer: buffer}), buffer
}

func (b *Buffer) cursor(sequence uint64) string {
	return b.instance + ":" + strconv.FormatUint(sequence, 10)
}

// Read 返回游标后的连续记录；过期或旧进程游标从当前最早记录恢复。
func (b *Buffer) Read(after string, limit int) (Page, error) {
	if limit < 1 || limit > 500 {
		return Page{}, ErrInvalidCursor
	}
	var instance string
	var sequence uint64
	if after != "" {
		var raw string
		var ok bool
		instance, raw, ok = strings.Cut(after, ":")
		if !ok || len(instance) < 16 || len(instance) > 64 || !identifier(instance) || raw == "" {
			return Page{}, ErrInvalidCursor
		}
		var err error
		sequence, err = strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return Page{}, ErrInvalidCursor
		}
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	page := Page{Items: []Entry{}, Capacity: len(b.entries)}
	oldest := b.sequence - uint64(b.size) + 1
	if after == "" {
		sequence = oldest - 1
	} else if instance != b.instance {
		page.Reset, page.ResetReason = true, "restart"
		sequence = oldest - 1
	} else if sequence > b.sequence {
		return Page{}, ErrInvalidCursor
	} else if sequence < oldest-1 {
		page.Reset, page.ResetReason = true, "expired"
		sequence = oldest - 1
	}
	remaining := b.sequence - sequence
	count := min(uint64(limit), remaining)
	for offset := uint64(0); offset < count; offset++ {
		index := (b.start + int(sequence-oldest+1+offset)) % len(b.entries)
		entry := b.entries[index]
		// 返回副本，调用者不能通过响应对象改写环形缓冲中的字段。
		entry.Attributes = cloneAttributes(entry.Attributes)
		page.Items = append(page.Items, entry)
	}
	sequence += count
	page.NextCursor = b.cursor(sequence)
	page.HasMore = sequence < b.sequence
	return page, nil
}

func project(record slog.Record, attributes []slog.Attr) Entry {
	event, exists := events[record.Message]
	if !exists {
		event = eventType{"System", "Event"}
	}
	entry := Entry{Time: record.Time.UTC().Format(time.RFC3339Nano), Level: record.Level.String(), Service: event.service, Operation: event.operation, Message: "应用日志", Attributes: map[string]any{}}
	if exists {
		entry.Message = record.Message
	}
	collect := func(attribute slog.Attr) {
		if attribute.Key == "details" && attribute.Value.Kind() == slog.KindString {
			entry.Details = ai.SanitizeDiagnostic(attribute.Value.String(), ai.Config{}, 4096)
			return
		}
		if value, ok := safeAttribute(attribute); ok {
			entry.Attributes[attribute.Key] = value
		}
	}
	for _, attribute := range attributes {
		collect(attribute)
	}
	record.Attrs(func(attribute slog.Attr) bool {
		collect(attribute)
		return true
	})
	return entry
}

func (b *Buffer) append(record slog.Record, attributes []slog.Attr) {
	if record.Message != "HTTP请求完成" {
		b.store(project(record, attributes))
	}
}

func (b *Buffer) store(entry Entry) Entry {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sequence++
	entry.ID = b.cursor(b.sequence)
	index := (b.start + b.size) % len(b.entries)
	if b.size == len(b.entries) {
		b.start = (b.start + 1) % len(b.entries)
	} else {
		b.size++
	}
	b.entries[index] = entry
	return entry
}

type handler struct {
	output     slog.Handler
	buffer     *Buffer
	attributes []slog.Attr
	grouped    bool
}

func (h *handler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.output.Enabled(ctx, level)
}

func (h *handler) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == "HTTP请求完成" {
		return nil
	}
	if h.grouped {
		// 分组字段不参与白名单投影，避免嵌套载荷绕过字段约束。
		record = slog.NewRecord(record.Time, record.Level, record.Message, record.PC)
	}
	entry := h.buffer.store(project(record, h.attributes))
	err := h.output.Handle(ctx, outputRecord(entry, record.Level))
	if failure := h.buffer.files.append(entry); failure != "" {
		warning := slog.NewRecord(time.Now(), slog.LevelWarn, "日志文件写入暂停", 0)
		warning.Add("details", failure)
		stopped := h.buffer.store(project(warning, nil))
		_ = h.output.Handle(ctx, outputRecord(stopped, slog.LevelWarn))
	}
	return err
}

// outputRecord 让标准输出、文件和后台共用安全投影，任意原始字段均不进入输出。
func outputRecord(entry Entry, level slog.Level) slog.Record {
	record := slog.NewRecord(time.Now(), level, fmt.Sprintf("%s: [%s](%s): %s", entry.Level, entry.Service, entry.Operation, entry.Message), 0)
	for key, value := range entry.Attributes {
		record.Add(key, value)
	}
	if entry.Details != "" {
		record.Add("details", entry.Details)
	}
	return record
}

func (h *handler) WithAttrs(attributes []slog.Attr) slog.Handler {
	copy := *h
	copy.attributes = append(append([]slog.Attr{}, h.attributes...), attributes...)
	if h.grouped {
		copy.attributes = h.attributes
	}
	return &copy
}

func (h *handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	copy := *h
	copy.grouped = true
	return &copy
}

func cloneAttributes(attributes map[string]any) map[string]any {
	copy := make(map[string]any, len(attributes))
	for key, value := range attributes {
		copy[key] = value
	}
	return copy
}

type eventType struct{ service, operation string }

var events = map[string]eventType{
	"环境文件读取失败": {"System", "LoadEnvironment"}, "服务退出": {"System", "Shutdown"}, "HTTP服务启动": {"System", "Start"},
	"请求处理异常": {"System", "Panic"}, "活动查询失败": {"Gallery", "LoadActivity"}, "接口处理失败": {"System", "Handle"},
	"任务领取失败": {"Image_Generation", "Claim"}, "任务阶段失败": {"Image_Generation", "Fail"}, "任务处理异常": {"Image_Generation", "Panic"},
	"归档清单状态保留待核对": {"Media_Storage", "Archive"}, "归档旧媒体保留原位": {"Media_Storage", "Archive"},
	"任务提交成功": {"Image_Generation", "Submit"}, "任务开始处理": {"Image_Generation", "Start"}, "任务阶段推进": {"Image_Generation", "Advance"},
	"任务处理结束": {"Image_Generation", "Finish"}, "审核调用完成": {"Content_Moderation", "Check"}, "审核检查完成": {"Content_Moderation", "Complete"},
	"作品处理完成": {"Gallery", "Publish"}, "绘图调用开始": {"Image_Generation", "Generate"}, "绘图调用完成": {"Image_Generation", "Complete"},
	"人机验证未通过": {"Captcha", "Verify"}, "人机验证通过": {"Captcha", "Verify"}, "可信代理配置无效": {"System", "ConfigureProxy"},
	"人机验证服务异常": {"Captcha", "Verify"}, "人机认证配置已更新": {"Admin_Config", "SaveCaptcha"},
	"管理员登录成功": {"Admin_Config", "Login"}, "管理员登录失败": {"Admin_Config", "Login"}, "管理员退出": {"Admin_Config", "Logout"},
	"配置草稿已保存": {"Admin_Config", "Save"}, "配置已激活": {"Admin_Config", "Activate"}, "配置能力测试完成": {"Admin_Config", "Test"},
	"活动配置已保存": {"Admin_Config", "SaveActivity"}, "画风配置已保存": {"Admin_Config", "SaveStyle"}, "关键词配置已保存": {"Admin_Config", "SaveKeywords"},
	"生图配额已补给": {"Admin_Config", "ResetQuota"}, "生图配额回退图库": {"Image_Generation", "QuotaFallback"},
	"国内节点调用失败": {"Domestic_Node", "Request"}, "国内节点任务失败": {"Domestic_Node", "Generate"}, "国内节点审核失败": {"Domestic_Node", "Moderate"},
	"媒体已存储": {"Media_Storage", "Save"}, "素材已入库": {"Media_Storage", "Import"}, "媒体访问失败": {"Media_Storage", "Access"},
	"海报生成完成": {"Poster", "Generate"}, "海报生成失败": {"Poster", "Generate"}, "作品管理完成": {"Gallery", "Manage"},
	"任务恢复完成": {"System", "Recover"}, "日志文件设置已保存": {"Admin_Config", "ConfigureLogs"}, "日志文件写入暂停": {"System", "WriteLogs"},
}

// safeAttribute 只接受有限标量字段，不调用任意对象的 String 或 LogValue。
func safeAttribute(attribute slog.Attr) (any, bool) {
	value := attribute.Value
	switch attribute.Key {
	case "requestId", "jobId", "activityId", "artworkId", "archiveId", "assetId", "runId":
		return safeString(value, 128, identifier)
	case "stage", "checkKind", "verdict", "errorCode", "source", "action", "configKind", "provider", "purpose":
		return safeString(value, 64, code)
	case "status":
		if value.Kind() == slog.KindString {
			return safeString(value, 64, code)
		}
		if value.Kind() == slog.KindInt64 && value.Int64() >= 100 && value.Int64() <= 599 {
			return value.Int64(), true
		}
	case "method":
		return safeString(value, 12, func(text string) bool {
			return strings.Contains("|GET|HEAD|POST|PUT|PATCH|DELETE|OPTIONS|CONNECT|TRACE|", "|"+text+"|")
		})
	case "route":
		return safeString(value, 160, func(text string) bool {
			for _, character := range text {
				if !asciiIdentifier(character) && character != '/' && character != ':' && character != '*' {
					return false
				}
			}
			return strings.HasPrefix(text, "/")
		})
	case "fileEnabled":
		if value.Kind() == slog.KindBool {
			return value.Bool(), true
		}
	case "durationMs", "attempt", "configVersion":
		if value.Kind() == slog.KindInt64 && value.Int64() >= 0 {
			return value.Int64(), true
		}
	}
	return nil, false
}

func safeString(value slog.Value, maximum int, valid func(string) bool) (any, bool) {
	if value.Kind() != slog.KindString {
		return nil, false
	}
	text := value.String()
	if text == "" || len(text) > maximum || !valid(text) {
		return nil, false
	}
	return text, true
}

func identifier(text string) bool {
	for _, character := range text {
		if !asciiIdentifier(character) && character != '.' {
			return false
		}
	}
	return true
}

func asciiIdentifier(character rune) bool {
	return character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' || character == '_' || character == '-'
}

func code(text string) bool {
	for _, character := range text {
		if !(character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' || character == '_') {
			return false
		}
	}
	return true
}
