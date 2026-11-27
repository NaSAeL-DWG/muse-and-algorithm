// Package domestic 通过受保护的 JSON 协议协调国内图片任务，主节点只接收对象元数据。
package domestic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"ai-gallery/backend/internal/ai"
)

type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

type Error struct {
	Code    string       `json:"code"`
	Message string       `json:"message"`
	Status  int          `json:"-"`
	Details *Diagnostics `json:"details,omitempty"`
}

type Diagnostics struct {
	UpstreamStatus    int    `json:"upstreamStatus,omitempty"`
	UpstreamCode      string `json:"upstreamCode,omitempty"`
	UpstreamType      string `json:"upstreamType,omitempty"`
	UpstreamRequestID string `json:"upstreamRequestId,omitempty"`
	SourceMessage     string `json:"sourceMessage,omitempty"`
}

func (e *Error) Error() string { return e.Code }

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
	Verdict           string    `json:"verdict"`
	Reason            string    `json:"reason"`
	Categories        []string  `json:"categories,omitempty"`
	ProviderRequestID string    `json:"providerRequestId,omitempty"`
	Attempts          int       `json:"attempts,omitempty"`
	AttemptRecords    []Attempt `json:"attemptRecords,omitempty"`
}

type Attempt struct {
	AttemptNumber     int     `json:"attemptNumber"`
	ProviderRequestID string  `json:"providerRequestId"`
	Verdict           *string `json:"verdict"`
	ErrorCode         *string `json:"errorCode"`
	LatencyMS         int64   `json:"latencyMs"`
	CreatedAt         string  `json:"createdAt"`
}
type Job struct {
	CanRecover    bool      `json:"canRecover"`
	ID            string    `json:"id"`
	AssetID       string    `json:"assetId"`
	Source        string    `json:"source"`
	Phase         string    `json:"phase"`
	ResultVersion int64     `json:"resultVersion"`
	Manifest      *Manifest `json:"manifest,omitempty"`
	Review        *Review   `json:"review,omitempty"`
	Error         *Error    `json:"error,omitempty"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}
type Asset struct {
	ID         string    `json:"id"`
	Kind       string    `json:"kind"`
	ActivityID string    `json:"activityId"`
	Manifest   Manifest  `json:"manifest"`
	Width      int       `json:"width"`
	Height     int       `json:"height"`
	MIME       string    `json:"mime"`
	SHA256     string    `json:"sha256"`
	CreatedAt  time.Time `json:"createdAt"`
}
type ReviewRun struct {
	ID      string  `json:"id"`
	AssetID string  `json:"assetId"`
	Status  string  `json:"status"`
	Review  *Review `json:"review,omitempty"`
	Error   *Error  `json:"error,omitempty"`
}
type Link struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expiresAt"`
}
type Links struct {
	URLs      map[string]string `json:"urls"`
	ExpiresAt time.Time         `json:"expiresAt"`
}
type Poster struct {
	Status    string    `json:"status"`
	URL       string    `json:"url,omitempty"`
	ExpiresAt time.Time `json:"expiresAt,omitempty"`
	Error     *Error    `json:"error,omitempty"`
	ErrorCode string    `json:"errorCode,omitempty"`
}

// New 验证节点根地址；节点连接可以通过本机 SSH 隧道使用 HTTP。
func New(baseURL, token string) (*Client, error) {
	if baseURL == "" {
		return nil, nil
	}
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") || len(token) < 24 || strings.TrimSpace(token) != token {
		return nil, errors.New("国内节点地址或令牌配置不完整")
	}
	if u.Scheme == "http" {
		host := u.Hostname()
		ip := net.ParseIP(host)
		if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return nil, errors.New("国内节点使用 HTTPS 或本机 HTTP 隧道")
		}
	}
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), Token: token, HTTP: &http.Client{Timeout: 25 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

// JSON 只交换受限 JSON，禁止把远端图片流透传进任务处理。
func (c *Client) JSON(ctx context.Context, method, path string, input, output any) error {
	var body io.Reader
	keys := []string{}
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
		var fields any
		if json.Unmarshal(data, &fields) == nil {
			keys = diagnosticKeys(fields)
		}
	}
	return c.request(ctx, method, path, body, "application/json", output, keys)
}

