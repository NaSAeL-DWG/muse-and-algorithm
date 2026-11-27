package application

import (
	"errors"
	"fmt"
	"strings"

	"ai-gallery/backend/internal/ai"
	"ai-gallery/backend/internal/domestic"
)

// logFailure 在已知凭据的调用边界整理原始错误，所有输出均经过同一有界脱敏流程。
func (a *App) logFailure(message string, err error, cfg ai.Config, attributes ...any) {
	if err == nil {
		return
	}
	cfg.APIKeys = append(append([]string{}, cfg.APIKeys...), a.options.DefaultAI.APIKeys...)
	cfg.APIKeys = append(cfg.APIKeys, a.options.DefaultAI.APIKey)
	if a.options.Node != nil {
		cfg.APIKeys = append(cfg.APIKeys, a.options.Node.Token)
	}
	parts := []string{err.Error()}
	addDetails := func(status int, code, kind, requestID, source string) {
		if status > 0 {
			parts = append(parts, fmt.Sprintf("upstreamStatus=%d", status))
		}
		for _, field := range []struct{ key, value string }{{"upstreamCode", code}, {"upstreamType", kind}, {"upstreamRequestId", requestID}, {"sourceMessage", source}} {
			if field.value != "" {
				parts = append(parts, field.key+"="+field.value)
			}
		}
	}
	var call *ai.CallError
	var node *domestic.Error
	var api *APIError
	switch {
	case errors.As(err, &call):
		addDetails(call.HTTPStatus, call.ProviderCode, call.ProviderType, call.ProviderRequestID, call.SourceMessage)
		if call.Cause != nil {
			parts = append(parts, call.Cause.Error())
		}
	case errors.As(err, &node):
		if node.Status > 0 {
			parts = append(parts, fmt.Sprintf("nodeStatus=%d", node.Status))
		}
		if node.Details != nil {
			details := node.Details
			addDetails(details.UpstreamStatus, details.UpstreamCode, details.UpstreamType, details.UpstreamRequestID, details.SourceMessage)
		} else if node.Message != "" {
			parts = append(parts, node.Message)
		}
	case errors.As(err, &api):
		if api.Details != nil {
			details := api.Details
			addDetails(details.UpstreamStatus, details.UpstreamCode, details.UpstreamType, details.UpstreamRequestID, details.SourceMessage)
		}
	}
	attributes = append(attributes, "details", ai.SanitizeDiagnostic(strings.Join(parts, "; "), cfg, 4096))
	a.logger.Error(message, attributes...)
}

// LogServiceError 为 HTTP 适配层记录已经分类的服务错误及请求关联编号。
func (a *App) LogServiceError(message string, err error, attributes ...any) {
	a.logFailure(message, err, ai.Config{}, attributes...)
}

// nodeCallError 保留国内任务返回的供应商错误，清洗使用任务快照中的两组凭据。
func nodeCallError(node *domestic.Error, cfg ai.Config, code, taskID string) *ai.CallError {
	failure := &ai.CallError{Code: code, TaskID: taskID}
	if node == nil {
		return failure
	}
	failure.HTTPStatus = node.Status
	if node.Details == nil {
		failure.SourceMessage = ai.SanitizeDiagnostic(node.Message, cfg, 2000)
		return failure
	}
	details := node.Details
	if details.UpstreamStatus >= 400 && details.UpstreamStatus <= 599 {
		failure.HTTPStatus = details.UpstreamStatus
	}
	failure.ProviderCode = ai.SanitizeDiagnostic(details.UpstreamCode, cfg, 200)
	failure.ProviderType = ai.SanitizeDiagnostic(details.UpstreamType, cfg, 200)
	failure.ProviderRequestID = ai.SanitizeDiagnostic(details.UpstreamRequestID, cfg, 200)
	failure.SourceMessage = ai.SanitizeDiagnostic(details.SourceMessage, cfg, 2000)
	return failure
}
