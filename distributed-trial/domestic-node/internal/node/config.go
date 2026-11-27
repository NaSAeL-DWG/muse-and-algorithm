package node

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Snapshot 随任务加密保存，后续环境修改只影响新任务。
type Snapshot struct {
	Generation      *ProviderConfig
	Moderation      *ModerationConfig
	GenerationMode  string
	StorageMode     string
	PoolDir         string
	HuaweiBaseURL   string
	HuaweiKey       string
	HuaweiModel     string
	HuaweiSize      string
	COSBucketURL    string
	COSSecretID     string
	COSSecretKey    string
	COSRegion       string
	COSBucket       string
	ObjectPublicURL string
	ReviewEnabled   bool
	ReviewBaseURL   string
	ReviewKey       string
	ReviewModel     string
	ReviewRule      string
}

type Config struct {
	Addr       string
	DataDir    string
	Token      string
	MasterKey  []byte
	ObjectAddr string
	CORSOrigin string
	LinkTTL    time.Duration
	PosterFont string
	Snapshot   Snapshot
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

// LoadConfig 仅读取进程环境，保持测试版与生产凭据隔离。
func LoadConfig() (Config, error) {
	key, err := base64.StdEncoding.DecodeString(os.Getenv("TRIAL_MASTER_KEY"))
	if err != nil || len(key) != 32 {
		return Config{}, errors.New("TRIAL_MASTER_KEY 必须是32字节Base64")
	}
	ttl, err := strconv.Atoi(env("TRIAL_LINK_TTL_SECONDS", "300"))
	if err != nil || ttl < 10 || ttl > 3600 {
		return Config{}, errors.New("TRIAL_LINK_TTL_SECONDS 应为10至3600")
	}
	review, err := strconv.ParseBool(env("TRIAL_REVIEW_ENABLED", "false"))
	if err != nil {
		return Config{}, errors.New("TRIAL_REVIEW_ENABLED 应为布尔值")
	}
	cfg := Config{
		Addr: env("TRIAL_ADDR", "127.0.0.1:8092"), DataDir: env("TRIAL_DATA_DIR", "./data"),
		Token: os.Getenv("TRIAL_NODE_TOKEN"), MasterKey: key,
		ObjectAddr: env("TRIAL_OBJECT_ADDR", "127.0.0.1:8093"), CORSOrigin: env("TRIAL_CORS_ORIGIN", "http://127.0.0.1:8091"), LinkTTL: time.Duration(ttl) * time.Second,
		PosterFont: os.Getenv("TRIAL_POSTER_FONT"),
		Snapshot: Snapshot{
			GenerationMode: env("TRIAL_GENERATION_MODE", "mock"), StorageMode: env("TRIAL_STORAGE_MODE", "mock"), PoolDir: os.Getenv("TRIAL_POOL_DIR"),
			HuaweiBaseURL: env("HUAWEI_BASE_URL", "https://api.modelarts-maas.com/v1"), HuaweiKey: os.Getenv("HUAWEI_API_KEY"), HuaweiModel: env("HUAWEI_MODEL", "qwen-image"), HuaweiSize: env("HUAWEI_SIZE", "1024x1024"),
			COSBucketURL: os.Getenv("COS_BUCKET_URL"), COSSecretID: os.Getenv("COS_SECRET_ID"), COSSecretKey: os.Getenv("COS_SECRET_KEY"), COSRegion: os.Getenv("COS_REGION"), COSBucket: os.Getenv("COS_BUCKET"),
			ObjectPublicURL: env("TRIAL_OBJECT_PUBLIC_URL", "http://127.0.0.1:8093"), ReviewEnabled: review,
			ReviewBaseURL: os.Getenv("TRIAL_REVIEW_BASE_URL"), ReviewKey: os.Getenv("TRIAL_REVIEW_API_KEY"), ReviewModel: os.Getenv("TRIAL_REVIEW_MODEL"),
			ReviewRule: env("TRIAL_REVIEW_RULE", `审核校园艺术作品图片，只输出JSON：{"verdict":"PASS或DENIED","reason":"简短原因"}`),
		},
	}
	return cfg, cfg.Validate()
}

func validateURL(value string) bool {
	u, err := url.Parse(value)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == ""
}

// Validate 在受理任务前检查所有必需连接字段，不向错误中拼接配置值。
func (c Config) Validate() error {
	if len(c.Token) < 24 || len(c.MasterKey) != 32 {
		return errors.New("节点Token至少24字符，主密钥32字节")
	}
	s := c.Snapshot
	if s.GenerationMode != "mock" && s.GenerationMode != "huawei" {
		return errors.New("生图模式应为mock或huawei")
	}
	if s.StorageMode != "mock" && s.StorageMode != "cos" {
		return errors.New("存储模式应为mock或cos")
	}
	if !validateURL(s.ObjectPublicURL) || !validateURL(c.CORSOrigin) || strings.TrimSuffix(c.CORSOrigin, "/") != c.CORSOrigin {
		return errors.New("模拟对象URL及CORS origin配置无效")
	}
	u, _ := url.Parse(c.CORSOrigin)
	if u.Path != "" {
		return errors.New("CORS配置须为精确origin")
	}
	if s.GenerationMode == "huawei" && (!validateURL(s.HuaweiBaseURL) || s.HuaweiKey == "" || s.HuaweiModel == "") {
		return errors.New("华为云连接配置不完整")
	}
	if s.StorageMode == "cos" && (!validateURL(s.COSBucketURL) || s.COSSecretID == "" || s.COSSecretKey == "" || s.COSRegion == "" || s.COSBucket == "") {
		return errors.New("COS桶及凭据配置不完整")
	}
	if s.ReviewEnabled && (!validateURL(s.ReviewBaseURL) || s.ReviewKey == "" || s.ReviewModel == "") {
		return errors.New("图片审核连接配置不完整")
	}
	if c.LinkTTL < 10*time.Second || c.LinkTTL > time.Hour {
		return errors.New("签名有效期应为10秒至1小时")
	}
	return nil
}

func encryptSnapshot(key []byte, id string, snapshot Snapshot) ([]byte, error) {
	return encryptValue(key, id, snapshot)
}

func encryptValue(key []byte, id string, value any) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, raw, []byte(id)), nil
}

func decryptSnapshot(key []byte, id string, encrypted []byte) (Snapshot, error) {
	var snapshot Snapshot
	err := decryptValue(key, id, encrypted, &snapshot)
	return snapshot, err
}

func decryptValue(key []byte, id string, encrypted []byte, value any) error {
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil || len(encrypted) < gcm.NonceSize() {
		return errors.New("配置密文无效")
	}
	raw, err := gcm.Open(nil, encrypted[:gcm.NonceSize()], encrypted[gcm.NonceSize():], []byte(id))
	if err != nil {
		return errors.New("配置解密失败")
	}
	return json.Unmarshal(raw, value)
}
