package application

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"strconv"
	"strings"
	"unicode/utf8"

	"ai-gallery/backend/internal/ai"
	"ai-gallery/backend/internal/media"
)

func configColumn(kind string) string {
	if kind == "GENERATION" {
		return "generation_version"
	}
	return "moderation_version"
}
func publicConfig(kind, raw string, id int64) map[string]any {
	result := map[string]any{}
	json.Unmarshal([]byte(raw), &result)
	count := 0
	if keys, ok := result["keyCiphers"].([]any); ok {
		count = len(keys)
	}
	if count == 0 && result["keyCipher"] != nil && result["keyCipher"] != "" {
		count = 1
	}
	result["keyCount"] = count
	delete(result, "keyCipher")
	delete(result, "keyCiphers")
	result["configVersion"] = id
	if result["authCooldownSeconds"] == nil {
		result["authCooldownSeconds"] = ai.DefaultAuthCooldownSeconds
	}
	if kind == "GENERATION" {
		provider, _ := result["provider"].(string)
		provider = ai.NormalizeGenerationProvider(provider)
		result["provider"] = provider
		result["capabilities"] = ai.GenerationCapabilities(ai.Config{Provider: provider})
	}
	return result
}

// ConfigView 返回生效配置与最新草稿，秘密仅以已配置标记展示。
func (a *App) ConfigView(ctx context.Context, kind string) (map[string]any, error) {
	var activeID int64
	var raw, tested string
	err := a.DB.QueryRowContext(ctx, `SELECT c.id,c.document,c.tested FROM config_versions c JOIN app_state s ON c.id=s.`+configColumn(kind)+` WHERE s.id=1`).Scan(&activeID, &raw, &tested)
	if err != nil {
		return nil, err
	}
	result := map[string]any{"active": publicConfig(kind, raw, activeID), "draft": nil}
	var draftID int64
	var draftRaw, draftTest string
	err = a.DB.QueryRowContext(ctx, `SELECT id,document,tested FROM config_versions WHERE kind=? AND state='DRAFT' ORDER BY id DESC LIMIT 1`, kind).Scan(&draftID, &draftRaw, &draftTest)
	if err == nil {
		result["draft"] = publicConfig(kind, draftRaw, draftID)
		tested = draftTest
	} else if err != sql.ErrNoRows {
		return nil, err
	}
	var tests map[string]bool
	json.Unmarshal([]byte(tested), &tests)
	result["tested"] = tests
	state, err := a.ReadState(ctx)
	if err != nil {
		return nil, err
	}
	result["emergency"] = state["enabled"]
	return result, nil
}

