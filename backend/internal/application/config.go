package application

import (
	"bufio"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"ai-gallery/backend/internal/ai"
	"ai-gallery/backend/internal/logmonitor"
	"ai-gallery/backend/internal/media"
	"golang.org/x/crypto/bcrypt"
)

const defaultPolicy = "校园公共活动规则：拒绝明确裸体或性化、血腥暴力、仇恨侮辱、现实威胁、鼓励自伤、泄露个人隐私和引流广告。普通人物、非血腥奇幻战斗和一般艺术创作允许展示。图片内文字也属于待审内容。"

func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }
func newID(prefix string) string {
	return prefix + "_" + time.Now().UTC().Format("20060102150405.000000000") + "_" + rand.Text()
}
func encode(value any) string { data, _ := json.Marshal(value); return string(data) }
func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// LoadEnv 只在后端读取测试环境文件，已有环境变量优先。
func LoadEnv(path string) error {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(strings.TrimPrefix(line, "export "), "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.Trim(strings.TrimSpace(value), "\"'")
		if _, exists := os.LookupEnv(key); !exists {
			if err := os.Setenv(key, value); err != nil {
				return err
			}
		}
	}
	return scanner.Err()
}

type Secrets struct {
	MasterKey    string `json:"masterKey"`
	PasswordHash string `json:"passwordHash"`
}

