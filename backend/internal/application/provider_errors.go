package application

import (
	"errors"

	"ai-gallery/backend/internal/ai"
)

// providerAPIProblem 仅接收适配器已脱敏的故障信息，内部数据库异常沿用通用错误响应。
func providerAPIProblem(code, message string, err error) error {
	result := &APIError{Status: 422, Code: code, Message: message}
	var classified *ai.CallError
	if !errors.As(err, &classified) {
		return result
	}
	if classified.HTTPStatus == 0 && classified.ProviderCode == "" && classified.ProviderType == "" && classified.ProviderRequestID == "" && classified.SourceMessage == "" {
		return result
	}
	result.Details = &ErrorDetails{
		UpstreamStatus:    classified.HTTPStatus,
		UpstreamCode:      classified.ProviderCode,
		UpstreamType:      classified.ProviderType,
		UpstreamRequestID: classified.ProviderRequestID,
		SourceMessage:     classified.SourceMessage,
	}
	return result
}
