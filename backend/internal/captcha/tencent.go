package captcha

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"time"

	tencentcaptcha "github.com/tencentcloud/tencentcloud-sdk-go/tencentcloud/captcha/v20190722"
	"github.com/tencentcloud/tencentcloud-sdk-go/tencentcloud/common"
	"github.com/tencentcloud/tencentcloud-sdk-go/tencentcloud/common/profile"
)

func (s *Service) configureTencent() {
	config := s.config
	appID, err := strconv.ParseUint(config.AppID, 10, 64)
	if err == nil && appID > 0 {
		s.public.AppID = config.AppID
	}
	s.status.Code = "CONFIGURATION_MISSING"
	if config.AppID == "" || config.AppSecretKey == "" || config.SecretID == "" || config.SecretKey == "" {
		return
	}
	s.status.Code = "CONFIGURATION_INVALID"
	if err != nil || appID == 0 {
		return
	}
	clientProfile := profile.NewClientProfile()
	clientProfile.HttpProfile.Endpoint = "captcha.tencentcloudapi.com"
	clientProfile.HttpProfile.ReqMethod = http.MethodPost
	clientProfile.HttpProfile.Scheme = "HTTPS"
	clientProfile.HttpProfile.ReqTimeout = int(Timeout / time.Second)
	clientProfile.DisableRegionBreaker = true
	clientProfile.NetworkFailureMaxRetries = 0
	clientProfile.RateLimitExceededMaxRetries = 0
	client, err := tencentcaptcha.NewClient(common.NewCredential(config.SecretID, config.SecretKey), "", clientProfile)
	if err != nil {
		return
	}
	client.WithHttpTransport(restrictedTransport{next: s.transport})
	// SDK 原始错误与请求内容包含敏感数据，禁止其内部日志输出。
	client.WithLogger(log.New(io.Discard, "", 0))
	s.client = client
	s.appID = appID
	s.appSecretKey = config.AppSecretKey
	s.status.Configured = true
	s.status.Code = "READY"
}

func (s *Service) verifyTencent(ctx context.Context, proof *Proof, userIP string) error {
	if net.ParseIP(userIP) == nil {
		return ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	request := tencentcaptcha.NewDescribeCaptchaResultRequest()
	request.CaptchaType = common.Uint64Ptr(9)
	request.CaptchaAppId = common.Uint64Ptr(s.appID)
	request.AppSecretKey = common.StringPtr(s.appSecretKey)
	request.Ticket = common.StringPtr(proof.Ticket)
	request.Randstr = common.StringPtr(proof.Randstr)
	request.UserIp = common.StringPtr(userIP)
	response, err := s.client.DescribeCaptchaResultWithContext(ctx, request)
	if err != nil {
		return s.tencentFailure(ctx, err, proof, userIP)
	}
	if response == nil || response.Response == nil || response.Response.CaptchaCode == nil {
		return verificationFailure{reason: "INVALID_RESPONSE"}
	}
	result := response.Response
	if *result.CaptchaCode != 1 || (result.EvilLevel != nil && *result.EvilLevel == 100) {
		detail := Diagnostic{Code: "INVALID_TICKET", UpstreamCode: strconv.FormatInt(*result.CaptchaCode, 10)}
		if result.CaptchaMsg != nil {
			detail.Message = *result.CaptchaMsg
		}
		if result.RequestId != nil {
			detail.RequestID = *result.RequestId
		}
		return verificationFailure{reason: detail.Code, cause: ErrInvalid, detail: s.safeDiagnostic(detail, proof, userIP)}
	}
	return nil
}

type restrictedTransport struct {
	next http.RoundTripper
}

func (t restrictedTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	// 票据与应用密钥只出现在固定 HTTPS 端点的 POST 正文中。
	if request.Method != http.MethodPost || request.URL.Scheme != "https" || request.URL.Host != "captcha.tencentcloudapi.com" || request.URL.Path != "/" || request.URL.RawQuery != "" {
		return nil, ErrUnavailable
	}
	response, err := t.next.RoundTrip(request)
	if err != nil {
		return nil, ErrUnavailable
	}
	if response == nil || response.Body == nil {
		return nil, ErrUnavailable
	}
	defer response.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	// 在 HTTP 客户端处理重定向前拒绝所有非成功响应。
	if response.StatusCode != http.StatusOK {
		detail := Diagnostic{Code: "UPSTREAM_HTTP_ERROR", HTTPStatus: response.StatusCode}
		if readErr == nil && len(raw) <= maxResponseBytes {
			var result struct {
				Response struct {
					Error struct {
						Code    string
						Message string
					}
					RequestID string `json:"RequestId"`
				}
			}
			if json.Unmarshal(raw, &result) == nil {
				detail.UpstreamCode = result.Response.Error.Code
				detail.Message = result.Response.Error.Message
				detail.RequestID = result.Response.RequestID
			}
		}
		return nil, verificationFailure{reason: detail.Code, detail: detail}
	}
	if readErr != nil || len(raw) > maxResponseBytes {
		return nil, verificationFailure{reason: "INVALID_RESPONSE"}
	}
	response.Body = io.NopCloser(bytes.NewReader(raw))
	return response, nil
}
