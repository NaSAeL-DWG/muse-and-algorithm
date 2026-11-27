// Package node 实现独立国内任务节点及私有模拟对象服务。
package node

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"
)

type Error struct {
	Code    string           `json:"code"`
	Message string           `json:"message"`
	Details *UpstreamDetails `json:"details,omitempty"`
}

type UpstreamDetails struct {
	Status        int    `json:"upstreamStatus,omitempty"`
	Code          string `json:"upstreamCode,omitempty"`
	Type          string `json:"upstreamType,omitempty"`
	RequestID     string `json:"upstreamRequestId,omitempty"`
	SourceMessage string `json:"sourceMessage,omitempty"`
}

func (e *Error) Error() string { return e.Code }

func fail(code, message string) *Error { return &Error{Code: code, Message: message} }

type Request struct {
	Formal         bool   `json:"formal,omitempty"`
	ContentVersion int64  `json:"contentVersion,omitempty"`
	PoolAssetID    string `json:"poolAssetId,omitempty"`
	ActivityID     string `json:"activityId"`
	Source         string `json:"source"`
	Prompt         string `json:"prompt"`
	FinalPrompt    string `json:"finalPrompt"`
	ContentHash    string `json:"contentHash"`
}

// ContentHash 以关闭 HTML 转义的紧凑数组 JSON 固定跨节点摘要。
func ContentHash(r Request) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode([]string{r.ActivityID, r.Source, r.Prompt, r.FinalPrompt})
	h := sha256.Sum256(bytes.TrimSuffix(buf.Bytes(), []byte{'\n'}))
	return hex.EncodeToString(h[:])
}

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
	Verdict           string          `json:"verdict"`
	Reason            string          `json:"reason"`
	Categories        []string        `json:"categories,omitempty"`
	ProviderRequestID string          `json:"providerRequestId,omitempty"`
	Attempts          int             `json:"attempts,omitempty"`
	AttemptRecords    []ReviewAttempt `json:"attemptRecords,omitempty"`
}

type ReviewAttempt struct {
	AttemptNumber     int       `json:"attemptNumber"`
	ProviderRequestID string    `json:"providerRequestId,omitempty"`
	Verdict           string    `json:"verdict,omitempty"`
	ErrorCode         string    `json:"errorCode,omitempty"`
	LatencyMS         int64     `json:"latencyMs"`
	CreatedAt         time.Time `json:"createdAt"`
}

type Job struct {
	AssetID       string    `json:"assetId,omitempty"`
	CanRecover    bool      `json:"canRecover,omitempty"`
	ID            string    `json:"id"`
	ContentHash   string    `json:"contentHash"`
	Source        string    `json:"source"`
	Phase         string    `json:"phase"`
	ResultVersion int64     `json:"resultVersion"`
	Manifest      *Manifest `json:"manifest,omitempty"`
	Review        *Review   `json:"review,omitempty"`
	Error         *Error    `json:"error,omitempty"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

type Links struct {
	ExpiresAt time.Time         `json:"expiresAt"`
	URLs      map[string]string `json:"urls"`
}

// Poster 独立记录海报派生任务，保持生成任务与三图清单的既有事实。
type Poster struct {
	ID      string  `json:"id,omitempty"`
	AssetID string  `json:"assetId,omitempty"`
	JobID   string  `json:"jobId"`
	Status  string  `json:"status"`
	Object  *Object `json:"object,omitempty"`
	Error   *Error  `json:"error,omitempty"`
}

type PosterLinks struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expiresAt"`
}