// SaveConfig 将修改保存为不可变草稿，保留省略的秘密引用。
func (a *App) SaveConfig(ctx context.Context, kind string, input map[string]json.RawMessage, actor string) (int64, error) {
	var expected int64
	if err := json.Unmarshal(input["expectedVersion"], &expected); err != nil {
		return 0, problem(422, "INVALID_CONFIG", "请提供配置版本")
	}
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var currentID int64
	var raw string
	err = tx.QueryRowContext(ctx, `SELECT id,document FROM config_versions WHERE kind=? AND state='DRAFT' ORDER BY id DESC LIMIT 1`, kind).Scan(&currentID, &raw)
	if err == sql.ErrNoRows {
		err = tx.QueryRowContext(ctx, `SELECT c.id,c.document FROM config_versions c JOIN app_state s ON c.id=s.`+configColumn(kind)+` WHERE s.id=1`).Scan(&currentID, &raw)
	}
	if err != nil {
		return 0, err
	}
	if currentID != expected {
		return 0, versionConflict()
	}
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		return 0, err
	}
	for key, value := range input {
		if key != "expectedVersion" && key != "apiKey" && key != "apiKeys" && key != "clearApiKey" && key != "keyCipher" && key != "keyCiphers" && key != "keyCount" && key != "keyConfigured" && key != "configVersion" {
			fields[key] = value
		}
	}
	var key string
	var clear bool
	json.Unmarshal(input["clearApiKey"], &clear)
	if clear {
		fields["keyCipher"] = json.RawMessage(`""`)
		fields["keyCiphers"] = json.RawMessage(`[]`)
		fields["keyCount"] = json.RawMessage(`0`)
		fields["keyConfigured"] = json.RawMessage(`false`)
	}
	if value, present := input["apiKey"]; present {
		if err := json.Unmarshal(value, &key); err != nil {
			return 0, problem(422, "INVALID_CONFIG", "密钥格式不正确")
		}
		if strings.TrimSpace(key) != "" {
			encrypted, err := a.encrypt(key)
			if err != nil {
				return 0, err
			}
			fields["keyCipher"] = json.RawMessage(encode(encrypted))
			fields["keyCiphers"] = json.RawMessage(encode([]string{encrypted}))
			fields["keyCount"] = json.RawMessage(`1`)
			fields["keyConfigured"] = json.RawMessage(`true`)
		}
	}
	if value, present := input["apiKeys"]; present {
		var keys []string
		if err := json.Unmarshal(value, &keys); err != nil || len(keys) == 0 || len(keys) > 20 {
			return 0, problem(422, "INVALID_CONFIG", "密钥池需要1到20个密钥")
		}
		ciphers := []string{}
		seen := map[string]bool{}
		for _, secret := range keys {
			secret = strings.TrimSpace(secret)
			if secret == "" || len(secret) > 8192 {
				return 0, problem(422, "INVALID_CONFIG", "密钥格式不正确")
			}
			if seen[secret] {
				continue
			}
			seen[secret] = true
			encrypted, err := a.encrypt(secret)
			if err != nil {
				return 0, err
			}
			ciphers = append(ciphers, encrypted)
		}
		fields["keyCipher"] = json.RawMessage(encode(ciphers[0]))
		fields["keyCiphers"] = json.RawMessage(encode(ciphers))
		fields["keyCount"] = json.RawMessage(encode(len(ciphers)))
		fields["keyConfigured"] = json.RawMessage(`true`)
	}
	authCooldown := ai.DefaultAuthCooldownSeconds
	if raw, present := fields["authCooldownSeconds"]; present {
		var seconds *int
		if err := json.Unmarshal(raw, &seconds); err != nil || seconds == nil || *seconds < 0 || *seconds > ai.MaxAuthCooldownSeconds {
			return 0, problem(422, "INVALID_CONFIG", "认证失败冷却时间需为0到86400秒的整数，0表示不冷却")
		}
		authCooldown = *seconds
	}
	fields["authCooldownSeconds"] = json.RawMessage(encode(authCooldown))
	document := encode(fields)
	if kind == "GENERATION" {
		var value GenerationConfig
		if err := decodeDocument(document, &value); err != nil {
			return 0, problem(422, "INVALID_CONFIG", "绘图配置格式不正确")
		}
		if value.Source == "OPENAI_COMPAT" {
			value.Source = "AI"
		}
		if value.Source != "AI" && value.Source != "FALLBACK" {
			return 0, problem(422, "INVALID_CONFIG", "请选择绘图服务或灵感盲盒")
		}
		value.Provider = ai.NormalizeGenerationProvider(value.Provider)
		if value.Provider != ai.GenerationProviderOpenAI && value.Provider != ai.GenerationProviderHuaweiMAAS {
			return 0, problem(422, "INVALID_CONFIG", "请选择支持的绘图服务协议")
		}
		if value.ImageSizes == nil {
			value.ImageSizes = map[string]string{"1:1": "1024x1024"}
		}
		for ratio, size := range value.ImageSizes {
			if ratio != "1:1" && ratio != "3:2" && ratio != "2:3" && ratio != "16:9" && ratio != "9:16" {
				return 0, problem(422, "INVALID_CONFIG", "图片比例映射不受支持")
			}
			parts := strings.Split(size, "x")
			if len(parts) != 2 {
				return 0, problem(422, "INVALID_CONFIG", "尺寸使用宽x高格式")
			}
			width, e1 := strconv.Atoi(parts[0])
			height, e2 := strconv.Atoi(parts[1])
			if e1 != nil || e2 != nil || width < 64 || height < 64 || width > 4096 || height > 4096 {
				return 0, problem(422, "INVALID_CONFIG", "图片尺寸需在64到4096像素范围")
			}
		}
		if value.TimeoutMS < 1000 || value.TimeoutMS > 300000 || value.MaxRetries < 0 || value.MaxRetries > 3 || value.Concurrency < 1 || value.Concurrency > 32 || value.QueueLimit < 1 || value.QueueLimit > 1000 {
			return 0, problem(422, "INVALID_CONFIG", "绘图超时、并发或队列配置超出范围")
		}
		if err := validateURL(value.BaseURL, a.options.AllowHTTP); err != nil {
			return 0, err
		}
		if value.Source == "AI" && (value.BaseURL == "" || value.Model == "" || a.decrypt(value.KeyCipher) == "") {
			return 0, problem(422, "GENERATION_NOT_CONFIGURED", "请配置绘图地址、模型和密钥")
		}
		document = encode(value)
	} else {
		var value ModerationConfig
		if err := decodeDocument(document, &value); err != nil {
			return 0, problem(422, "INVALID_CONFIG", "审核配置格式不正确")
		}
		if value.TimeoutMS < 1000 || value.TimeoutMS > 30000 || value.MaxRetries < 0 || value.MaxRetries > 3 || value.StageTimeoutMS < value.TimeoutMS || value.StageTimeoutMS > 180000 || len(value.RetryDelaysMS) < value.MaxRetries {
			return 0, problem(422, "INVALID_CONFIG", "审核重试和时限配置超出范围")
		}
		for _, delay := range value.RetryDelaysMS {
			if delay < 0 || delay > 30000 {
				return 0, problem(422, "INVALID_CONFIG", "审核退避时长超出范围")
			}
		}
		if value.ResponseFormat != "JSON_SCHEMA" && value.ResponseFormat != "JSON_OBJECT" {
			return 0, problem(422, "INVALID_CONFIG", "请选择明确的结构化响应格式")
		}
		if err := validateURL(value.BaseURL, a.options.AllowHTTP); err != nil {
			return 0, err
		}
		if (value.Precheck.AIEnabled || value.Postcheck.AIEnabled) && (value.BaseURL == "" || value.Model == "" || a.decrypt(value.KeyCipher) == "") {
			return 0, problem(422, "MODERATION_NOT_CONFIGURED", "请配置审核地址、模型和密钥")
		}
		document = encode(value)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE config_versions SET state='SUPERSEDED' WHERE kind=? AND state='DRAFT'`, kind); err != nil {
		return 0, err
	}
	id, err := insertConfig(ctx, tx, kind, json.RawMessage(document))
	if err != nil {
		return 0, err
	}
	if err := recordAction(ctx, tx, actor, "CONFIG_DRAFT", kind, id, ""); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// TestConfig 使用固定文字和真实PNG检查当前草稿的供应商能力。
func (a *App) TestConfig(ctx context.Context, kind string, id int64) (map[string]bool, error) {
	var raw string
	if err := a.DB.QueryRowContext(ctx, `SELECT document FROM config_versions WHERE id=? AND kind=? AND state='DRAFT'`, id, kind).Scan(&raw); err != nil {
		return nil, versionConflict()
	}
	if _, err := a.DB.ExecContext(ctx, `UPDATE config_versions SET tested='{}' WHERE id=? AND state='DRAFT'`, id); err != nil {
		return nil, err
	}
	result := map[string]bool{"text": false, "image": false, "generation": false}
	if kind == "GENERATION" {
		var cfg GenerationConfig
		json.Unmarshal([]byte(raw), &cfg)
		if cfg.Source == "FALLBACK" {
			items, err := a.ListPool(ctx)
			if err != nil || len(items) == 0 {
				return nil, problem(409, "EMPTY_POOL", "请先添加已检查的灵感盲盒素材")
			}
		} else {
			if len(cfg.ImageSizes) == 0 {
				cfg.ImageSizes = map[string]string{"1:1": "1024x1024"}
			}
			for _, size := range cfg.ImageSizes {
				cfg.ImageSize = size
				if a.options.Node != nil {
					var tested map[string]bool
					if err := a.options.Node.JSON(ctx, "POST", "/internal/v1/diagnostics", map[string]any{"kind": "GENERATION", "generation": a.remoteGeneration(cfg)}, &tested); err != nil {
						return nil, remoteProblem(err)
					}
					continue
				}
				data, _, err := a.options.Generate(ctx, a.generationProvider(cfg, "capability_"+newID("test")), "A watercolor illustration of a quiet school library, no text.")
				if err != nil {
					return nil, providerProblem(err)
				}
				if _, _, err := media.Decode(data); err != nil {
					return nil, problem(422, "INVALID_IMAGE", "绘图服务未返回有效图片")
				}
			}
		}
		result["generation"] = true
	} else {
		var cfg ModerationConfig
		json.Unmarshal([]byte(raw), &cfg)
		provider := a.providerConfig(cfg)
		if cfg.Precheck.AIEnabled {
			_, err := a.options.Moderate(ctx, provider, "校园图书馆与秋日树影", nil)
			if err != nil {
				return nil, providerProblem(err)
			}
			result["text"] = true
		}
		if cfg.Postcheck.AIEnabled {
			var err error
			if a.options.Node != nil {
				var tested map[string]bool
				err = a.options.Node.JSON(ctx, "POST", "/internal/v1/diagnostics", map[string]any{"kind": "MODERATION", "moderation": a.remoteModeration(cfg)}, &tested)
				if err != nil {
					return nil, remoteProblem(err)
				}
			} else {
				_, err = a.options.Moderate(ctx, provider, "", testPNG())
			}
			if err != nil {
				return nil, providerProblem(err)
			}
			result["image"] = true
		}
	}
	_, err := a.DB.ExecContext(ctx, `UPDATE config_versions SET tested=? WHERE id=? AND state='DRAFT'`, encode(result), id)
	return result, err
}
func testPNG() []byte {
	picture := image.NewRGBA(image.Rect(0, 0, 96, 96))
	for y := 0; y < 96; y++ {
		for x := 0; x < 96; x++ {
			picture.Set(x, y, color.RGBA{R: 180 + uint8(x/4), G: 200, B: 190, A: 255})
		}
	}
	var buffer bytes.Buffer
	png.Encode(&buffer, picture)
	return buffer.Bytes()
}
func providerProblem(err error) error {
	code := "UPSTREAM_ERROR"
	var value *ai.CallError
	if errors.As(err, &value) {
		code = value.Code
	}
	return providerAPIProblem(code, "服务能力测试失败，请检查模型、连接和响应格式", err)
}

// ActivateConfig 校验当前版本与草稿状态后原子切换配置，能力测试用于独立诊断。
func (a *App) ActivateConfig(ctx context.Context, kind string, id, expected int64, actor string) (map[string]any, error) {
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var activeID int64
	var restore sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT `+configColumn(kind)+`,emergency_restore FROM app_state WHERE id=1`).Scan(&activeID, &restore); err != nil {
		return nil, err
	}
	if restore.Valid {
		return nil, problem(409, "EMERGENCY_ACTIVE", "请先退出应急预设再激活常规配置")
	}
	if activeID != expected {
		return nil, versionConflict()
	}
	var raw string
	if err := tx.QueryRowContext(ctx, `SELECT document FROM config_versions WHERE id=? AND kind=? AND state='DRAFT'`, id, kind).Scan(&raw); err != nil {
		return nil, versionConflict()
	}
	if _, err := tx.ExecContext(ctx, `UPDATE config_versions SET state='SUPERSEDED' WHERE id=?`, activeID); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE config_versions SET state='ACTIVE' WHERE id=?`, id); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE app_state SET `+configColumn(kind)+`=?,state_version=state_version+1 WHERE id=1`, id); err != nil {
		return nil, err
	}
	if err := recordAction(ctx, tx, actor, "CONFIG_ACTIVATE", kind, id, ""); err != nil {
		return nil, err
	}
	return publicConfig(kind, raw, id), tx.Commit()
}