// Upload 有界流式传输管理员上传或旧媒体原图，主节点保持原文件位置。
func (c *Client) Upload(ctx context.Context, id, kind, activityID string, body io.Reader) (Asset, error) {
	var output Asset
	err := c.request(ctx, http.MethodPut, "/internal/v1/assets/"+url.PathEscape(id)+"/content?kind="+url.QueryEscape(kind)+"&activityId="+url.QueryEscape(activityID), io.LimitReader(body, 20<<20+1), "application/octet-stream", &output, nil)
	return output, err
}
func (c *Client) request(ctx context.Context, method, path string, body io.Reader, contentType string, output any, keys []string) error {
	diagnosticConfig := ai.Config{APIKey: c.Token, APIKeys: keys}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", contentType)
	res, err := c.HTTP.Do(req)
	if err != nil {
		return &Error{Code: "NODE_UNAVAILABLE", Status: 503, Details: &Diagnostics{SourceMessage: ai.SanitizeDiagnostic(err.Error(), diagnosticConfig, 2000)}}
	}
	defer res.Body.Close()
	data, readErr := io.ReadAll(io.LimitReader(res.Body, (4<<20)+1))
	if readErr != nil || len(data) > 4<<20 {
		message := "国内节点响应超过读取上限"
		if readErr != nil {
			message = ai.SanitizeDiagnostic(readErr.Error(), diagnosticConfig, 2000)
		}
		return &Error{Code: "INVALID_NODE_RESPONSE", Status: 502, Details: &Diagnostics{UpstreamStatus: res.StatusCode, SourceMessage: message}}
	}
	mediaType, _, typeErr := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if typeErr != nil || mediaType != "application/json" {
		message := "国内节点返回非JSON响应"
		// 网关纯文本错误保留可诊断原因；响应只取有界片段并清除请求秘密。
		if res.StatusCode >= 400 && len(data) > 0 {
			message += ": " + ai.SanitizeDiagnostic(string(data[:min(len(data), 8192)]), diagnosticConfig, 2000)
		}
		return &Error{Code: "INVALID_NODE_RESPONSE", Status: 502, Details: &Diagnostics{UpstreamStatus: res.StatusCode, UpstreamRequestID: ai.SanitizeDiagnostic(res.Header.Get("X-Request-ID"), diagnosticConfig, 200), SourceMessage: message}}
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		value := Error{Code: "NODE_REQUEST_FAILED", Status: res.StatusCode}
		var remote Error
		if json.Unmarshal(data, &remote) == nil && validCode(remote.Code) {
			value.Code = remote.Code
			value.Message = ai.SanitizeDiagnostic(remote.Message, diagnosticConfig, 2000)
			if remote.Details != nil {
				cfg := diagnosticConfig
				details := remote.Details
				if details.UpstreamStatus < 400 || details.UpstreamStatus > 599 {
					details.UpstreamStatus = 0
				}
				details.UpstreamCode = ai.SanitizeDiagnostic(details.UpstreamCode, cfg, 200)
				details.UpstreamType = ai.SanitizeDiagnostic(details.UpstreamType, cfg, 200)
				details.UpstreamRequestID = ai.SanitizeDiagnostic(details.UpstreamRequestID, cfg, 200)
				details.SourceMessage = ai.SanitizeDiagnostic(details.SourceMessage, cfg, 2000)
				value.Details = details
			}
		}
		if value.Details == nil {
			value.Details = &Diagnostics{SourceMessage: value.Message}
		}
		if value.Details.UpstreamRequestID == "" {
			value.Details.UpstreamRequestID = ai.SanitizeDiagnostic(res.Header.Get("X-Request-ID"), diagnosticConfig, 200)
		}
		return &value
	}
	if output == nil {
		var discard any
		output = &discard
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err = decoder.Decode(output); err != nil {
		return &Error{Code: "INVALID_NODE_RESPONSE", Status: 502}
	}
	if err = decoder.Decode(&struct{}{}); err != io.EOF {
		return &Error{Code: "INVALID_NODE_RESPONSE", Status: 502}
	}
	return nil
}

func diagnosticKeys(value any) []string {
	keys := []string{}
	switch fields := value.(type) {
	case map[string]any:
		for name, field := range fields {
			if name == "apiKey" || name == "prompt" || name == "finalPrompt" || name == "nickname" || name == "title" || name == "inscription" {
				if key, ok := field.(string); ok && key != "" {
					keys = append(keys, key)
				}
			}
			if name == "apiKeys" {
				if values, ok := field.([]any); ok {
					for _, value := range values {
						if key, ok := value.(string); ok && key != "" {
							keys = append(keys, key)
						}
					}
				}
			}
			keys = append(keys, diagnosticKeys(field)...)
		}
	case []any:
		for _, field := range fields {
			keys = append(keys, diagnosticKeys(field)...)
		}
	}
	return keys
}

func validCode(code string) bool {
	if code == "" || len(code) > 80 {
		return false
	}
	for _, r := range code {
		if !(r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_') {
			return false
		}
	}
	return true
}

func (c *Client) PutJob(ctx context.Context, id string, input any) (Job, error) {
	var out Job
	err := c.JSON(ctx, "PUT", "/internal/v1/jobs/"+url.PathEscape(id), input, &out)
	return out, err
}
func (c *Client) Job(ctx context.Context, id string) (Job, error) {
	var out Job
	err := c.JSON(ctx, "GET", "/internal/v1/jobs/"+url.PathEscape(id), nil, &out)
	return out, err
}
func (c *Client) Link(ctx context.Context, id, variant, filename string, download bool) (Link, error) {
	var out Link
	err := c.JSON(ctx, "POST", "/internal/v1/assets/"+url.PathEscape(id)+"/links", map[string]any{"variant": variant, "download": download, "filename": filename}, &out)
	return out, err
}
