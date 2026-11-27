package application

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"ai-gallery/backend/internal/ai"
)

// ModelDiscoveryInput 使用当前表单连接信息查询模型，版本绑定可复用的服务端凭据。
type ModelDiscoveryInput struct {
	BaseURL         string   `json:"baseUrl"`
	ExpectedVersion int64    `json:"expectedVersion"`
	APIKey          string   `json:"apiKey,omitempty"`
	APIKeys         []string `json:"apiKeys,omitempty"`
	ClearAPIKey     bool     `json:"clearApiKey,omitempty"`
}

// DiscoverModels 查询当前表单对应的供应商，配置与能力测试状态保持原值。
func (a *App) DiscoverModels(ctx context.Context, kind string, input ModelDiscoveryInput) ([]ai.Model, error) {
	if kind != "GENERATION" && kind != "MODERATION" || input.ExpectedVersion <= 0 {
		return nil, problem(422, "INVALID_CONFIG", "请提供当前配置版本")
	}
	baseURL := normalizeModelBaseURL(input.BaseURL)
	if baseURL == "" {
		return nil, problem(422, "INVALID_URL", "请填写供应商API根地址")
	}
	if err := validateURL(baseURL, a.options.AllowHTTP); err != nil {
		return nil, err
	}
	var currentID int64
	var raw string
	// 单次读取固定界面所展示的草稿或生效版本，后续解密只使用这份快照。
	err := a.DB.QueryRowContext(ctx, `
		SELECT id,document FROM config_versions
		WHERE kind=? AND (state='DRAFT' OR id=(SELECT `+configColumn(kind)+` FROM app_state WHERE id=1))
		ORDER BY CASE WHEN state='DRAFT' THEN 0 ELSE 1 END,id DESC LIMIT 1`, kind).Scan(&currentID, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, versionConflict()
	}
	if err != nil {
		return nil, err
	}
	if currentID != input.ExpectedVersion {
		return nil, versionConflict()
	}
	var stored struct {
		BaseURL    string   `json:"baseUrl"`
		KeyCipher  string   `json:"keyCipher"`
		KeyCiphers []string `json:"keyCiphers"`
	}
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		return nil, err
	}
	keys, explicit, err := modelDiscoveryKeys(input)
	if err != nil {
		return nil, err
	}
	if !explicit {
		keys = a.decryptPool(stored.KeyCiphers, stored.KeyCipher)
		// 已存凭据仅授权给原API根地址；换地址时使用管理员明确输入的新凭据。
		if len(keys) > 0 && baseURL != normalizeModelBaseURL(stored.BaseURL) {
			return nil, problem(422, "MODEL_CREDENTIALS_REQUIRED", "API根地址已变化，请重新填写密钥或勾选清除密钥后拉取")
		}
	}
	items, err := ai.ListModels(ctx, ai.Config{BaseURL: baseURL, APIKeys: keys, AllowHTTP: a.options.AllowHTTP, Timeout: 15 * time.Second})
	if err != nil {
		return nil, modelDiscoveryProblem(err)
	}
	return items, nil
}

func normalizeModelBaseURL(value string) string {
	return strings.TrimRight(strings.TrimSpace(value), "/")
}

// modelDiscoveryKeys 与配置表单沿用池覆盖单Key、显式清空后可匿名查询的语义。
func modelDiscoveryKeys(input ModelDiscoveryInput) ([]string, bool, error) {
	keys := []string{}
	explicit := input.ClearAPIKey
	if key := strings.TrimSpace(input.APIKey); key != "" {
		keys = []string{key}
		explicit = true
	}
	if input.APIKeys != nil {
		if len(input.APIKeys) == 0 || len(input.APIKeys) > 20 {
			return nil, false, problem(422, "INVALID_CONFIG", "密钥池需要1到20个密钥")
		}
		keys = input.APIKeys
		explicit = true
	}
	unique := []string{}
	seen := map[string]bool{}
	for _, value := range keys {
		key := strings.TrimSpace(value)
		if key == "" || len(key) > 8192 || strings.ContainsAny(key, "\r\n") {
			return nil, false, problem(422, "INVALID_CONFIG", "密钥格式不正确")
		}
		if !seen[key] {
			seen[key] = true
			unique = append(unique, key)
		}
	}
	return unique, explicit, nil
}

func modelDiscoveryProblem(err error) error {
	code := "UPSTREAM_ERROR"
	var classified *ai.CallError
	if errors.As(err, &classified) {
		code = classified.Code
	}
	messages := map[string]string{
		"AUTH_FAILED":          "模型列表鉴权失败，请检查供应商密钥与访问权限",
		"MODELS_NOT_SUPPORTED": "供应商未提供兼容的models接口，请手动填写模型名",
		"EMPTY_MODELS":         "供应商返回的模型列表为空，请手动填写模型名或检查账号权限",
		"INVALID_RESPONSE":     "供应商返回的模型列表格式不正确，请手动填写模型名",
		"INVALID_CONFIG":       "请检查供应商API根地址",
		"RATE_LIMITED":         "模型列表请求受到限流，请稍后重试",
		"TIMEOUT":              "拉取模型列表超时，请稍后重试",
		"NETWORK_ERROR":        "无法连接供应商，请检查API根地址与网络",
		"CANCELED":             "模型列表请求已取消",
		"UNSUPPORTED_REDIRECT": "供应商模型接口发生重定向，请填写最终API根地址",
	}
	message := messages[code]
	if message == "" {
		message = "拉取模型列表失败，请检查供应商连接与访问权限"
	}
	return providerAPIProblem(code, message, err)
}
