// Package ai 提供单次供应商调用；次数、退避与阶段截止时间由持久化执行器管理。
package ai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"ai-gallery/backend/internal/media"
)

type Config struct {
	Provider string        `json:"provider,omitempty"`
	BaseURL  string        `json:"baseUrl"`
	APIKey   string        `json:"-"`
	APIKeys  []string      `json:"-"`
	Size     string        `json:"size,omitempty"`
	Model    string        `json:"model"`
	Timeout  time.Duration `json:"-"`
	// MaxRetries 用于配置快照；本包不会自动重试。
	MaxRetries          int      `json:"maxRetries"`
	AuthCooldownSeconds *int     `json:"authCooldownSeconds,omitempty"`
	ResponseFormat      string   `json:"responseFormat"`
	Policy              string   `json:"policy"`
	AllowedImageHosts   []string `json:"allowedImageHosts"`
	AllowHTTP           bool     `json:"allowHttp"`
	IdempotencyKey      string   `json:"-"`
	SupportsIdempotency bool     `json:"supportsIdempotency"`
}

// CallError 可供执行器分类和持久化；Error 不包含地址、密钥或上游原文。
type CallError struct {
	Code              string        `json:"code"`
	Retryable         bool          `json:"retryable"`
	Unknown           bool          `json:"unknown"`
	RetryAfter        time.Duration `json:"-"`
	Latency           time.Duration `json:"-"`
	ProviderRequestID string        `json:"providerRequestId,omitempty"`
	TaskID            string        `json:"taskId,omitempty"`
	// ResultURL 可能包含签名参数，仅供后端恢复下载；不要公开或写入日志。
	ResultURL    string `json:"-"`
	HTTPStatus   int    `json:"httpStatus,omitempty"`
	ProviderCode string `json:"providerCode,omitempty"`
	ProviderType string `json:"providerType,omitempty"`
	Detail       string `json:"detail,omitempty"`
	// SourceMessage 为后台诊断保留脱敏源错误，仅在本次调用内传递。
	SourceMessage string `json:"-"`
	Cause         error  `json:"-"`
}

func (e *CallError) Error() string { return e.Code }
func (e *CallError) Unwrap() error { return e.Cause }

type Capabilities struct {
	TaskQuery           bool     `json:"taskQuery"`
	Idempotency         bool     `json:"idempotency"`
	ResponseFormats     []string `json:"responseFormats"`
	PromptMaxCharacters int      `json:"promptMaxCharacters,omitempty"`
}

const (
	GenerationProviderOpenAI     = "OPENAI"
	GenerationProviderHuaweiMAAS = "HUAWEI_MAAS"
)

// NormalizeGenerationProvider 为旧配置和旧任务快照补齐默认协议。
func NormalizeGenerationProvider(provider string) string {
	if provider == "" {
		return GenerationProviderOpenAI
	}
	return provider
}

// GenerationCapabilities 返回当前生成适配器已实现的同步调用能力。
func GenerationCapabilities(cfg Config) Capabilities {
	if NormalizeGenerationProvider(cfg.Provider) == GenerationProviderHuaweiMAAS {
		return Capabilities{ResponseFormats: []string{"b64_json"}, PromptMaxCharacters: 800}
	}
	return Capabilities{Idempotency: cfg.SupportsIdempotency, ResponseFormats: []string{"url", "b64_json"}}
}

// ValidateGenerationPrompt 检查最终提示词，避免供应商截断最终绘图内容。
func ValidateGenerationPrompt(cfg Config, prompt string) error {
	if strings.TrimSpace(prompt) == "" || len(prompt) > 64000 {
		return &CallError{Code: "INVALID_REQUEST"}
	}
	limit := GenerationCapabilities(cfg).PromptMaxCharacters
	if limit > 0 && utf8.RuneCountInString(prompt) > limit {
		return &CallError{Code: "GENERATION_PROMPT_TOO_LONG"}
	}
	return nil
}

type callResult struct {
	body      []byte
	requestID string
	status    int
	latency   time.Duration
}

