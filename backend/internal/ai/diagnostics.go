package ai

import (
	"encoding/json"
	"html"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

const maxSourceMessageCharacters = 2000

// SanitizeDiagnostic 对已选择的远程错误字段再次脱敏，供国内节点诊断边界复用。
func SanitizeDiagnostic(value string, cfg Config, limit int) string {
	return sanitizeDiagnostic(value, cfg, limit)
}

var (
	htmlPrivateBlocks = regexp.MustCompile(`(?is)<(?:script|style)\b[^>]*>.*?</(?:script|style)\s*>`)
	htmlTags          = regexp.MustCompile(`(?s)<[^>]*>`)
	diagnosticURL     = regexp.MustCompile(`https?://[^\s<>"']+`)
	diagnosticAuth    = regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[A-Za-z0-9_~+/.=:-]+`)
	diagnosticSecret  = regexp.MustCompile(`(?i)\b(authorization|x-api-key|api[_ -]?key|access[_ -]?token|refresh[_ -]?token|id[_ -]?token|token|password|passwd|secret|credential|api[_ -]?secret)["']?\s*[:=]\s*(?:"[^"]*"|'[^']*'|(?:Bearer|Basic)\s+[^\s,;<>]+|[^\s,;<>]+)`)
	diagnosticAPIKey  = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}`)
	diagnosticJWT     = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)
	diagnosticDataURI = regexp.MustCompile(`(?i)data:[^,\s]*,[^\s<>"']*`)
	diagnosticBase64  = regexp.MustCompile(`[A-Za-z0-9+/]{80,}={0,2}`)
	diagnosticPayload = regexp.MustCompile(`(?i)\b(?:request[_ ]+(?:body|payload)|payload|b64_json|image_base64|image_bytes|messages)["']?\s*[:=]`)
	percentEscape     = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)
)

type upstreamDiagnostic struct {
	code, kind, message string
}

// extractUpstreamDiagnostic 只读取错误字段，成功响应中的图片与聊天正文保持在调用边界内。
func extractUpstreamDiagnostic(body []byte) upstreamDiagnostic {
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) == nil && fields != nil {
		result := diagnosticFields(fields)
		if raw, ok := fields["error"]; ok {
			var nested map[string]json.RawMessage
			if json.Unmarshal(raw, &nested) == nil && nested != nil {
				inner := diagnosticFields(nested)
				if inner.code != "" {
					result.code = inner.code
				}
				if inner.kind != "" {
					result.kind = inner.kind
				}
				if inner.message != "" {
					result.message = inner.message
				}
			} else if result.message == "" {
				_ = json.Unmarshal(raw, &result.message)
			}
		}
		return result
	}
	// 无结构的网关错误按纯文本呈现；JSON数组与正文片段不作为整份响应公开。
	text := strings.TrimSpace(string(body))
	if strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[") {
		return upstreamDiagnostic{}
	}
	text = htmlPrivateBlocks.ReplaceAllString(text, " ")
	text = htmlTags.ReplaceAllString(text, " ")
	return upstreamDiagnostic{message: html.UnescapeString(text)}
}

func diagnosticFields(fields map[string]json.RawMessage) upstreamDiagnostic {
	read := func(names ...string) string {
		for _, name := range names {
			var value string
			if json.Unmarshal(fields[name], &value) == nil && strings.TrimSpace(value) != "" {
				return value
			}
		}
		return ""
	}
	code := read("code", "error_code")
	if code == "" {
		for _, name := range []string{"code", "error_code"} {
			var number json.Number
			if json.Unmarshal(fields[name], &number) == nil && number != "" {
				code = number.String()
				break
			}
		}
	}
	return upstreamDiagnostic{
		code:    code,
		kind:    read("type", "error_type"),
		message: read("message", "error_msg", "detail", "msg"),
	}
}

// sanitizeDiagnostic 保留源错误的可读原因，同时清除凭据、签名参数和请求载荷。
func sanitizeDiagnostic(value string, cfg Config, limit int) string {
	value = html.UnescapeString(value)
	value = redactConfiguredKeys(value, cfg)
	value = diagnosticDataURI.ReplaceAllString(value, "[图片数据已省略]")
	if location := diagnosticPayload.FindStringIndex(value); location != nil {
		value = value[:location[0]] + "[请求正文已省略]"
	}
	value = diagnosticURL.ReplaceAllStringFunc(value, func(address string) string {
		parsed, err := url.Parse(address)
		if err != nil {
			return "[URL已省略]"
		}
		parsed.User = nil
		parsed.RawQuery = ""
		parsed.Fragment = ""
		// URL解析会解码路径，再按明文密钥过滤，覆盖路径中的百分号编码。
		parsed.Path = redactConfiguredKeys(parsed.Path, cfg)
		parsed.RawPath = ""
		return parsed.String()
	})
	value = diagnosticSecret.ReplaceAllString(value, "$1=[REDACTED]")
	value = diagnosticAuth.ReplaceAllString(value, "$1 [REDACTED]")
	value = diagnosticAPIKey.ReplaceAllString(value, "[REDACTED]")
	value = diagnosticJWT.ReplaceAllString(value, "[REDACTED]")
	value = diagnosticBase64.ReplaceAllString(value, "[编码数据已省略]")
	value = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, value)
	value = strings.Join(strings.Fields(value), " ")
	runes := []rune(value)
	if len(runes) > limit {
		value = string(runes[:limit-1]) + "…"
	}
	return value
}

func redactConfiguredKeys(value string, cfg Config) string {
	for _, key := range append([]string{cfg.APIKey}, cfg.APIKeys...) {
		if key = strings.TrimSpace(key); key == "" {
			continue
		}
		for _, variant := range []string{key, url.QueryEscape(key), url.PathEscape(key)} {
			value = strings.ReplaceAll(value, variant, "[REDACTED]")
			if strings.Contains(variant, "%") {
				pattern := percentEscape.ReplaceAllStringFunc(regexp.QuoteMeta(variant), func(escape string) string { return "(?i:" + escape + ")" })
				value = regexp.MustCompile(pattern).ReplaceAllString(value, "[REDACTED]")
			}
		}
	}
	return value
}

func withResponseDetails(cfg Config, result callResult, failure *CallError) *CallError {
	diagnostic := extractUpstreamDiagnostic(result.body)
	failure.HTTPStatus = result.status
	failure.ProviderRequestID = sanitizeDiagnostic(result.requestID, cfg, 200)
	failure.Latency = result.latency
	if diagnostic.code != "" {
		failure.ProviderCode = sanitizeDiagnostic(diagnostic.code, cfg, 200)
	}
	if diagnostic.kind != "" {
		failure.ProviderType = sanitizeDiagnostic(diagnostic.kind, cfg, 200)
	}
	failure.SourceMessage = sanitizeDiagnostic(diagnostic.message, cfg, maxSourceMessageCharacters)
	return failure
}
