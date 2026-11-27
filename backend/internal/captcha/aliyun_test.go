package captcha

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func testAliyunConfig() Config {
	return Config{Enabled: true, Provider: ProviderAliyunPNVS, ConfigVersion: 7, AliyunAppID: "test-aliyun-app", AliyunAppKey: "Jefe"}
}

func testAliyunProof() *Proof {
	return &Proof{Provider: ProviderAliyunPNVS, ConfigVersion: 7, LotNumber: "what do ya want for nothing?", CaptchaOutput: "output+with/slash&equals=你好", PassToken: "private-pass-token", GenTime: "1793424000"}
}

func TestAliyunSignedFormAndExplicitSuccess(t *testing.T) {
	tests := []struct {
		name, body, code string
		want             error
	}{
		{"verified", `{"status":"success","result":"success"}`, "VERIFIED", nil},
		{"rejected", `{"status":"success","result":"fail","reason":"pass_token expire"}`, "INVALID_TICKET", ErrInvalid},
		{"status-error", `{"status":"error","result":"success","code":"-50005","msg":"illegal gen_time","desc":{"type":"defined error"}}`, "UPSTREAM_ERROR", ErrUnavailable},
		{"missing-status", `{"result":"success"}`, "INVALID_RESPONSE", ErrUnavailable},
		{"missing-result", `{"status":"success"}`, "INVALID_RESPONSE", ErrUnavailable},
		{"unknown-result", `{"status":"success","result":"unknown"}`, "INVALID_RESPONSE", ErrUnavailable},
		{"missing-body", `{}`, "INVALID_RESPONSE", ErrUnavailable},
		{"malformed", `not-json`, "INVALID_RESPONSE", ErrUnavailable},
		{"extra-json", `{"status":"success","result":"success"}{}`, "INVALID_RESPONSE", ErrUnavailable},
		{"wrong-type", `{"status":"success","result":true}`, "INVALID_RESPONSE", ErrUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			service := New(testAliyunConfig(), roundTripFunc(func(request *http.Request) (*http.Response, error) {
				calls++
				if request.Method != http.MethodPost || request.URL.String() != aliyunEndpoint || request.URL.RawQuery != "" {
					t.Fatalf("二次验证端点: %s %s", request.Method, request.URL)
				}
				if request.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
					t.Fatalf("表单编码: %s", request.Header.Get("Content-Type"))
				}
				raw, err := io.ReadAll(request.Body)
				if err != nil {
					t.Fatal(err)
				}
				form, err := url.ParseQuery(string(raw))
				if err != nil {
					t.Fatal(err)
				}
				proof := testAliyunProof()
				// RFC 4231 的 HMAC-SHA256 测试向量，校验签名消息与密钥顺序。
				if len(form) != 6 || form.Get("captcha_id") != "test-aliyun-app" || form.Get("lot_number") != proof.LotNumber || form.Get("captcha_output") != proof.CaptchaOutput || form.Get("pass_token") != proof.PassToken || form.Get("gen_time") != proof.GenTime || form.Get("sign_token") != "5bdcc146bf60754e6a042426089575c75a003f089d2739839dec58b964ec3843" {
					t.Fatal("阿里认证表单参数或签名错误")
				}
				return jsonResponse(tt.body), nil
			}))
			err := service.Verify(context.Background(), testAliyunProof(), "203.0.113.8")
			if !errors.Is(err, tt.want) || DiagnosticCode(err) != tt.code || calls != 1 {
				t.Fatalf("验证结果: %v, 诊断: %s, 请求数: %d", err, DiagnosticCode(err), calls)
			}
		})
	}
}

