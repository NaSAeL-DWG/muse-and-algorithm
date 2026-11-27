package application

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"ai-gallery/backend/internal/captcha"
)

type TencentCaptchaSettings struct {
	AppID                  string `json:"appId"`
	AppSecretKeyConfigured bool   `json:"appSecretKeyConfigured"`
	SecretIDConfigured     bool   `json:"secretIdConfigured"`
	SecretKeyConfigured    bool   `json:"secretKeyConfigured"`
}

type AliyunCaptchaSettings struct {
	AppID            string `json:"appId"`
	AppKeyConfigured bool   `json:"appKeyConfigured"`
}

type CaptchaSettings struct {
	Enabled          bool                   `json:"enabled"`
	Provider         string                 `json:"provider"`
	ConfigVersion    int64                  `json:"configVersion"`
	Source           string                 `json:"source"`
	UpdatedAt        string                 `json:"updatedAt"`
	Configured       bool                   `json:"configured"`
	Code             string                 `json:"code"`
	Tencent          TencentCaptchaSettings `json:"tencent"`
	Aliyun           AliyunCaptchaSettings  `json:"aliyun"`
	LastVerification *CaptchaRecord         `json:"lastVerification,omitempty"`
}

type CaptchaSettingsInput struct {
	ConfigVersion int64  `json:"configVersion"`
	Enabled       bool   `json:"enabled"`
	Provider      string `json:"provider"`
	Tencent       struct {
		AppID             string `json:"appId"`
		AppSecretKey      string `json:"appSecretKey,omitempty"`
		SecretID          string `json:"secretId,omitempty"`
		SecretKey         string `json:"secretKey,omitempty"`
		ClearAppSecretKey bool   `json:"clearAppSecretKey,omitempty"`
		ClearSecretID     bool   `json:"clearSecretId,omitempty"`
		ClearSecretKey    bool   `json:"clearSecretKey,omitempty"`
	} `json:"tencent"`
	Aliyun struct {
		AppID       string `json:"appId"`
		AppKey      string `json:"appKey,omitempty"`
		ClearAppKey bool   `json:"clearAppKey,omitempty"`
	} `json:"aliyun"`
}

// UnmarshalJSON 要求管理表单明确携带开关和版本，并保留接口对未知字段的严格校验。
func (input *CaptchaSettingsInput) UnmarshalJSON(data []byte) error {
	var required struct {
		Enabled       *bool   `json:"enabled"`
		Provider      *string `json:"provider"`
		ConfigVersion *int64  `json:"configVersion"`
	}
	if err := json.Unmarshal(data, &required); err != nil {
		return err
	}
	if required.Enabled == nil || required.Provider == nil || required.ConfigVersion == nil {
		return errors.New("请明确提供认证开关、供应商和配置版本")
	}
	type plain CaptchaSettingsInput
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode((*plain)(input))
}

