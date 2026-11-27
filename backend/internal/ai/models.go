package ai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxModelCount          = 2000
	maxModelIDLength       = 256
	maxModelsResponseBytes = 2 << 20
)

// Model 仅公开供应商返回的可选模型标识。
type Model struct {
	ID string `json:"id"`
}

// 模型枚举的权限可与生成、审核权限不同，凭据健康状态单独维护。
var modelKeyPool = credentialPool{providers: map[string]*providerCredentials{}}

// ListModels 查询 OpenAI 兼容 models 端点，模型名尚未填写时同样可用。
func ListModels(ctx context.Context, cfg Config) ([]Model, error) {
	address, err := serviceEndpoint(cfg, "/models")
	if err != nil {
		return nil, err
	}
	// 管理界面中的发现请求使用固定短时限，避免沿用绘图的长任务预算。
	if cfg.Timeout <= 0 || cfg.Timeout > 15*time.Second {
		cfg.Timeout = 15 * time.Second
	}
	result, err := performRequest(ctx, cfg, http.MethodGet, address, nil, false, maxModelsResponseBytes, &modelKeyPool)
	if err != nil {
		var classified *CallError
		if errors.As(err, &classified) && (classified.HTTPStatus == 404 || classified.HTTPStatus == 405 || classified.HTTPStatus == 501) {
			classified.Code = "MODELS_NOT_SUPPORTED"
		}
		return nil, err
	}
	var envelope struct {
		Data *[]Model `json:"data"`
	}
	if json.Unmarshal(result.body, &envelope) != nil || envelope.Data == nil || len(*envelope.Data) > maxModelCount {
		return nil, withResponseDetails(cfg, result, &CallError{Code: "INVALID_RESPONSE"})
	}
	items := make([]Model, 0, len(*envelope.Data))
	seen := map[string]bool{}
	for _, item := range *envelope.Data {
		id := strings.TrimSpace(item.ID)
		if !utf8.ValidString(id) || utf8.RuneCountInString(id) > maxModelIDLength || strings.ContainsFunc(id, unicode.IsControl) {
			return nil, withResponseDetails(cfg, result, &CallError{Code: "INVALID_RESPONSE"})
		}
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		items = append(items, Model{ID: id})
	}
	if len(items) == 0 {
		return nil, withResponseDetails(cfg, result, &CallError{Code: "EMPTY_MODELS"})
	}
	return items, nil
}
