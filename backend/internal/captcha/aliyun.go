package captcha

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"unicode"
)

const aliyunEndpoint = "https://captcha.alicaptcha.com/validate"

func (s *Service) configureAliyun() {
	config := s.config
	s.status.Code = "CONFIGURATION_MISSING"
	if config.AliyunAppID == "" || config.AliyunAppKey == "" {
		return
	}
	s.status.Code = "CONFIGURATION_INVALID"
	if len(config.AliyunAppID) > 256 || len(config.AliyunAppKey) > 4096 || strings.ContainsFunc(config.AliyunAppID, unicode.IsSpace) || strings.ContainsFunc(config.AliyunAppID, unicode.IsControl) {
		return
	}
	s.public.AppID = config.AliyunAppID
	s.aliyunClient = &http.Client{
		Transport: s.transport,
		Timeout:   Timeout,
		// 保持票据只发送至固定 HTTPS 地址。
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	s.status.Configured = true
	s.status.Code = "READY"
}

func aliyunSignature(key, lotNumber string) string {
	signature := hmac.New(sha256.New, []byte(key))
	_, _ = signature.Write([]byte(lotNumber))
	return hex.EncodeToString(signature.Sum(nil))
}

func (s *Service) verifyAliyun(ctx context.Context, proof *Proof, userIP string) error {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	// AppId 和签名与验证票据一起编码至正文，URL 不携带用户票据。
	form := url.Values{
		"captcha_id":     {s.config.AliyunAppID},
		"lot_number":     {proof.LotNumber},
		"captcha_output": {proof.CaptchaOutput},
		"pass_token":     {proof.PassToken},
		"gen_time":       {proof.GenTime},
		"sign_token":     {aliyunSignature(s.config.AliyunAppKey, proof.LotNumber)},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, aliyunEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return verificationFailure{reason: "UPSTREAM_ERROR"}
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := s.aliyunClient.Do(request)
	if err != nil {
		return verificationFailure{reason: upstreamFailureCode(ctx, err)}
	}
	if response == nil || response.Body == nil {
		return verificationFailure{reason: "INVALID_RESPONSE"}
	}
	defer response.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if readErr != nil || len(raw) > maxResponseBytes {
		code := "INVALID_RESPONSE"
		if readErr != nil && upstreamFailureCode(ctx, readErr) == "TIMEOUT" {
			code = "TIMEOUT"
		}
		return verificationFailure{reason: code, detail: Diagnostic{Code: code, HTTPStatus: failureHTTPStatus(response.StatusCode)}}
	}
	var result aliyunResult
	decodeErr := json.Unmarshal(raw, &result)
	if response.StatusCode != http.StatusOK {
		detail := Diagnostic{Code: "UPSTREAM_HTTP_ERROR", HTTPStatus: response.StatusCode}
		if decodeErr == nil {
			result.addDetails(&detail)
		}
		return verificationFailure{reason: detail.Code, detail: s.safeDiagnostic(detail, proof, userIP)}
	}
	if decodeErr != nil {
		return verificationFailure{reason: "INVALID_RESPONSE"}
	}
	if result.Status == "success" && result.Result == "success" {
		return nil
	}
	detail := Diagnostic{Code: "INVALID_RESPONSE"}
	cause := ErrUnavailable
	if result.Status == "error" {
		detail.Code = "UPSTREAM_ERROR"
	} else if result.Status == "success" && result.Result == "fail" {
		detail.Code = "INVALID_TICKET"
		cause = ErrInvalid
	}
	result.addDetails(&detail)
	return verificationFailure{reason: detail.Code, cause: cause, detail: s.safeDiagnostic(detail, proof, userIP)}
}

// aliyunResult 仅解析可进入诊断的白名单字段，captcha_args 保留在解码边界之外。
type aliyunResult struct {
	Status      string          `json:"status"`
	Result      string          `json:"result"`
	Code        json.RawMessage `json:"code"`
	Reason      string          `json:"reason"`
	Message     string          `json:"msg"`
	Description json.RawMessage `json:"desc"`
	RequestID   string          `json:"request_id"`
}

func (r aliyunResult) addDetails(detail *Diagnostic) {
	detail.UpstreamCode = scalarString(r.Code)
	detail.Message = r.Message
	if detail.Message == "" {
		detail.Message = r.Reason
	}
	detail.RequestID = r.RequestID
	// desc 只保留文档中的 type，避免流水号或用户 IP 嵌入任意对象。
	var description struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(r.Description, &description) == nil {
		detail.Description = description.Type
	} else {
		detail.Description = scalarString(r.Description)
	}
}

func scalarString(raw json.RawMessage) string {
	var value string
	if json.Unmarshal(raw, &value) == nil {
		return value
	}
	var number json.Number
	if json.Unmarshal(raw, &number) == nil {
		return number.String()
	}
	return ""
}

func failureHTTPStatus(status int) int {
	if status != http.StatusOK {
		return status
	}
	return 0
}
