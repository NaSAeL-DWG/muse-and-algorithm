package trial

import (
	"encoding/base64"
	"errors"
	"net/url"
	"os"
	"strconv"
	"strings"
)

type PrecheckConfig struct {
	Enabled bool   `json:"enabled"`
	BaseURL string `json:"baseUrl,omitempty"`
	APIKey  string `json:"apiKey,omitempty"`
	Model   string `json:"model,omitempty"`
}

type Config struct {
	Addr       string
	DataDir    string
	WebDir     string
	WorkerURL  string
	NodeToken  string
	AdminToken string
	MasterKey  []byte
	Precheck   PrecheckConfig
}

func envDefault(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func validBaseURL(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != "" && parsed.User == nil && parsed.RawQuery == "" && parsed.Fragment == ""
}

// ConfigFromEnv 仅读取本进程环境，独立测试版不加载任何 .env 文件。
func ConfigFromEnv() (Config, error) {
	config := Config{
		Addr: envDefault("TRIAL_ADDR", "127.0.0.1:8091"), DataDir: envDefault("TRIAL_DATA_DIR", "data"),
		WebDir: envDefault("TRIAL_WEB_DIR", "../web"), WorkerURL: strings.TrimRight(envDefault("TRIAL_WORKER_URL", "http://127.0.0.1:8092"), "/"),
		NodeToken: os.Getenv("TRIAL_NODE_TOKEN"), AdminToken: os.Getenv("TRIAL_ADMIN_TOKEN"),
		Precheck: PrecheckConfig{BaseURL: strings.TrimRight(os.Getenv("TRIAL_MODERATION_BASE_URL"), "/"), APIKey: os.Getenv("TRIAL_MODERATION_API_KEY"), Model: os.Getenv("TRIAL_MODERATION_MODEL")},
	}
	if raw := os.Getenv("TRIAL_PRECHECK_ENABLED"); raw != "" {
		var err error
		config.Precheck.Enabled, err = strconv.ParseBool(raw)
		if err != nil {
			return config, errors.New("TRIAL_PRECHECK_ENABLED 需为 true 或 false")
		}
	}
	if raw := os.Getenv("TRIAL_MASTER_KEY"); raw != "" {
		var err error
		config.MasterKey, err = base64.StdEncoding.DecodeString(raw)
		if err != nil || len(config.MasterKey) != 32 {
			return config, errors.New("TRIAL_MASTER_KEY 需为32字节密钥的Base64编码")
		}
	}
	return config, config.validate()
}

func (c Config) validate() error {
	if len(c.AdminToken) < 24 || len(c.NodeToken) < 24 || c.AdminToken == c.NodeToken {
		return errors.New("测试管理和节点 Token 需独立且至少24字符")
	}
	if !validBaseURL(c.WorkerURL) {
		return errors.New("TRIAL_WORKER_URL 需为HTTP或HTTPS服务地址")
	}
	if c.Precheck.Enabled && (len(c.MasterKey) != 32 || !validBaseURL(c.Precheck.BaseURL) || c.Precheck.APIKey == "" || strings.TrimSpace(c.Precheck.Model) == "") {
		return errors.New("开启文字前审需要独立审核连接、模型、API Key和TRIAL_MASTER_KEY")
	}
	return nil
}
