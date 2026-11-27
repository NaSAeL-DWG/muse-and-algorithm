package trial

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
)

const (
	NoticeExhausted = "本场活动生图配额已耗尽且自动回退至本地图库，请联系管理员进行配额补给"
	NoticeReserved  = "本场活动生图配额已被处理中任务占用，已使用本地图库，请联系管理员或稍后重试"
	NoticeFallback  = "本次创作使用灵感盲盒，画面由已检查的图库抽取"
)

type APIError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *APIError) Error() string { return e.Code }

var (
	errNotFound = &APIError{"NOT_FOUND", "记录不存在或当前不可访问"}
	errConflict = &APIError{"CONFLICT", "记录已变化，请刷新后重试"}
	errInvalid  = &APIError{"INVALID_REQUEST", "请检查请求格式和字段"}
)

type Object struct {
	Variant string `json:"variant"`
	Key     string `json:"key"`
	SHA256  string `json:"sha256"`
	Bytes   int64  `json:"bytes"`
	MIME    string `json:"mime"`
	Width   int    `json:"width"`
	Height  int    `json:"height"`
}

type Manifest struct {
	Bucket  string   `json:"bucket"`
	Region  string   `json:"region"`
	Objects []Object `json:"objects"`
}

type Review struct {
	Verdict string `json:"verdict"`
	Reason  string `json:"reason"`
}

type Job struct {
	ID               string    `json:"id"`
	Prompt           string    `json:"prompt"`
	Source           string    `json:"source"`
	Status           string    `json:"status"`
	Phase            string    `json:"phase"`
	Notice           string    `json:"notice,omitempty"`
	WithdrawalReason string    `json:"withdrawalReason,omitempty"`
	Manifest         *Manifest `json:"manifest,omitempty"`
	Review           *Review   `json:"review,omitempty"`
	Error            *APIError `json:"error,omitempty"`
	CreatedAt        string    `json:"createdAt"`
	UpdatedAt        string    `json:"updatedAt"`
}

type RemoteJob struct {
	ID            string    `json:"id"`
	ContentHash   string    `json:"contentHash"`
	Source        string    `json:"source"`
	Phase         string    `json:"phase"`
	ResultVersion int64     `json:"resultVersion"`
	Manifest      *Manifest `json:"manifest,omitempty"`
	Review        *Review   `json:"review,omitempty"`
	Error         *APIError `json:"error,omitempty"`
	CreatedAt     string    `json:"createdAt"`
	UpdatedAt     string    `json:"updatedAt"`
}

type Submission struct {
	ActivityID  string `json:"activityId"`
	Source      string `json:"source"`
	Prompt      string `json:"prompt"`
	FinalPrompt string `json:"finalPrompt"`
	ContentHash string `json:"contentHash"`
}

type CreateRequest struct {
	Prompt      string `json:"prompt"`
	StylePrompt string `json:"stylePrompt,omitempty"`
	Source      string `json:"source,omitempty"`
}

type Quota struct {
	Limit     *int64 `json:"limit"`
	Remaining *int64 `json:"remaining"`
	Reserved  int64  `json:"reserved"`
	Available *int64 `json:"available"`
	Version   int64  `json:"version"`
	Notice    string `json:"notice"`
}

type WorkerHealth struct {
	OK             bool   `json:"ok"`
	Message        string `json:"message,omitempty"`
	StorageMode    string `json:"storageMode,omitempty"`
	GenerationMode string `json:"generationMode,omitempty"`
}

type Links struct {
	ExpiresAt string            `json:"expiresAt"`
	URLs      map[string]string `json:"urls"`
}

type storedJob struct {
	Job
	FinalPrompt      string
	ContentHash      string
	RemoteVersion    int64
	RemoteDigest     string
	QuotaState       string
	PrecheckSnapshot []byte
	PrecheckState    string
	PrecheckAttempts int
	PrecheckDeadline string
	PollFailures     int
}