func (a *App) initializeCaptcha(ctx context.Context) error {
	a.captchaSource = "ENV"
	// 外部调用期间退出的核验保留为结果未知的服务异常，重启沿用消费摘要。
	if _, err := a.DB.ExecContext(ctx, `UPDATE captcha_records SET result='ERROR',code='INTERRUPTED',details='{"code":"INTERRUPTED"}' WHERE code='PENDING'`); err != nil {
		return err
	}
	var version int64
	var encrypted, updated string
	err := a.DB.QueryRowContext(ctx, `SELECT version,config_cipher,updated_at FROM captcha_settings WHERE id=1`).Scan(&version, &encrypted, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var config captcha.Config
	if err := json.Unmarshal([]byte(a.decrypt(encrypted)), &config); err != nil {
		return errors.New("人机认证配置解密失败，请检查主密钥")
	}
	config.ConfigVersion = version
	a.options.Captcha = a.options.Captcha.WithConfig(config)
	a.captchaSource, a.captchaUpdatedAt = "DATABASE", updated
	return nil
}

func (a *App) captchaSettingsLocked() CaptchaSettings {
	config := a.options.Captcha.Config()
	status := a.options.Captcha.Status()
	check := config
	check.Enabled = true
	complete := captcha.New(check).Status().Configured
	return CaptchaSettings{
		Enabled: config.Enabled, Provider: config.Provider, ConfigVersion: config.ConfigVersion,
		Source: a.captchaSource, UpdatedAt: a.captchaUpdatedAt, Configured: complete, Code: status.Code,
		Tencent: TencentCaptchaSettings{config.AppID, config.AppSecretKey != "", config.SecretID != "", config.SecretKey != ""},
		Aliyun:  AliyunCaptchaSettings{config.AliyunAppID, config.AliyunAppKey != ""},
	}
}

// CaptchaSettings 安全读取当前配置，最近正式核验反映已保存配置的实际使用结果。
func (a *App) CaptchaSettings(ctx context.Context) (CaptchaSettings, error) {
	a.captchaMu.RLock()
	value := a.captchaSettingsLocked()
	a.captchaMu.RUnlock()
	row := a.DB.QueryRowContext(ctx, `SELECT `+captchaRecordColumns+` FROM captcha_records WHERE provider=? AND config_version=? AND purpose='SUBMIT' AND upstream_called=1 ORDER BY created_at DESC,id DESC LIMIT 1`, value.Provider, value.ConfigVersion)
	last, err := scanCaptchaRecord(row)
	if err == nil {
		value.LastVerification = &last
	} else if !errors.Is(err, sql.ErrNoRows) {
		return value, err
	}
	return value, nil
}

func captchaVersionProblem() error {
	return problem(409, "CAPTCHA_CONFIG_CHANGED", "人机验证配置已更新，请重新验证")
}

func mergeCaptchaSecret(current, replacement string, clear bool) (string, error) {
	replacement = strings.TrimSpace(replacement)
	if len(replacement) > 4096 || (clear && replacement != "") {
		return "", problem(422, "INVALID_CAPTCHA_CONFIG", "密钥替换与清空操作需分别提交")
	}
	if clear {
		return "", nil
	}
	if replacement != "" {
		return replacement, nil
	}
	return current, nil
}

func mergeCaptchaSettings(current captcha.Config, input CaptchaSettingsInput) (captcha.Config, error) {
	if current.ConfigVersion != input.ConfigVersion {
		return current, captchaVersionProblem()
	}
	// 管理员明确填写的开关和供应商替代环境语法状态，沿用的仅为两家凭据。
	current = captcha.Config{ConfigVersion: current.ConfigVersion, AppID: current.AppID, AppSecretKey: current.AppSecretKey, SecretID: current.SecretID, SecretKey: current.SecretKey, AliyunAppID: current.AliyunAppID, AliyunAppKey: current.AliyunAppKey}
	current.Enabled, current.Provider = input.Enabled, input.Provider
	current.AppID, current.AliyunAppID = strings.TrimSpace(input.Tencent.AppID), strings.TrimSpace(input.Aliyun.AppID)
	var err error
	for _, field := range []struct {
		target *string
		value  string
		clear  bool
	}{
		{&current.AppSecretKey, input.Tencent.AppSecretKey, input.Tencent.ClearAppSecretKey},
		{&current.SecretID, input.Tencent.SecretID, input.Tencent.ClearSecretID},
		{&current.SecretKey, input.Tencent.SecretKey, input.Tencent.ClearSecretKey},
		{&current.AliyunAppKey, input.Aliyun.AppKey, input.Aliyun.ClearAppKey},
	} {
		*field.target, err = mergeCaptchaSecret(*field.target, field.value, field.clear)
		if err != nil {
			return current, err
		}
	}
	return current, validateCaptchaSettings(current)
}

func validateCaptchaSettings(config captcha.Config) error {
	if config.Provider != "TENCENT" && config.Provider != "ALIYUN_PNVS" {
		return problem(422, "INVALID_CAPTCHA_CONFIG", "请选择认证供应商")
	}
	if len(config.AppID) > 128 || len(config.AliyunAppID) > 128 {
		return problem(422, "INVALID_CAPTCHA_CONFIG", "认证应用编号过长")
	}
	if config.Enabled && !captcha.New(config).Status().Configured {
		return problem(422, "INVALID_CAPTCHA_CONFIG", "请完整填写所选供应商的有效配置")
	}
	return nil
}

// SaveCaptchaSettings 将完整配置加密为新版本，并在事务提交后原子切换运行快照。
func (a *App) SaveCaptchaSettings(ctx context.Context, input CaptchaSettingsInput, actor string) (CaptchaSettings, error) {
	a.captchaMu.Lock()
	defer a.captchaMu.Unlock()
	config, err := mergeCaptchaSettings(a.options.Captcha.Config(), input)
	if err != nil {
		return CaptchaSettings{}, err
	}
	return a.saveCaptchaSettingsLocked(ctx, config, actor, "CAPTCHA_CONFIG_SAVE")
}

// RestoreCaptchaEnvironment 把当前进程的环境值保存为新的数据库版本。
func (a *App) RestoreCaptchaEnvironment(ctx context.Context, expected int64, actor string) (CaptchaSettings, error) {
	a.captchaMu.Lock()
	defer a.captchaMu.Unlock()
	if a.options.Captcha.Config().ConfigVersion != expected {
		return CaptchaSettings{}, captchaVersionProblem()
	}
	config := captcha.FromEnv().Config()
	if err := validateCaptchaSettings(config); err != nil {
		return CaptchaSettings{}, err
	}
	config.ConfigVersion = expected
	return a.saveCaptchaSettingsLocked(ctx, config, actor, "CAPTCHA_CONFIG_RESTORE_ENV")
}

func (a *App) saveCaptchaSettingsLocked(ctx context.Context, config captcha.Config, actor, action string) (CaptchaSettings, error) {
	expected := config.ConfigVersion
	config.ConfigVersion++
	encrypted, err := a.encrypt(encode(config))
	if err != nil {
		return CaptchaSettings{}, err
	}
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return CaptchaSettings{}, err
	}
	defer tx.Rollback()
	updated := now()
	var result sql.Result
	if expected > 0 {
		result, err = tx.ExecContext(ctx, `UPDATE captcha_settings SET version=?,config_cipher=?,updated_at=? WHERE id=1 AND version=?`, config.ConfigVersion, encrypted, updated, expected)
	} else {
		result, err = tx.ExecContext(ctx, `INSERT INTO captcha_settings(id,version,config_cipher,updated_at)VALUES(1,?,?,?) ON CONFLICT(id) DO NOTHING`, config.ConfigVersion, encrypted, updated)
	}
	if err != nil {
		return CaptchaSettings{}, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return CaptchaSettings{}, err
	}
	if changed != 1 {
		return CaptchaSettings{}, captchaVersionProblem()
	}
	if err := recordAction(ctx, tx, actor, action, "captcha", config.ConfigVersion, ""); err != nil {
		return CaptchaSettings{}, err
	}
	if err := tx.Commit(); err != nil {
		return CaptchaSettings{}, err
	}
	a.options.Captcha = a.options.Captcha.WithConfig(config)
	a.captchaSource, a.captchaUpdatedAt = "DATABASE", updated
	a.logger.Info("人机认证配置已更新", "provider", config.Provider, "configVersion", config.ConfigVersion)
	return a.captchaSettingsLocked(), nil
}
