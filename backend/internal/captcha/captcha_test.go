package captcha

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func testConfig() Config {
	return Config{Enabled: true, AppID: "1000000000", AppSecretKey: "test-app-secret", SecretID: "test-cloud-id", SecretKey: "test-cloud-secret"}
}

func jsonResponse(body string) *http.Response {
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func TestVerifySendsSignedPOSTAndAcceptsOnlyExplicitSuccess(t *testing.T) {
	tests := []struct {
		name string
		body string
		want error
	}{
		{"success", `{"Response":{"CaptchaCode":1,"EvilLevel":0}}`, nil},
		{"interactive-success", `{"Response":{"CaptchaCode":1}}`, nil},
		{"fake", `{"Response":{"CaptchaCode":15}}`, ErrInvalid},
		{"expired", `{"Response":{"CaptchaCode":8}}`, ErrInvalid},
		{"reused", `{"Response":{"CaptchaCode":9}}`, ErrInvalid},
		{"risk", `{"Response":{"CaptchaCode":1,"EvilLevel":100}}`, ErrInvalid},
		{"fallback", `{"Response":{"CaptchaCode":21}}`, ErrInvalid},
		{"zero", `{"Response":{"CaptchaCode":0}}`, ErrInvalid},
		{"missing-code", `{"Response":{}}`, ErrUnavailable},
		{"missing-response", `{}`, ErrUnavailable},
		{"malformed", `invalid-json`, ErrUnavailable},
		{"extra-json", `{"Response":{"CaptchaCode":1}}{}`, ErrUnavailable},
		{"authentication", `{"Response":{"Error":{"Code":"AuthFailure.SignatureFailure","Message":"sensitive-upstream-message"}}}`, ErrUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls int
			service := New(testConfig(), roundTripFunc(func(request *http.Request) (*http.Response, error) {
				calls++
				if request.Method != "POST" || request.URL.String() != "https://captcha.tencentcloudapi.com/" || request.URL.RawQuery != "" {
					t.Fatalf("票据发送位置不正确: %s %s", request.Method, request.URL)
				}
				if !strings.HasPrefix(request.Header.Get("Authorization"), "TC3-HMAC-SHA256 ") || request.Header.Get("X-TC-Action") != "DescribeCaptchaResult" {
					t.Fatal("缺少腾讯云 TC3 签名或接口名称")
				}
				var body map[string]any
				if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				if body["Ticket"] != "test-ticket" || body["Randstr"] != "test-random" || body["CaptchaAppId"] != float64(1000000000) || body["CaptchaType"] != float64(9) || body["AppSecretKey"] != "test-app-secret" || body["UserIp"] != "203.0.113.8" {
					t.Fatal("SDK 正文参数不完整")
				}
				return jsonResponse(tt.body), nil
			}))
			err := service.Verify(context.Background(), &Proof{Ticket: "test-ticket", Randstr: "test-random"}, "203.0.113.8")
			if !errors.Is(err, tt.want) || calls != 1 {
				t.Fatalf("验证结果: %v, 请求数: %d", err, calls)
			}
			if err != nil && strings.Contains(err.Error(), "sensitive") {
				t.Fatal("错误暴露供应商原始内容")
			}
			if tt.name == "authentication" && DiagnosticCode(err) != "AUTH_FAILURE" {
				t.Fatalf("认证诊断: %s", DiagnosticCode(err))
			}
		})
	}
}

func TestMissingFallbackAndMalformedProofNeverReachTencent(t *testing.T) {
	var calls atomic.Int32
	service := New(testConfig(), roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return jsonResponse(`{"Response":{"CaptchaCode":1}}`), nil
	}))
	for _, proof := range []*Proof{nil, {}, {Ticket: "ticket"}, {Randstr: "rand"}} {
		if err := service.Verify(context.Background(), proof, "203.0.113.8"); !errors.Is(err, ErrRequired) {
			t.Fatalf("缺失票据: %v", err)
		}
	}
	for _, ticket := range []string{"trerror_test", " TRERROR_test", strings.Repeat("t", 4097)} {
		if err := service.Verify(context.Background(), &Proof{Ticket: ticket, Randstr: "rand"}, "203.0.113.8"); !errors.Is(err, ErrInvalid) {
			t.Fatalf("异常票据: %v", err)
		}
	}
	if err := service.Verify(context.Background(), &Proof{Ticket: "ticket", Randstr: "rand"}, "forged-ip"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("非法IP: %v", err)
	}
	if calls.Load() != 0 {
		t.Fatal("异常本地输入仍调用腾讯云")
	}
}

func TestConfigurationProjectionAndFailClosed(t *testing.T) {
	config := testConfig()
	config.SecretKey = ""
	service := New(config)
	if !service.PublicConfig().Enabled || service.Status().Configured || service.Status().Code != "CONFIGURATION_MISSING" {
		t.Fatal("缺少云 API 凭据时验证码保护失效")
	}
	if err := service.Verify(context.Background(), nil, "203.0.113.8"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("缺失配置: %v", err)
	}
	raw, _ := json.Marshal(service.PublicConfig())
	if string(raw) != `{"enabled":true,"provider":"TENCENT","configVersion":0,"appId":"1000000000"}` {
		t.Fatalf("公开字段不符合契约: %s", raw)
	}
	config = testConfig()
	config.AppID = "invalid"
	if s := New(config); s.Status().Code != "CONFIGURATION_INVALID" || s.PublicConfig().AppID != "" {
		t.Fatal("非法应用编号被视为可用")
	}
	if err := New(Config{}).Verify(context.Background(), nil, ""); err != nil {
		t.Fatal("未启用时改变原受理行为")
	}
	var disabled *Service
	if disabled.Status().Code != "DISABLED" || disabled.PublicConfig().Enabled || disabled.Verify(context.Background(), nil, "") != nil {
		t.Fatal("未配置服务兼容行为失败")
	}
}

func TestTimeoutRedirectOversizeAndNetworkErrorsFailClosed(t *testing.T) {
	tests := []struct {
		name      string
		transport roundTripFunc
	}{
		{"network", func(*http.Request) (*http.Response, error) { return nil, errors.New("secret-network-message") }},
		{"redirect", func(*http.Request) (*http.Response, error) {
			response := jsonResponse("")
			response.StatusCode = 307
			response.Header.Set("Location", "https://external.invalid/leak")
			return response, nil
		}},
		{"oversize", func(*http.Request) (*http.Response, error) {
			return jsonResponse(strings.Repeat(" ", maxResponseBytes+1)), nil
		}},
		{"timeout", func(request *http.Request) (*http.Response, error) {
			<-request.Context().Done()
			return nil, request.Context().Err()
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			if tt.name == "timeout" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 15*time.Millisecond)
				defer cancel()
			}
			var calls int
			service := New(testConfig(), roundTripFunc(func(request *http.Request) (*http.Response, error) {
				calls++
				deadline, ok := request.Context().Deadline()
				if !ok || time.Until(deadline) > Timeout {
					t.Fatal("调用缺少5秒总时限")
				}
				return tt.transport(request)
			}))
			err := service.Verify(ctx, &Proof{Ticket: "ticket", Randstr: "rand"}, "203.0.113.8")
			if !errors.Is(err, ErrUnavailable) || calls != 1 {
				t.Fatalf("失败保护与禁重试: %v %d", err, calls)
			}
			if tt.name == "timeout" && DiagnosticCode(err) != "TIMEOUT" {
				t.Fatalf("超时诊断: %s", DiagnosticCode(err))
			}
		})
	}
}