func TestAliyunResponseBoundsTimeoutAndRedirect(t *testing.T) {
	tests := []struct {
		name, code string
		transport  roundTripFunc
		status     int
	}{
		{"network", "UPSTREAM_ERROR", func(*http.Request) (*http.Response, error) { return nil, errors.New("private-network-error") }, 0},
		{"oversize", "INVALID_RESPONSE", func(*http.Request) (*http.Response, error) {
			return jsonResponse(strings.Repeat(" ", maxResponseBytes+1)), nil
		}, 0},
		{"redirect", "UPSTREAM_HTTP_ERROR", func(*http.Request) (*http.Response, error) {
			response := jsonResponse(`{"msg":"upstream moved"}`)
			response.StatusCode = 307
			response.Header.Set("Location", "https://external.invalid/leak")
			return response, nil
		}, 307},
		{"http-error", "UPSTREAM_HTTP_ERROR", func(*http.Request) (*http.Response, error) {
			response := jsonResponse(`{"status":"error","code":"-50000","msg":"runtime error"}`)
			response.StatusCode = 503
			return response, nil
		}, 503},
		{"timeout", "TIMEOUT", func(request *http.Request) (*http.Response, error) {
			<-request.Context().Done()
			return nil, request.Context().Err()
		}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
			defer cancel()
			calls := 0
			service := New(testAliyunConfig(), roundTripFunc(func(request *http.Request) (*http.Response, error) {
				calls++
				deadline, ok := request.Context().Deadline()
				if !ok || time.Until(deadline) > Timeout {
					t.Fatal("二次验证缺少总时限")
				}
				return tt.transport(request)
			}))
			err := service.Verify(ctx, testAliyunProof(), "203.0.113.8")
			if !errors.Is(err, ErrUnavailable) || DiagnosticCode(err) != tt.code || DiagnosticDetails(err).HTTPStatus != tt.status || calls != 1 {
				t.Fatalf("故障保护: %v, 诊断: %+v, 请求数: %d", err, DiagnosticDetails(err), calls)
			}
			if strings.Contains(err.Error(), "private") {
				t.Fatal("公开错误包含上游内容")
			}
		})
	}
}

func TestValidateProofVersionAndLegacyCompatibility(t *testing.T) {
	calls := 0
	service := New(testAliyunConfig(), roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return jsonResponse(`{"status":"success","result":"success"}`), nil
	}))
	for _, mutate := range []func(*Proof){
		func(p *Proof) { p.Provider = ProviderTencent },
		func(p *Proof) { p.ConfigVersion-- },
		func(p *Proof) { p.Provider = ""; p.ConfigVersion = 0 },
	} {
		proof := testAliyunProof()
		mutate(proof)
		if err := service.Verify(context.Background(), proof, "203.0.113.8"); !errors.Is(err, ErrConfigChanged) {
			t.Fatalf("版本保护: %v", err)
		}
	}
	if err := service.Verify(context.Background(), nil, "203.0.113.8"); !errors.Is(err, ErrRequired) {
		t.Fatalf("缺少凭证: %v", err)
	}
	for _, mutate := range []func(*Proof){
		func(p *Proof) { p.LotNumber = "" }, func(p *Proof) { p.CaptchaOutput = "" },
		func(p *Proof) { p.PassToken = "" }, func(p *Proof) { p.GenTime = "" },
	} {
		proof := testAliyunProof()
		mutate(proof)
		if err := service.ValidateProof(proof); !errors.Is(err, ErrRequired) {
			t.Fatalf("票据完整性: %v", err)
		}
	}
	for _, mutate := range []func(*Proof){
		func(p *Proof) { p.LotNumber = strings.Repeat("l", 1025) },
		func(p *Proof) { p.CaptchaOutput = strings.Repeat("o", 16385) },
		func(p *Proof) { p.PassToken = strings.Repeat("p", 4097) },
		func(p *Proof) { p.GenTime = strings.Repeat("g", 129) },
	} {
		proof := testAliyunProof()
		mutate(proof)
		if err := service.Verify(context.Background(), proof, "203.0.113.8"); !errors.Is(err, ErrInvalid) {
			t.Fatalf("票据长度: %v", err)
		}
	}
	if calls != 0 {
		t.Fatal("本地拦截仍请求供应商")
	}
	legacy := New(testConfig())
	if err := legacy.ValidateProof(&Proof{Ticket: "ticket", Randstr: "rand"}); err != nil {
		t.Fatalf("环境腾讯旧协议: %v", err)
	}
	config := legacy.Config()
	config.ConfigVersion = 1
	if err := legacy.WithConfig(config).ValidateProof(&Proof{Ticket: "ticket", Randstr: "rand"}); !errors.Is(err, ErrConfigChanged) {
		t.Fatalf("已保存配置接受无版本旧凭证: %v", err)
	}
}