// API 请求禁止重定向，避免将 Authorization 转发到供应商配置之外的端点。
var apiClient = &http.Client{Transport: http.DefaultTransport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func endpoint(cfg Config, suffix string) (string, error) {
	if strings.TrimSpace(cfg.Model) == "" {
		return "", &CallError{Code: "INVALID_CONFIG"}
	}
	return serviceEndpoint(cfg, suffix)
}

func serviceEndpoint(cfg Config, suffix string) (string, error) {
	parsed, err := url.Parse(cfg.BaseURL)
	if err != nil || parsed.User != nil || parsed.Hostname() == "" || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Opaque != "" || parsed.Scheme != "https" && !(cfg.AllowHTTP && parsed.Scheme == "http") {
		return "", &CallError{Code: "INVALID_CONFIG"}
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/") + suffix
	return parsed.String(), nil
}

func perform(ctx context.Context, cfg Config, suffix string, payload any, generation bool, limit int64) (callResult, error) {
	var result callResult
	address, err := endpoint(cfg, suffix)
	if err != nil {
		return result, err
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return result, &CallError{Code: "INVALID_REQUEST"}
	}
	return performRequest(ctx, cfg, http.MethodPost, address, raw, generation, limit, &providerKeyPool)
}

// performRequest 统一供应商请求的认证、时限、响应上限和错误分类。
func performRequest(ctx context.Context, cfg Config, method, address string, body []byte, generation bool, limit int64, pool *credentialPool) (callResult, error) {
	var result callResult
	key, selection, err := pool.selectKey(cfg, time.Now())
	if err != nil {
		return result, err
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	requestCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var written atomic.Bool
	trace := &httptrace.ClientTrace{WroteHeaders: func() { written.Store(true) }}
	requestCtx = httptrace.WithClientTrace(requestCtx, trace)
	request, err := http.NewRequestWithContext(requestCtx, method, address, bytes.NewReader(body))
	if err != nil {
		return result, &CallError{Code: "INVALID_CONFIG"}
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		request.Header.Set("Authorization", "Bearer "+key)
	}
	if generation && cfg.SupportsIdempotency && cfg.IdempotencyKey != "" {
		request.Header.Set("Idempotency-Key", cfg.IdempotencyKey)
	}
	started := time.Now()
	response, err := apiClient.Do(request)
	result.latency = time.Since(started)
	if err != nil {
		code := "NETWORK_ERROR"
		if errors.Is(requestCtx.Err(), context.DeadlineExceeded) {
			code = "TIMEOUT"
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			code = "CANCELED"
		}
		unknown := generation && written.Load()
		return result, &CallError{Code: code, Retryable: !unknown && code != "CANCELED", Unknown: unknown, Latency: result.latency, Cause: err, SourceMessage: sanitizeDiagnostic(err.Error(), cfg, maxSourceMessageCharacters)}
	}
	defer response.Body.Close()
	result.status = response.StatusCode
	result.requestID = safeRequestID(response.Header.Get("X-Request-ID"))
	if result.requestID == "" {
		result.requestID = safeRequestID(response.Header.Get("Request-ID"))
	}
	result.body, err = io.ReadAll(io.LimitReader(response.Body, limit+1))
	result.latency = time.Since(started)
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		// HTTP状态已经明确受理边界，错误正文损坏也保留429/认证等分类。
		errorBody := result.body
		if int64(len(errorBody)) > limit {
			errorBody = nil
		}
		classified := classifyHTTP(response.StatusCode, errorBody, generation)
		diagnosticResult := result
		diagnosticResult.body = errorBody
		withResponseDetails(cfg, diagnosticResult, classified)
		classified.RetryAfter = parseRetryAfter(response.Header.Get("Retry-After"), time.Now())
		pool.recordFailure(selection, classified, time.Now())
		return result, classified
	}
	if err != nil || int64(len(result.body)) > limit {
		code := "INVALID_RESPONSE"
		if errors.Is(requestCtx.Err(), context.DeadlineExceeded) {
			code = "TIMEOUT"
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			code = "CANCELED"
		}
		failure := &CallError{
			Code:              code,
			Retryable:         !generation && code != "CANCELED",
			Unknown:           generation,
			Latency:           result.latency,
			ProviderRequestID: sanitizeDiagnostic(result.requestID, cfg, 200),
			HTTPStatus:        result.status,
		}
		if err != nil {
			failure.SourceMessage = sanitizeDiagnostic(err.Error(), cfg, maxSourceMessageCharacters)
		} else {
			failure.SourceMessage = "供应商响应正文超过读取上限"
		}
		return result, failure
	}
	return result, nil
}

func classifyHTTP(status int, body []byte, generation bool) (classified *CallError) {
	var problem struct {
		Error struct {
			Code    string `json:"code"`
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &problem)
	defer func() {
		classified.ProviderCode = safeRequestID(problem.Error.Code)
		classified.ProviderType = safeRequestID(problem.Error.Type)
		// 原始消息可能带地址和密钥，只映射固定诊断短语。
		message := strings.ToLower(problem.Error.Message)
		switch {
		case strings.Contains(message, "model") && (strings.Contains(message, "support") || strings.Contains(message, "not available")):
			classified.Detail = "上游声明当前模型或渠道不支持该请求"
		case strings.Contains(message, "model") && (strings.Contains(message, "not found") || strings.Contains(message, "invalid")):
			classified.Detail = "上游未识别指定模型"
		case strings.Contains(message, "response_format"):
			classified.Detail = "上游不接受请求的响应格式"
		case strings.Contains(message, "image") || strings.Contains(message, "图片") || strings.Contains(message, "绘图"):
			classified.Detail = "上游返回图片请求配置错误"
		default:
			classified.Detail = "上游拒绝请求，需检查渠道与模型能力"
		}
	}()
	code := strings.ToLower(problem.Error.Code + " " + problem.Error.Type)
	if status == 401 || status == 403 {
		return &CallError{Code: "AUTH_FAILED"}
	}
	if strings.Contains(code, "model_not_found") || strings.Contains(code, "invalid_model") {
		return &CallError{Code: "INVALID_MODEL"}
	}
	if status == 404 || status == 405 || status == 501 || strings.Contains(code, "unsupported") {
		return &CallError{Code: "UNSUPPORTED_CAPABILITY"}
	}
	if status == 429 {
		return &CallError{Code: "RATE_LIMITED", Retryable: true}
	}
	if status == 408 {
		return &CallError{Code: "TIMEOUT", Retryable: !generation, Unknown: generation}
	}
	if status >= 500 {
		// 生成端 5xx 可能发生在受理之后；仅明确 not_accepted 才允许再次绘图。
		if generation && !strings.Contains(code, "not_accepted") {
			return &CallError{Code: "UPSTREAM_ERROR", Unknown: true}
		}
		return &CallError{Code: "UPSTREAM_ERROR", Retryable: true}
	}
	if status >= 300 && status < 400 {
		return &CallError{Code: "UNSUPPORTED_REDIRECT"}
	}
	return &CallError{Code: "INVALID_REQUEST"}
}

func parseRetryAfter(value string, now time.Time) time.Duration {
	if seconds, err := strconv.ParseInt(strings.TrimSpace(value), 10, 32); err == nil && seconds >= 0 {
		return time.Duration(seconds) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil && at.After(now) {
		return at.Sub(now)
	}
	return 0
}
func safeRequestID(value string) string {
	if len(value) > 200 {
		return ""
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_.:", r)) {
			return ""
		}
	}
	return value
}

// Generate 调用同步 images/generations；受理状态未知时禁止执行器自动重绘。
func Generate(ctx context.Context, cfg Config, prompt string) ([]byte, string, error) {
	provider := NormalizeGenerationProvider(cfg.Provider)
	if provider != GenerationProviderOpenAI && provider != GenerationProviderHuaweiMAAS {
		return nil, "", &CallError{Code: "INVALID_CONFIG"}
	}
	if err := ValidateGenerationPrompt(cfg, prompt); err != nil {
		return nil, "", err
	}
	// 让供应商返回其原生同步格式，兼容返回URL或Base64的不同绘图模型。
	payload := map[string]any{"model": cfg.Model, "prompt": prompt, "n": 1}
	if provider == GenerationProviderHuaweiMAAS {
		// MaaS 文生图使用单图 Base64 协议，保留随机种子由上游生成。
		payload = map[string]any{"model": cfg.Model, "prompt": prompt, "response_format": "b64_json", "size": "1024x1024"}
		cfg.SupportsIdempotency = false
	}
	if cfg.Size != "" {
		payload["size"] = cfg.Size
	}
	result, err := perform(ctx, cfg, "/images/generations", payload, true, 32<<20)
	if err != nil {
		return nil, "", err
	}
	var envelope struct {
		ID   string `json:"id"`
		Data []struct {
			B64 string `json:"b64_json"`
			URL string `json:"url"`
		} `json:"data"`
	}
	if json.Unmarshal(result.body, &envelope) != nil || len(envelope.Data) != 1 {
		return nil, "", withResponseDetails(cfg, result, &CallError{Code: "GENERATION_RESULT_UNKNOWN", Unknown: true, TaskID: safeRequestID(envelope.ID)})
	}
	item := envelope.Data[0]
	if item.B64 != "" && item.URL != "" {
		return nil, "", withResponseDetails(cfg, result, &CallError{Code: "INVALID_RESPONSE"})
	}
	if item.B64 != "" {
		encoded := item.B64
		if strings.HasPrefix(encoded, "data:") {
			// 部分 MaaS 响应在 b64_json 中附带 data URI；实际格式仍由图片解码验证。
			metadata, value, found := strings.Cut(encoded, ",")
			if !found || !strings.HasPrefix(metadata, "data:image/") || !strings.HasSuffix(metadata, ";base64") {
				return nil, "", withResponseDetails(cfg, result, &CallError{Code: "INVALID_IMAGE"})
			}
			encoded = value
		}
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, "", withResponseDetails(cfg, result, &CallError{Code: "INVALID_IMAGE"})
		}
		_, mime, err := media.Decode(raw)
		if err != nil {
			return nil, "", withResponseDetails(cfg, result, &CallError{Code: "INVALID_IMAGE"})
		}
		return raw, mime, nil
	}
	if item.URL != "" {
		hosts := cfg.AllowedImageHosts
		if len(hosts) == 0 {
			if base, err := url.Parse(cfg.BaseURL); err == nil {
				hosts = []string{base.Host}
			}
		}
		raw, mime, err := media.Download(ctx, item.URL, media.DownloadOptions{AllowedHosts: hosts, AllowHTTP: cfg.AllowHTTP, Timeout: cfg.Timeout})
		if err != nil {
			failure := withResponseDetails(cfg, result, &CallError{Code: "IMAGE_DOWNLOAD_FAILED", Unknown: true, ResultURL: item.URL, TaskID: safeRequestID(envelope.ID)})
			failure.SourceMessage = sanitizeDiagnostic(err.Error(), cfg, maxSourceMessageCharacters)
			return nil, "", failure
		}
		return raw, mime, nil
	}
	return nil, "", withResponseDetails(cfg, result, &CallError{Code: "GENERATION_RESULT_UNKNOWN", Unknown: true, TaskID: safeRequestID(envelope.ID)})
}
