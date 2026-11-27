package node

import (
	"encoding/base64"
	"encoding/json"
	"html"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

var diagnosticURLs = regexp.MustCompile(`https?://[^\s<>"']+`)
var diagnosticAuthorization = regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[A-Za-z0-9_~+/.=:-]+`)
var diagnosticSecrets = regexp.MustCompile(`(?i)\b(authorization|x-api-key|api[_ -]?key|access[_ -]?token|refresh[_ -]?token|token|password|secret|credential)["']?\s*[:=]\s*(?:"[^"]*"|'[^']*'|[^\s,;<>]+)`)
var diagnosticEncoded = regexp.MustCompile(`(?:data:[^,\s]*,[^\s<>"']*|[A-Za-z0-9+/]{80,}={0,2}|sk-[A-Za-z0-9_-]{8,})`)
var diagnosticHTML = regexp.MustCompile(`(?s)<[^>]*>`)
var diagnosticPayload = regexp.MustCompile(`(?i)\b(?:request[_ ]+(?:body|payload)|payload|b64_json|image_base64|image_bytes|messages)["']?\s*[:=]`)

func sanitizeProviderMessage(value string, cfg ProviderConfig) string {
	value = html.UnescapeString(value)
	redactions := append(append([]string{}, cfg.APIKeys...), cfg.diagnosticRedactions...)
	for _, secret := range redactions {
		if secret == "" {
			continue
		}
		for _, variant := range []string{secret, url.QueryEscape(secret), url.PathEscape(secret), base64.StdEncoding.EncodeToString([]byte(secret)), base64.RawStdEncoding.EncodeToString([]byte(secret))} {
			value = strings.ReplaceAll(value, variant, "[REDACTED]")
		}
	}
	if location := diagnosticPayload.FindStringIndex(value); location != nil {
		value = value[:location[0]] + "[请求正文已省略]"
	}
	value = diagnosticURLs.ReplaceAllString(value, "[URL已省略]")
	value = diagnosticAuthorization.ReplaceAllString(value, "$1 [REDACTED]")
	value = diagnosticSecrets.ReplaceAllString(value, "$1=[REDACTED]")
	value = diagnosticEncoded.ReplaceAllString(value, "[编码数据已省略]")
	value = diagnosticHTML.ReplaceAllString(value, " ")
	value = strings.Map(func(character rune) rune {
		if unicode.IsControl(character) {
			return ' '
		}
		return character
	}, value)
	value = strings.Join(strings.Fields(value), " ")
	runes := []rune(value)
	if len(runes) > 2000 {
		value = string(runes[:1999]) + "…"
	}
	return value
}

func providerDetails(status int, requestID string, body []byte, cfg ProviderConfig) *UpstreamDetails {
	details := &UpstreamDetails{Status: status, RequestID: sanitizeProviderMessage(requestID, cfg)}
	if len(body) > 64<<10 {
		return details
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) == nil {
		if nested := fields["error"]; len(nested) > 0 {
			var inner map[string]json.RawMessage
			if json.Unmarshal(nested, &inner) == nil {
				fields = inner
			}
		}
		read := func(name string) string {
			var value string
			_ = json.Unmarshal(fields[name], &value)
			return sanitizeProviderMessage(value, cfg)
		}
		details.Code = read("code")
		details.Type = read("type")
		details.SourceMessage = read("message")
	} else {
		details.SourceMessage = sanitizeProviderMessage(string(body), cfg)
	}
	return details
}

// taskError 保留内部鉴权接口所需的已脱敏供应商诊断，供主节点管理日志使用。
func taskError(value *Error) *Error {
	if value == nil {
		return nil
	}
	result := &Error{Code: value.Code, Message: value.Message}
	if value.Details != nil {
		details := *value.Details
		result.Details = &details
	}
	return result
}
