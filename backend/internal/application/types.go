package application

import (
	"context"
	"database/sql"
	"log/slog"
	"sync"
	"time"

	"ai-gallery/backend/internal/ai"
	"ai-gallery/backend/internal/captcha"
	"ai-gallery/backend/internal/domestic"
	"ai-gallery/backend/internal/logmonitor"
	"ai-gallery/backend/internal/media"
)

type APIError struct {
	Status        int
	Code, Message string
	Details       *ErrorDetails
}

// ErrorDetails 为已认证后台提供脱敏的供应商故障依据。
type ErrorDetails struct {
	UpstreamStatus    int    `json:"upstreamStatus,omitempty"`
	UpstreamCode      string `json:"upstreamCode,omitempty"`
	UpstreamType      string `json:"upstreamType,omitempty"`
	UpstreamRequestID string `json:"upstreamRequestId,omitempty"`
	SourceMessage     string `json:"sourceMessage,omitempty"`
}

func (e *APIError) Error() string { return e.Code }
func problem(status int, code, message string) error {
	return &APIError{Status: status, Code: code, Message: message}
}

type Activity struct {
	MediaMode     string  `json:"mediaMode"`
	QRAssetID     string  `json:"qrAssetId,omitempty"`
	ID            string  `json:"id"`
	Name          string  `json:"name"`
	Description   string  `json:"description"`
	Status        string  `json:"status"`
	CreatedAt     string  `json:"createdAt"`
	EndedAt       *string `json:"endedAt"`
	QRURL         string  `json:"qrUrl"`
	PublicVisible bool    `json:"publicVisible"`
	StateVersion  int64   `json:"stateVersion"`
}
type Style struct {
	ID             string `json:"id"`
	ActivityID     string `json:"activityId"`
	Name           string `json:"name"`
	Description    string `json:"description"`
	PromptTemplate string `json:"promptTemplate,omitempty"`
	AspectRatio    string `json:"aspectRatio"`
	Enabled        bool   `json:"enabled"`
	StateVersion   int64  `json:"stateVersion"`
}
type Artwork struct {
	MediaMode      string      `json:"mediaMode"`
	OriginalURL    string      `json:"originalUrl,omitempty"`
	ID             string      `json:"id"`
	JobID          string      `json:"jobId,omitempty"`
	ActivityID     string      `json:"activityId"`
	Title          string      `json:"title"`
	Nickname       string      `json:"nickname"`
	Prompt         string      `json:"prompt"`
	Status         string      `json:"status"`
	Source         string      `json:"source"`
	Width          int         `json:"width"`
	Height         int         `json:"height"`
	ImageURL       string      `json:"imageUrl,omitempty"`
	ThumbnailURL   string      `json:"thumbnailUrl,omitempty"`
	ContentVersion int64       `json:"contentVersion"`
	StateVersion   int64       `json:"stateVersion"`
	PublishedAt    *string     `json:"publishedAt"`
	WithdrawnAt    *string     `json:"withdrawnAt"`
	DisplayMode    string      `json:"displayMode"`
	CreatedAt      string      `json:"createdAt"`
	Asset          media.Asset `json:"-"`
}
type Job struct {
	QuotaFallback      string   `json:"quotaFallback,omitempty"`
	Notice             string   `json:"notice,omitempty"`
	ID                 string   `json:"id"`
	JobID              string   `json:"jobId"`
	ActivityID         string   `json:"activityId"`
	Nickname           string   `json:"nickname"`
	Prompt             string   `json:"prompt"`
	StyleID            string   `json:"styleId"`
	Status             string   `json:"status"`
	Stage              string   `json:"stage"`
	Reason             string   `json:"reason"`
	ErrorCode          string   `json:"errorCode,omitempty"`
	CreatedAt          string   `json:"createdAt"`
	StateVersion       int64    `json:"stateVersion"`
	QueuePosition      int      `json:"queuePosition"`
	DisplayMode        string   `json:"displayMode,omitempty"`
	Artwork            *Artwork `json:"artwork,omitempty"`
	ArtworkStatus      string   `json:"artworkStatus,omitempty"`
	WithdrawalReason   string   `json:"withdrawalReason,omitempty"`
	CanRecover         bool     `json:"canRecover"`
	SessionHash        string   `json:"-"`
	FinalPrompt        string   `json:"-"`
	ModerationSnapshot string   `json:"-"`
	GenerationSnapshot string   `json:"-"`
	KeywordsSnapshot   string   `json:"-"`
	LeaseToken         string   `json:"-"`
}
type Event struct {
	EventID      string `json:"eventId"`
	Type         string `json:"type"`
	ActivityID   string `json:"activityId"`
	ArtworkID    string `json:"artworkId"`
	StateVersion int64  `json:"stateVersion"`
	OccurredAt   string `json:"occurredAt"`
	Payload      any    `json:"payload"`
}
type ModerationConfig struct {
	Precheck struct {
		KeywordEnabled bool `json:"keywordEnabled"`
		AIEnabled      bool `json:"aiEnabled"`
	} `json:"precheck"`
	Postcheck struct {
		AIEnabled bool `json:"aiEnabled"`
	} `json:"postcheck"`
	Provider            string   `json:"provider"`
	APIStyle            string   `json:"apiStyle"`
	BaseURL             string   `json:"baseUrl"`
	Model               string   `json:"model"`
	ResponseFormat      string   `json:"responseFormat"`
	TimeoutMS           int      `json:"timeoutMs"`
	MaxRetries          int      `json:"maxRetries"`
	AuthCooldownSeconds *int     `json:"authCooldownSeconds,omitempty"`
	RetryDelaysMS       []int    `json:"retryDelaysMs"`
	StageTimeoutMS      int      `json:"stageTimeoutMs"`
	KeywordVersion      int64    `json:"keywordVersion"`
	PolicyVersion       string   `json:"policyVersion"`
	Policy              string   `json:"policy"`
	ConfigVersion       int64    `json:"configVersion"`
	KeyCipher           string   `json:"keyCipher,omitempty"`
	KeyCiphers          []string `json:"keyCiphers,omitempty"`
	KeyCount            int      `json:"keyCount"`
	KeyConfigured       bool     `json:"keyConfigured"`
}
type GenerationConfig struct {
	Source              string            `json:"source"`
	Provider            string            `json:"provider"`
	BaseURL             string            `json:"baseUrl"`
	Model               string            `json:"model"`
	TimeoutMS           int               `json:"timeoutMs"`
	MaxRetries          int               `json:"maxRetries"`
	AuthCooldownSeconds *int              `json:"authCooldownSeconds,omitempty"`
	Concurrency         int               `json:"concurrency"`
	QueueLimit          int               `json:"queueLimit"`
	ConfigVersion       int64             `json:"configVersion"`
	KeyCipher           string            `json:"keyCipher,omitempty"`
	KeyCiphers          []string          `json:"keyCiphers,omitempty"`
	KeyCount            int               `json:"keyCount"`
	KeyConfigured       bool              `json:"keyConfigured"`
	AllowedImageHosts   []string          `json:"allowedImageHosts"`
	ImageSizes          map[string]string `json:"imageSizes"`
	ImageSize           string            `json:"imageSize,omitempty"`
}
type KeywordConfig struct {
	Version       int64    `json:"version"`
	Terms         []string `json:"terms"`
	Source        string   `json:"source"`
	License       string   `json:"license"`
	Attribution   string   `json:"attribution"`
	Normalization string   `json:"normalization"`
}
type Options struct {
	Node         *domestic.Client
	MediaRoot    string
	LogDirectory string
	MasterKey    []byte
	PasswordHash []byte
	DefaultAI    ai.Config
	AllowHTTP    bool
	Logger       *slog.Logger
	Generate     func(context.Context, ai.Config, string) ([]byte, string, error)
	Moderate     func(context.Context, ai.Config, string, []byte) (ai.Decision, error)
	Download     func(context.Context, string, media.DownloadOptions) ([]byte, string, error)
	Captcha      *captcha.Service
}
type App struct {
	DB               *sql.DB
	Media            media.Service
	options          Options
	logger           *slog.Logger
	logs             *logmonitor.Buffer
	logConfigMu      sync.Mutex
	captchaMu        sync.RWMutex
	captchaSource    string
	captchaUpdatedAt string
	wg               sync.WaitGroup
	ctx              context.Context
	cancel           context.CancelFunc
	notify           chan struct{}
	mu               sync.Mutex
	closing          bool
	subscribers      map[chan Event]string
	rateMu           sync.Mutex
	rates            map[string]*rateWindow
	submissionMu     sync.Mutex
	submissions      map[string]*submissionLock
}
type rateWindow struct {
	start time.Time
	count int
}