func TestProviderConfigEnvironmentAndImmutableCopies(t *testing.T) {
	for key, value := range map[string]string{
		"GALLERY_CAPTCHA_ENABLED": "true", "GALLERY_CAPTCHA_PROVIDER": ProviderAliyunPNVS,
		"GALLERY_CAPTCHA_APP_ID": "1000000000", "GALLERY_CAPTCHA_APP_SECRET_KEY": "test-tencent-app-secret",
		"GALLERY_CAPTCHA_SECRET_ID": "test-cloud-id", "GALLERY_CAPTCHA_SECRET_KEY": "test-cloud-secret",
		"GALLERY_CAPTCHA_ALIYUN_APP_ID": "test-aliyun-app", "GALLERY_CAPTCHA_ALIYUN_APP_KEY": "test-aliyun-key",
	} {
		t.Setenv(key, value)
	}
	service := FromEnv()
	if !service.Status().Configured || service.PublicConfig().AppID != "test-aliyun-app" {
		t.Fatalf("阿里环境配置: %+v", service.Status())
	}
	config := service.Config()
	if config.AppSecretKey != "test-tencent-app-secret" || config.AliyunAppKey != "test-aliyun-key" {
		t.Fatal("切换前丢失另一家凭据")
	}
	config.Provider = ProviderTencent
	if next := service.WithConfig(config); !next.Status().Configured || next.PublicConfig().AppID != "1000000000" || service.Config().Provider != ProviderAliyunPNVS {
		t.Fatal("供应商切换未保留独立快照")
	}
	public, _ := json.Marshal(service.PublicConfig())
	status, _ := json.Marshal(service.Status())
	if strings.Contains(string(public)+string(status), "secret") || strings.Contains(string(public)+string(status), "key") {
		t.Fatal("公开投影含私密凭据")
	}
	t.Setenv("GALLERY_CAPTCHA_PROVIDER", "")
	if legacy := FromEnv(); legacy.Config().Provider != ProviderTencent || !legacy.Status().Configured {
		t.Fatal("未指定供应商时腾讯兼容失败")
	}
	t.Setenv("GALLERY_CAPTCHA_PROVIDER", "UNKNOWN")
	if unknown := FromEnv(); unknown.Status().Code != "CONFIGURATION_INVALID" || !errors.Is(unknown.Verify(context.Background(), nil, ""), ErrUnavailable) {
		t.Fatal("未知供应商保护失效")
	}
	t.Setenv("GALLERY_CAPTCHA_PROVIDER", ProviderAliyunPNVS)
	t.Setenv("GALLERY_CAPTCHA_ALIYUN_APP_KEY", "")
	if missing := FromEnv(); missing.Status().Code != "CONFIGURATION_MISSING" || !missing.PublicConfig().Enabled {
		t.Fatal("阿里缺密钥时保护失效")
	}
}

type contextResponseBody struct{ ctx context.Context }

func (b contextResponseBody) Read([]byte) (int, error) {
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (b contextResponseBody) Close() error { return nil }

func TestBothProvidersBoundBodyReadByRequestDeadline(t *testing.T) {
	for _, config := range []Config{testConfig(), testAliyunConfig()} {
		t.Run(config.Provider, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
			defer cancel()
			service := New(config, roundTripFunc(func(request *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: contextResponseBody{ctx: request.Context()}}, nil
			}))
			proof := testAliyunProof()
			if config.Provider == "" {
				proof = &Proof{Ticket: "ticket", Randstr: "random"}
			}
			err := service.Verify(ctx, proof, "203.0.113.8")
			if !errors.Is(err, ErrUnavailable) || DiagnosticCode(err) != "TIMEOUT" {
				t.Fatalf("响应正文超时分类: %v, %s", err, DiagnosticCode(err))
			}
		})
	}
}