// Keywords 返回具有来源与归一化说明的当前词库版本。
func (a *App) Keywords(ctx context.Context, version int64) (KeywordConfig, error) {
	var value KeywordConfig
	var raw string
	var err error
	if version == 0 {
		err = a.DB.QueryRowContext(ctx, `SELECT k.id,k.document FROM config_versions k JOIN app_state s ON s.keyword_version=k.id WHERE s.id=1`).Scan(&value.Version, &raw)
	} else {
		value.Version = version
		err = a.DB.QueryRowContext(ctx, `SELECT document FROM config_versions WHERE id=? AND kind='KEYWORDS'`, version).Scan(&raw)
	}
	if err != nil {
		return value, err
	}
	id := value.Version
	json.Unmarshal([]byte(raw), &value)
	value.Version = id
	return value, nil
}
func (a *App) SaveKeywords(ctx context.Context, input KeywordConfig, expected int64, actor string) (KeywordConfig, error) {
	if len(input.Terms) > 10000 || input.Source == "" || input.License == "" || input.Attribution == "" {
		return input, problem(422, "INVALID_KEYWORDS", "请提供词库来源、许可与署名，词条上限10000")
	}
	terms := []string{}
	seen := map[string]bool{}
	for _, term := range input.Terms {
		term = strings.TrimSpace(term)
		if term != "" {
			length := utf8.RuneCountInString(ai.NormalizeKeyword(term))
			if length < 2 || length > 80 {
				return input, problem(422, "INVALID_KEYWORDS", "词条使用2到80个字符的明确表达")
			}
		}
		if term != "" && !seen[term] {
			seen[term] = true
			terms = append(terms, term)
		}
	}
	input.Terms = terms
	input.Normalization = ai.KeywordNormalizationVersion
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return input, err
	}
	defer tx.Rollback()
	var current int64
	if err := tx.QueryRowContext(ctx, `SELECT keyword_version FROM app_state WHERE id=1`).Scan(&current); err != nil {
		return input, err
	}
	if current != expected {
		return input, versionConflict()
	}
	id, err := insertConfig(ctx, tx, "KEYWORDS", input)
	if err != nil {
		return input, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE app_state SET keyword_version=?,state_version=state_version+1 WHERE id=1`, id); err != nil {
		return input, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE config_versions SET state=CASE WHEN id=? THEN 'ACTIVE' ELSE 'SUPERSEDED' END WHERE kind='KEYWORDS'`, id); err != nil {
		return input, err
	}
	if err := recordAction(ctx, tx, actor, "KEYWORDS_UPDATE", "keywords", id, ""); err != nil {
		return input, err
	}
	input.Version = id
	return input, tx.Commit()
}