// Bootstrap 创建与数据库分离的加密主密钥及管理员密码摘要。
func Bootstrap(path, password string) (string, error) {
	if _, err := os.Stat(path); err == nil {
		return "", errors.New("秘密文件已存在")
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if password == "" {
		password = rand.Text()
	}
	if len(password) < 12 {
		return "", errors.New("管理员密码至少12个字符")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return "", err
	}
	data := []byte(encode(Secrets{base64.StdEncoding.EncodeToString(key), string(hash)}))
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	defer file.Close()
	if _, err = file.Write(data); err != nil {
		return "", err
	}
	return password, nil
}

// ReadSecrets 支持环境秘密注入和受限权限文件两种部署方式。
func ReadSecrets(path string) ([]byte, []byte, error) {
	var value Secrets
	if raw, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	if key := os.Getenv("GALLERY_MASTER_KEY"); key != "" {
		value.MasterKey = key
	}
	if password := os.Getenv("GALLERY_ADMIN_PASSWORD"); password != "" {
		if len(password) < 12 {
			return nil, nil, errors.New("GALLERY_ADMIN_PASSWORD至少12个字符")
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
		if err != nil {
			return nil, nil, err
		}
		value.PasswordHash = string(hash)
	}
	key, err := base64.StdEncoding.DecodeString(value.MasterKey)
	if err != nil || len(key) != 32 || value.PasswordHash == "" {
		return nil, nil, errors.New("请先运行bootstrap或配置管理员密码与32字节Base64主密钥")
	}
	return key, []byte(value.PasswordHash), nil
}

func DefaultAIFromEnv() ai.Config {
	read := func(primary, legacy string) string {
		if value := os.Getenv(primary); value != "" {
			return value
		}
		return os.Getenv(legacy)
	}
	timeout, _ := strconv.Atoi(read("GALLERY_AI_TIMEOUT_MS", "VITE_AI_TIMEOUT_MS"))
	if timeout <= 0 {
		timeout = 30000
	}
	retries, _ := strconv.Atoi(read("GALLERY_AI_MAX_RETRIES", "VITE_AI_MAX_RETRIES"))
	if retries < 0 {
		retries = 0
	}
	if retries > 3 {
		retries = 3
	}
	value := ai.Config{Provider: ai.NormalizeGenerationProvider(os.Getenv("GALLERY_GENERATION_PROVIDER")), BaseURL: read("GALLERY_AI_BASE_URL", "VITE_AI_BASE_URL"), APIKey: read("GALLERY_AI_API_KEY", "VITE_AI_API_KEY"), Model: read("GALLERY_AI_MODEL", "VITE_AI_DEFAULT_MODEL"), Timeout: time.Duration(timeout) * time.Millisecond, MaxRetries: retries}
	if pool := os.Getenv("GALLERY_AI_API_KEYS"); pool != "" {
		for _, key := range strings.FieldsFunc(pool, func(r rune) bool { return r == ',' || r == '\n' }) {
			if key = strings.TrimSpace(key); key != "" {
				value.APIKeys = append(value.APIKeys, key)
			}
		}
		if value.APIKey == "" && len(value.APIKeys) > 0 {
			value.APIKey = value.APIKeys[0]
		}
	}
	return value
}

func (a *App) encrypt(secret string) (string, error) {
	if secret == "" {
		return "", nil
	}
	block, err := aes.NewCipher(a.options.MasterKey)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(gcm.Seal(nonce, nonce, []byte(secret), nil)), nil
}
func (a *App) decrypt(value string) string {
	if value == "env" {
		return a.options.DefaultAI.APIKey
	}
	if strings.HasPrefix(value, "env:") {
		index, err := strconv.Atoi(strings.TrimPrefix(value, "env:"))
		if err == nil && index >= 0 && index < len(a.options.DefaultAI.APIKeys) {
			return a.options.DefaultAI.APIKeys[index]
		}
		return ""
	}
	if value == "" {
		return ""
	}
	data, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return ""
	}
	block, err := aes.NewCipher(a.options.MasterKey)
	if err != nil {
		return ""
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil || len(data) < gcm.NonceSize() {
		return ""
	}
	plain, err := gcm.Open(nil, data[:gcm.NonceSize()], data[gcm.NonceSize():], nil)
	if err != nil {
		return ""
	}
	return string(plain)
}

func New(db *sql.DB, options Options) (*App, error) {
	if len(options.MasterKey) != 32 {
		return nil, errors.New("加密主密钥需要32字节")
	}
	logger, logs := logmonitor.Attach(options.Logger)
	options.Logger = logger
	if options.Generate == nil {
		options.Generate = ai.Generate
	}
	if options.Moderate == nil {
		options.Moderate = ai.Moderate
	}
	if options.Download == nil {
		options.Download = media.Download
	}
	a := &App{DB: db, Media: media.Service{Root: options.MediaRoot}, options: options, logger: logger, logs: logs, notify: make(chan struct{}, 1), subscribers: make(map[chan Event]string), rates: make(map[string]*rateWindow)}
	if err := a.initialize(context.Background()); err != nil {
		return nil, err
	}
	if err := a.initializeLogs(context.Background()); err != nil {
		return nil, err
	}
	if err := a.initializeCaptcha(context.Background()); err != nil {
		return nil, err
	}
	return a, nil
}

func (a *App) initialize(ctx context.Context) error {
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM app_state`).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return tx.Commit()
	}
	keywords := KeywordConfig{Terms: ai.DefaultKeywords(), Source: "LDNOOBW " + ai.KeywordSourceVersion, License: "CC BY 4.0", Attribution: "©2012–2020 Shutterstock, Inc.；LDNOOBW contributors", Normalization: ai.KeywordNormalizationVersion}
	keywordVersion, err := insertConfig(ctx, tx, "KEYWORDS", keywords)
	if err != nil {
		return err
	}
	authCooldown := ai.DefaultAuthCooldownSeconds
	moderation := ModerationConfig{Provider: "OPENAI_COMPAT", APIStyle: "CHAT_COMPLETIONS", ResponseFormat: "JSON_SCHEMA", TimeoutMS: 10000, MaxRetries: 3, AuthCooldownSeconds: &authCooldown, RetryDelaysMS: []int{1000, 2000, 4000}, StageTimeoutMS: 50000, KeywordVersion: keywordVersion, PolicyVersion: "salon-v1", Policy: defaultPolicy}
	moderation.Precheck.KeywordEnabled = true
	// 首次导入的环境凭据加密固定在版本中，后续轮换通过草稿配置激活。
	moderation.BaseURL = a.options.DefaultAI.BaseURL
	moderation.Model = a.options.DefaultAI.Model
	if a.options.DefaultAI.APIKey != "" {
		moderation.KeyCipher, err = a.encrypt(a.options.DefaultAI.APIKey)
		if err != nil {
			return err
		}
		moderation.KeyConfigured = true
		moderation.KeyCount = 1
	}
	for _, key := range a.options.DefaultAI.APIKeys {
		encrypted, err := a.encrypt(key)
		if err != nil {
			return err
		}
		moderation.KeyCiphers = append(moderation.KeyCiphers, encrypted)
	}
	if len(moderation.KeyCiphers) > 0 {
		moderation.KeyCount = len(moderation.KeyCiphers)
		moderation.KeyCipher = moderation.KeyCiphers[0]
		moderation.KeyConfigured = true
	}
	moderationVersion, err := insertConfig(ctx, tx, "MODERATION", moderation)
	if err != nil {
		return err
	}
	generation := GenerationConfig{Source: "FALLBACK", Provider: ai.NormalizeGenerationProvider(a.options.DefaultAI.Provider), TimeoutMS: 120000, MaxRetries: a.options.DefaultAI.MaxRetries, AuthCooldownSeconds: &authCooldown, Concurrency: 2, QueueLimit: 50, BaseURL: a.options.DefaultAI.BaseURL, Model: a.options.DefaultAI.Model, ImageSizes: map[string]string{"1:1": "1024x1024"}}
	if value := a.options.DefaultAI.Timeout.Milliseconds(); value >= 1000 && value <= 300000 {
		generation.TimeoutMS = int(value)
	}
	if a.options.DefaultAI.APIKey != "" {
		generation.KeyCipher = moderation.KeyCipher
		generation.KeyConfigured = true
		generation.KeyCount = 1
	}
	generation.KeyCiphers = append([]string{}, moderation.KeyCiphers...)
	if len(generation.KeyCiphers) > 0 {
		generation.KeyCount = len(generation.KeyCiphers)
		generation.KeyCipher = moderation.KeyCipher
		generation.KeyConfigured = true
	}
	generationVersion, err := insertConfig(ctx, tx, "GENERATION", generation)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE config_versions SET state='ACTIVE'`); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO app_state(id,generation_version,moderation_version,keyword_version)VALUES(1,?,?,?)`, generationVersion, moderationVersion, keywordVersion)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func insertConfig(ctx context.Context, tx *sql.Tx, kind string, value any) (int64, error) {
	result, err := tx.ExecContext(ctx, `INSERT INTO config_versions(kind,document,created_at)VALUES(?,?,?)`, kind, encode(value), now())
	if err != nil {
		return 0, err
	}
	return result.LastInsertId()
}

func (a *App) activeConfigs(ctx context.Context) (GenerationConfig, ModerationConfig, KeywordConfig, error) {
	var gen GenerationConfig
	var mod ModerationConfig
	var keys KeywordConfig
	var genRaw, modRaw, keyRaw string
	var genID, modID, keyID int64
	err := a.DB.QueryRowContext(ctx, `SELECT g.document,m.document,k.document,g.id,m.id,k.id FROM app_state s JOIN config_versions g ON g.id=s.generation_version JOIN config_versions m ON m.id=s.moderation_version JOIN config_versions k ON k.id=s.keyword_version WHERE s.id=1`).Scan(&genRaw, &modRaw, &keyRaw, &genID, &modID, &keyID)
	if err != nil {
		return gen, mod, keys, err
	}
	if err = json.Unmarshal([]byte(genRaw), &gen); err != nil {
		return gen, mod, keys, err
	}
	if err = json.Unmarshal([]byte(modRaw), &mod); err != nil {
		return gen, mod, keys, err
	}
	if err = json.Unmarshal([]byte(keyRaw), &keys); err != nil {
		return gen, mod, keys, err
	}
	gen.ConfigVersion = genID
	gen.Provider = ai.NormalizeGenerationProvider(gen.Provider)
	mod.ConfigVersion = modID
	mod.KeywordVersion = keyID
	keys.Version = keyID
	return gen, mod, keys, nil
}

func (a *App) providerConfig(mod ModerationConfig) ai.Config {
	return ai.Config{BaseURL: mod.BaseURL, APIKey: a.decrypt(mod.KeyCipher), APIKeys: a.decryptPool(mod.KeyCiphers, mod.KeyCipher), Model: mod.Model, Timeout: time.Duration(mod.TimeoutMS) * time.Millisecond, MaxRetries: mod.MaxRetries, AuthCooldownSeconds: mod.AuthCooldownSeconds, ResponseFormat: mod.ResponseFormat, Policy: mod.Policy, AllowHTTP: a.options.AllowHTTP}
}
func (a *App) generationProvider(gen GenerationConfig, jobID string) ai.Config {
	return ai.Config{Provider: ai.NormalizeGenerationProvider(gen.Provider), BaseURL: gen.BaseURL, APIKey: a.decrypt(gen.KeyCipher), APIKeys: a.decryptPool(gen.KeyCiphers, gen.KeyCipher), Size: gen.ImageSize, Model: gen.Model, Timeout: time.Duration(gen.TimeoutMS) * time.Millisecond, MaxRetries: gen.MaxRetries, AuthCooldownSeconds: gen.AuthCooldownSeconds, AllowedImageHosts: gen.AllowedImageHosts, AllowHTTP: a.options.AllowHTTP, IdempotencyKey: jobID}
}
func (a *App) decryptPool(ciphers []string, fallback string) []string {
	keys := []string{}
	seen := map[string]bool{}
	if len(ciphers) == 0 {
		ciphers = []string{fallback}
	}
	for _, value := range ciphers {
		key := a.decrypt(value)
		if key != "" && !seen[key] {
			keys = append(keys, key)
			seen[key] = true
		}
	}
	return keys
}

func versionConflict() error {
	return problem(409, "VERSION_CONFLICT", "数据已变化，请刷新后重试")
}
func recordAction(ctx context.Context, tx *sql.Tx, actor, action, target string, version int64, reason string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO admin_actions(actor,action,target_id,target_version,reason,created_at)VALUES(?,?,?,?,?,?)`, actor, action, target, version, reason, now())
	return err
}

// Audit 保存不涉及同一业务事务的管理动作依据。
func (a *App) Audit(ctx context.Context, actor, action, target string, version int64, reason string) error {
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := recordAction(ctx, tx, actor, action, target, version, reason); err != nil {
		return err
	}
	return tx.Commit()
}

func validateURL(value string, allowHTTP bool) error {
	if value == "" {
		return nil
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Scheme != "https" && !(allowHTTP && parsed.Scheme == "http")) {
		return problem(422, "INVALID_URL", "请输入有效的HTTPS服务根地址")
	}
	return nil
}

// ReadState 返回不含连接凭据的运行状态。
func (a *App) ReadState(ctx context.Context) (map[string]any, error) {
	var restore sql.NullString
	var version int64
	err := a.DB.QueryRowContext(ctx, `SELECT emergency_restore,state_version FROM app_state WHERE id=1`).Scan(&restore, &version)
	return map[string]any{"enabled": restore.Valid, "stateVersion": version}, err
}
