package captcha

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"unicode"

	sdkerrors "github.com/tencentcloud/tencentcloud-sdk-go/tencentcloud/common/errors"
)

// Diagnostic 是日志与认证历史共用的安全错误投影；Error 始终只返回公开错误码。
type Diagnostic struct {
	Code         string `json:"code"`
	UpstreamCode string `json:"upstreamCode,omitempty"`
	Message      string `json:"message,omitempty"`
	Description  string `json:"description,omitempty"`
	RequestID    string `json:"requestId,omitempty"`
	HTTPStatus   int    `json:"httpStatus,omitempty"`
}

type verificationFailure struct {
	reason string
	cause  error
	detail Diagnostic
}

func (e verificationFailure) Error() string { return e.Unwrap().Error() }
func (e verificationFailure) Unwrap() error {
	if e.cause != nil {
		return e.cause
	}
	return ErrUnavailable
}

// DiagnosticCode 提供固定的运维错误分类。
func DiagnosticCode(err error) string { return DiagnosticDetails(err).Code }

// DiagnosticDetails 提供固定分类及已在适配边界脱敏的供应商白名单字段。
func DiagnosticDetails(err error) Diagnostic {
	if err == nil {
		return Diagnostic{Code: "VERIFIED"}
	}
	var failure verificationFailure
	if errors.As(err, &failure) {
		detail := failure.detail
		detail.Code = failure.reason
		return detail
	}
	switch {
	case errors.Is(err, ErrConfigChanged):
		return Diagnostic{Code: "CONFIG_CHANGED"}
	case errors.Is(err, ErrInvalid):
		return Diagnostic{Code: "INVALID_TICKET"}
	case errors.Is(err, ErrRequired):
		return Diagnostic{Code: "MISSING_TICKET"}
	default:
		return Diagnostic{Code: "UNAVAILABLE"}
	}
}

func (s *Service) tencentFailure(ctx context.Context, err error, proof *Proof, userIP string) error {
	if upstreamFailureCode(ctx, err) == "TIMEOUT" {
		return verificationFailure{reason: "TIMEOUT"}
	}
	var transportFailure verificationFailure
	if errors.As(err, &transportFailure) {
		transportFailure.detail = s.safeDiagnostic(transportFailure.detail, proof, userIP)
		return transportFailure
	}
	detail := Diagnostic{Code: upstreamFailureCode(ctx, err)}
	var sdkError *sdkerrors.TencentCloudSDKError
	if errors.As(err, &sdkError) && !strings.HasPrefix(sdkError.GetCode(), "ClientError.") {
		// SDK 的解析错误消息可包含整段响应，仅接收供应商结构化错误。
		detail.UpstreamCode = sdkError.GetCode()
		detail.Message = sdkError.GetMessage()
		detail.RequestID = sdkError.GetRequestId()
	}
	return verificationFailure{reason: detail.Code, detail: s.safeDiagnostic(detail, proof, userIP)}
}

func upstreamFailureCode(ctx context.Context, err error) string {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return "TIMEOUT"
	}
	var sdkError *sdkerrors.TencentCloudSDKError
	if errors.As(err, &sdkError) {
		code := sdkError.GetCode()
		switch {
		case strings.HasPrefix(code, "AuthFailure"):
			return "AUTH_FAILURE"
		case strings.HasPrefix(code, "UnauthorizedOperation"):
			return "PERMISSION_OR_PACKAGE_ERROR"
		case strings.HasPrefix(code, "RequestLimitExceeded"):
			return "UPSTREAM_RATE_LIMITED"
		}
	}
	return "UPSTREAM_ERROR"
}

var sensitiveAssignment = regexp.MustCompile(`(?i)(["']?(?:ticket|randstr|lot_number|lotnumber|captcha_output|captchaoutput|pass_token|passtoken|gen_time|gentime|sign_token|signtoken|signature|authorization|credential|app_secret_key|appsecretkey|app_key|appkey|secret_id|secretid|secret_key|secretkey|user_ip|userip|ip)["']?\s*[:=]\s*)(?:"[^"\r\n]*"|'[^'\r\n]*'|[^\s,;&}]+)`)
var ipCandidate = regexp.MustCompile(`[0-9A-Fa-f:.%]+`)

func (s *Service) safeDiagnostic(detail Diagnostic, proof *Proof, userIP string) Diagnostic {
	// 同时清理明文、表单转义及 JSON 转义值；长值先处理，避免重叠值留下尾部。
	values := []string{s.config.AppSecretKey, s.config.SecretID, s.config.SecretKey, s.config.AliyunAppKey, userIP}
	if proof != nil {
		values = append(values, proof.Ticket, proof.Randstr, proof.LotNumber, proof.CaptchaOutput, proof.PassToken, proof.GenTime)
		if s.config.AliyunAppKey != "" && proof.LotNumber != "" {
			values = append(values, aliyunSignature(s.config.AliyunAppKey, proof.LotNumber))
		}
	}
	var secrets []string
	for _, value := range values {
		if value == "" {
			continue
		}
		secrets = append(secrets, value, url.QueryEscape(value), url.PathEscape(value))
		encoded, _ := json.Marshal(value)
		if len(encoded) > 2 {
			secrets = append(secrets, string(encoded[1:len(encoded)-1]))
		}
	}
	sort.Slice(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
	sanitize := func(value string, limit int) string {
		for _, secret := range secrets {
			value = strings.ReplaceAll(value, secret, "[REDACTED]")
		}
		value = sensitiveAssignment.ReplaceAllString(value, "$1[REDACTED]")
		value = ipCandidate.ReplaceAllStringFunc(value, func(candidate string) string {
			address := strings.Trim(candidate, ".")
			if host, _, err := net.SplitHostPort(address); err == nil {
				address = host
			}
			address, _, _ = strings.Cut(address, "%")
			if net.ParseIP(address) != nil {
				return "[REDACTED]"
			}
			return candidate
		})
		value = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, value)
		runes := []rune(value)
		if len(runes) > limit {
			value = string(runes[:limit]) + "…"
		}
		return strings.TrimSpace(value)
	}
	detail.UpstreamCode = sanitize(detail.UpstreamCode, 96)
	detail.Message = sanitize(detail.Message, 512)
	detail.Description = sanitize(detail.Description, 512)
	detail.RequestID = sanitize(detail.RequestID, 128)
	return detail
}