// Emergency 在同一事务保存恢复点与应急配置，重复启用沿用原恢复点。
func (a *App) Emergency(ctx context.Context, enabled bool, actor string) (map[string]any, error) {
	if enabled {
		items, err := a.ListPool(ctx)
		if err != nil || len(items) == 0 {
			return nil, problem(409, "EMPTY_POOL", "应急预设需要已检查的本地素材")
		}
	}
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var genID, modID int64
	var restore sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT generation_version,moderation_version,emergency_restore FROM app_state WHERE id=1`).Scan(&genID, &modID, &restore); err != nil {
		return nil, err
	}
	if enabled == restore.Valid {
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return a.ReadState(ctx)
	}
	if enabled {
		var genRaw, modRaw string
		if err := tx.QueryRowContext(ctx, `SELECT document FROM config_versions WHERE id=?`, genID).Scan(&genRaw); err != nil {
			return nil, err
		}
		if err := tx.QueryRowContext(ctx, `SELECT document FROM config_versions WHERE id=?`, modID).Scan(&modRaw); err != nil {
			return nil, err
		}
		var gen GenerationConfig
		var mod ModerationConfig
		json.Unmarshal([]byte(genRaw), &gen)
		json.Unmarshal([]byte(modRaw), &mod)
		gen.Source = "FALLBACK"
		mod.Precheck.KeywordEnabled = true
		mod.Precheck.AIEnabled = false
		mod.Postcheck.AIEnabled = false
		newGen, err := insertConfig(ctx, tx, "GENERATION", gen)
		if err != nil {
			return nil, err
		}
		newMod, err := insertConfig(ctx, tx, "MODERATION", mod)
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE config_versions SET state='SUPERSEDED' WHERE id IN (?,?)`, genID, modID); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE config_versions SET state='ACTIVE' WHERE id IN (?,?)`, newGen, newMod); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE app_state SET generation_version=?,moderation_version=?,emergency_restore=?,state_version=state_version+1 WHERE id=1`, newGen, newMod, encode([]int64{genID, modID})); err != nil {
			return nil, err
		}
	} else {
		var saved []int64
		if err := json.Unmarshal([]byte(restore.String), &saved); err != nil || len(saved) != 2 {
			return nil, problem(500, "INVALID_RESTORE_POINT", "应急恢复点不可用")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE config_versions SET state='SUPERSEDED' WHERE id IN (?,?)`, genID, modID); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE config_versions SET state='ACTIVE' WHERE id IN (?,?)`, saved[0], saved[1]); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE app_state SET generation_version=?,moderation_version=?,emergency_restore=NULL,state_version=state_version+1 WHERE id=1`, saved[0], saved[1]); err != nil {
			return nil, err
		}
	}
	if err := recordAction(ctx, tx, actor, "EMERGENCY", "app", 0, encode(map[string]bool{"enabled": enabled})); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return a.ReadState(ctx)
}