var (
	idPattern        = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)
	keyPattern       = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
	hashPattern      = regexp.MustCompile(`^[a-f0-9]{64}$`)
	stablePattern    = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	errorCodePattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,79}$`)
	secretPattern    = regexp.MustCompile(`(?i)(bearer\s+\S+|sk[-_][a-z0-9]{8,}|(?:api[_-]?key|secret|token)\s*[:=]\s*\S+|[a-z0-9_+/=-]{100,})`)
)

func nowString() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// contentHash 按独立节点契约生成摘要，保留原始中文和 HTML 字符。
func contentHash(activityID, source, prompt, finalPrompt string) string {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode([]string{activityID, source, prompt, finalPrompt})
	digest := sha256.Sum256(bytes.TrimSuffix(encoded.Bytes(), []byte("\n")))
	return hex.EncodeToString(digest[:])
}

func validManifest(m *Manifest) bool {
	if m == nil || !stablePattern.MatchString(m.Bucket) || !stablePattern.MatchString(m.Region) || len(m.Objects) != 3 {
		return false
	}
	seen := make(map[string]bool, 3)
	for _, object := range m.Objects {
		if (object.Variant != "original" && object.Variant != "display" && object.Variant != "thumbnail") || seen[object.Variant] {
			return false
		}
		seen[object.Variant] = true
		if !hashPattern.MatchString(object.SHA256) || object.Bytes < 1 || object.Bytes > 50<<20 || object.Width < 1 || object.Height < 1 || object.Width > 20000 || object.Height > 20000 || int64(object.Width)*int64(object.Height) > 80_000_000 {
			return false
		}
		if object.MIME != "image/jpeg" && object.MIME != "image/png" && object.MIME != "image/webp" {
			return false
		}
		if object.Key == "" || len(object.Key) > 1024 || strings.HasPrefix(object.Key, "/") || strings.ContainsAny(object.Key, "\\?#") || strings.Contains(object.Key, "://") || strings.IndexFunc(object.Key, unicode.IsControl) >= 0 {
			return false
		}
		for _, segment := range strings.Split(object.Key, "/") {
			if segment == "" || segment == "." || segment == ".." {
				return false
			}
		}
	}
	return true
}

func validRemote(remote RemoteJob, local storedJob) bool {
	if remote.ID != local.ID || remote.Source != local.Source || remote.ContentHash != local.ContentHash || remote.ResultVersion < 1 {
		return false
	}
	switch remote.Phase {
	case "QUEUED", "GENERATING", "UPLOADING", "STORED", "REVIEWING", "COMPLETED", "FAILED", "UNKNOWN":
	default:
		return false
	}
	if remote.Manifest != nil && !validManifest(remote.Manifest) {
		return false
	}
	if (remote.Phase == "STORED" || remote.Phase == "REVIEWING" || remote.Phase == "COMPLETED") && remote.Manifest == nil {
		return false
	}
	if remote.Review != nil {
		if len([]rune(remote.Review.Reason)) > 300 {
			return false
		}
		switch remote.Review.Verdict {
		case "PASS", "DENIED", "SKIPPED", "ERROR":
		default:
			return false
		}
	}
	return remote.Phase != "COMPLETED" || remote.Review != nil
}

func validLinks(links Links) bool {
	expires, err := time.Parse(time.RFC3339, links.ExpiresAt)
	if err != nil || !expires.After(time.Now()) || expires.After(time.Now().Add(time.Hour)) || len(links.URLs) != 3 {
		return false
	}
	for _, variant := range []string{"original", "display", "thumbnail"} {
		raw := links.URLs[variant]
		if len(raw) > 8192 {
			return false
		}
		parsed, err := url.Parse(raw)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
			return false
		}
	}
	return true
}

func encode(value any) string {
	data, _ := json.Marshal(value)
	return string(data)
}

// safeWorkerError 保留可定位故障的节点错误码与脱敏说明，公共结果另行省略错误字段。
func safeWorkerError(remote *APIError) *APIError {
	if remote == nil {
		return nil
	}
	fallback := &APIError{"WORKER_PROCESSING_ERROR", "国内节点处理遇到异常，请查看节点状态"}
	if !errorCodePattern.MatchString(remote.Code) || len([]rune(remote.Message)) > 500 || strings.TrimSpace(remote.Message) == "" || strings.Contains(strings.ToLower(remote.Message), "data:") || secretPattern.MatchString(remote.Message) || strings.IndexFunc(remote.Message, unicode.IsControl) >= 0 {
		return fallback
	}
	return &APIError{Code: remote.Code, Message: remote.Message}
}

func asAPIError(err error) *APIError {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr
	}
	return &APIError{"INTERNAL_ERROR", "服务暂时不可用，请稍后重试"}
}
