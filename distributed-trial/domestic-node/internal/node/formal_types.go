package node

import "time"

// ProviderConfig 是主节点已经固定的供应商连接快照，只写入加密存储。
type ProviderConfig struct {
	Provider            string   `json:"provider"`
	BaseURL             string   `json:"baseUrl"`
	APIKeys             []string `json:"apiKeys"`
	Model               string   `json:"model"`
	Size                string   `json:"size,omitempty"`
	TimeoutMS           int      `json:"timeoutMs"`
	MaxRetries          int      `json:"maxRetries"`
	AuthCooldownSeconds *int     `json:"authCooldownSeconds,omitempty"`
	AllowedImageHosts   []string `json:"allowedImageHosts,omitempty"`
	AllowHTTP           bool     `json:"allowHttp,omitempty"`
	SupportsIdempotency bool     `json:"supportsIdempotency,omitempty"`
	ConfigVersion       int64    `json:"configVersion"`

	// 调用期脱敏上下文保持在内存，供应商诊断只保留可记录的错误原因。
	diagnosticRedactions []string
}

type ModerationConfig struct {
	ProviderConfig
	Enabled        bool   `json:"enabled"`
	APIStyle       string `json:"apiStyle,omitempty"`
	ResponseFormat string `json:"responseFormat"`
	Policy         string `json:"policy"`
	PolicyVersion  string `json:"policyVersion"`
	RetryDelaysMS  []int  `json:"retryDelaysMs"`
	StageTimeoutMS int    `json:"stageTimeoutMs"`
}

type FormalJobInput struct {
	ActivityID     string           `json:"activityId"`
	Source         string           `json:"source"`
	Prompt         string           `json:"prompt"`
	FinalPrompt    string           `json:"finalPrompt"`
	ContentVersion int64            `json:"contentVersion"`
	Generation     ProviderConfig   `json:"generation"`
	Moderation     ModerationConfig `json:"moderation"`
	PoolAssetID    string           `json:"poolAssetId,omitempty"`
}

type RemoteAsset struct {
	ID         string    `json:"id"`
	Kind       string    `json:"kind"`
	ActivityID string    `json:"activityId"`
	Status     string    `json:"status"`
	Manifest   *Manifest `json:"manifest"`
	Width      int       `json:"width"`
	Height     int       `json:"height"`
	MIME       string    `json:"mime"`
	SHA256     string    `json:"sha256"`
	CreatedAt  time.Time `json:"createdAt"`
	Error      *Error    `json:"error,omitempty"`
}

type FormalReviewInput struct {
	AssetID        string           `json:"assetId"`
	ContentVersion int64            `json:"contentVersion"`
	Moderation     ModerationConfig `json:"moderation"`
}

type RemoteReview struct {
	ID      string  `json:"id"`
	AssetID string  `json:"assetId"`
	Status  string  `json:"status"`
	Review  *Review `json:"review,omitempty"`
	Error   *Error  `json:"error,omitempty"`
}

type FormalPosterInput struct {
	AssetID          string `json:"assetId"`
	ContentVersion   int64  `json:"contentVersion"`
	ActivityID       string `json:"activityId"`
	ActivityName     string `json:"activityName"`
	Title            string `json:"title"`
	Nickname         string `json:"nickname"`
	Inscription      string `json:"inscription"`
	Prompt           string `json:"prompt"`
	CollectionNumber string `json:"collectionNumber"`
	Source           string `json:"source"`
	QRAssetID        string `json:"qrAssetId,omitempty"`
	QRVersion        string `json:"qrVersion"`
	QRURL            string `json:"qrUrl,omitempty"`
	AllowHTTP        bool   `json:"allowHttp,omitempty"`
}

type executionBudget struct {
	Attempts  int             `json:"attempts"`
	Deadline  time.Time       `json:"deadline"`
	Next      time.Time       `json:"next"`
	InFlight  bool            `json:"inFlight"`
	ResultURL string          `json:"resultUrl,omitempty"`
	Records   []ReviewAttempt `json:"records,omitempty"`
}

type executionState struct {
	Generation executionBudget `json:"generation"`
	Moderation executionBudget `json:"moderation"`
}
