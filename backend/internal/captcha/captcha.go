package captcha

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	tencentcaptcha "github.com/tencentcloud/tencentcloud-sdk-go/tencentcloud/captcha/v20190722"
)

const (
	Timeout            = 5 * time.Second
	maxResponseBytes   = 64 << 10
	ProviderTencent    = "TENCENT"
	ProviderAliyunPNVS = "ALIYUN_PNVS"
)

var (
	ErrRequired      = errors.New("CAPTCHA_REQUIRED")
	ErrInvalid       = errors.New("CAPTCHA_INVALID")
	ErrUnavailable   = errors.New("CAPTCHA_UNAVAILABLE")
	ErrConfigChanged = errors.New("CAPTCHA_CONFIG_CHANGED")
)

type Config struct {
	Enabled       bool
	Provider      string
	ConfigVersion int64
	AppID         string
	AppSecretKey  string
	SecretID      string
	SecretKey     string
	AliyunAppID   string
	AliyunAppKey  string
	invalid       bool
}

type Proof struct {
	Provider      string `json:"provider"`
	ConfigVersion int64  `json:"configVersion"`
	Ticket        string `json:"ticket"`
	Randstr       string `json:"randstr"`
	LotNumber     string `json:"lotNumber"`
	CaptchaOutput string `json:"captchaOutput"`
	PassToken     string `json:"passToken"`
	GenTime       string `json:"genTime"`
}

type PublicConfig struct {
	Enabled       bool   `json:"enabled"`
	Provider      string `json:"provider"`
	ConfigVersion int64  `json:"configVersion"`
	AppID         string `json:"appId,omitempty"`
}

type Status struct {
	Enabled       bool   `json:"enabled"`
	Provider      string `json:"provider"`
	ConfigVersion int64  `json:"configVersion"`
	Configured    bool   `json:"configured"`
	Code          string `json:"code"`
}

type Service struct {
	config       Config
	transport    http.RoundTripper
	public       PublicConfig
	status       Status
	appID        uint64
	appSecretKey string
	client       *tencentcaptcha.Client
	aliyunClient *http.Client
}

// FromEnv 读取独立的验证码应用凭据和云 API 凭据，缺项保持已启用保护。
func FromEnv() *Service {
	enabled := strings.TrimSpace(os.Getenv("GALLERY_CAPTCHA_ENABLED"))
	return New(Config{
		Enabled:      enabled != "" && enabled != "false",
		Provider:     strings.TrimSpace(os.Getenv("GALLERY_CAPTCHA_PROVIDER")),
		AppID:        strings.TrimSpace(os.Getenv("GALLERY_CAPTCHA_APP_ID")),
		AppSecretKey: strings.TrimSpace(os.Getenv("GALLERY_CAPTCHA_APP_SECRET_KEY")),
		SecretID:     strings.TrimSpace(os.Getenv("GALLERY_CAPTCHA_SECRET_ID")),
		SecretKey:    strings.TrimSpace(os.Getenv("GALLERY_CAPTCHA_SECRET_KEY")),
		AliyunAppID:  strings.TrimSpace(os.Getenv("GALLERY_CAPTCHA_ALIYUN_APP_ID")),
		AliyunAppKey: strings.TrimSpace(os.Getenv("GALLERY_CAPTCHA_ALIYUN_APP_KEY")),
		invalid:      enabled != "" && enabled != "true" && enabled != "false",
	})
}

// New 根据完整配置快照建立固定端点的验证服务；可注入传输层执行隔离测试。
func New(config Config, transports ...http.RoundTripper) *Service {
	if config.Provider == "" {
		config.Provider = ProviderTencent
	}
	transport := http.DefaultTransport
	if len(transports) > 0 && transports[0] != nil {
		transport = transports[0]
	}
	s := &Service{
		config: config, transport: transport,
		public: PublicConfig{Enabled: config.Enabled, Provider: config.Provider, ConfigVersion: config.ConfigVersion},
		status: Status{Enabled: config.Enabled, Provider: config.Provider, ConfigVersion: config.ConfigVersion, Code: "DISABLED"},
	}
	if !config.Enabled {
		return s
	}
	s.status.Code = "CONFIGURATION_INVALID"
	if config.invalid || config.ConfigVersion < 0 {
		return s
	}
	switch config.Provider {
	case ProviderAliyunPNVS:
		s.configureAliyun()
		return s
	case ProviderTencent:
		s.configureTencent()
	default:
	}
	return s
}

// Config 返回用于持久化和切换供应商的完整服务端快照，调用方仅向管理员投影公开字段。
func (s *Service) Config() Config {
	if s == nil {
		return Config{Provider: ProviderTencent}
	}
	return s.config
}

// WithConfig 复用当前传输边界建立新快照，便于后台热更新和隔离体验验证。
func (s *Service) WithConfig(config Config) *Service {
	if s == nil {
		return New(config)
	}
	return New(config, s.transport)
}

// PublicConfig 向页面提供启用状态、当前供应商、版本和公开应用编号。
func (s *Service) PublicConfig() PublicConfig {
	if s == nil {
		return PublicConfig{Provider: ProviderTencent}
	}
	return s.public
}

// Status 返回面向管理员的安全配置诊断代码。
func (s *Service) Status() Status {
	if s == nil {
		return Status{Provider: ProviderTencent, Code: "DISABLED"}
	}
	return s.status
}

// Verify 按服务端快照选择供应商，版本匹配且二次验证明确通过后才允许受理。
func (s *Service) Verify(ctx context.Context, proof *Proof, userIP string) error {
	if s == nil || !s.public.Enabled {
		return nil
	}
	if err := s.ValidateProof(proof); err != nil {
		return err
	}
	if s.config.Provider == ProviderAliyunPNVS {
		return s.verifyAliyun(ctx, proof, userIP)
	}
	return s.verifyTencent(ctx, proof, userIP)
}

// ValidateProof 执行调用供应商之前的配置、版本和票据校验，供入口统计区分本地拦截。
func (s *Service) ValidateProof(proof *Proof) error {
	if s == nil || !s.public.Enabled {
		return nil
	}
	if !s.status.Configured {
		return verificationFailure{reason: s.status.Code}
	}
	if proof != nil {
		legacyTencent := s.config.Provider == ProviderTencent && s.config.ConfigVersion == 0 && proof.Provider == "" && proof.ConfigVersion == 0
		if !legacyTencent && (proof.Provider != s.config.Provider || proof.ConfigVersion != s.config.ConfigVersion) {
			return ErrConfigChanged
		}
	}
	if s.config.Provider == ProviderAliyunPNVS {
		if proof == nil || proof.LotNumber == "" || proof.CaptchaOutput == "" || proof.PassToken == "" || proof.GenTime == "" {
			return ErrRequired
		}
		if len(proof.LotNumber) > 1024 || len(proof.CaptchaOutput) > 16384 || len(proof.PassToken) > 4096 || len(proof.GenTime) > 128 {
			return ErrInvalid
		}
		return nil
	}
	if proof == nil || proof.Ticket == "" || proof.Randstr == "" {
		return ErrRequired
	}
	if len(proof.Ticket) > 4096 || len(proof.Randstr) > 1024 || strings.HasPrefix(strings.ToLower(strings.TrimSpace(proof.Ticket)), "trerror") {
		return ErrInvalid
	}
	return nil
}
