package captcha

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestAliyunDiagnosticsWhitelistRedactionAndBounds(t *testing.T) {
	config := testAliyunConfig()
	config.AliyunAppKey = "private+aliyun/key&secret"
	proof := testAliyunProof()
	private := []string{config.AliyunAppKey, proof.LotNumber, proof.CaptchaOutput, proof.PassToken, proof.GenTime, "203.0.113.8", "198.51.100.9", "2001:db8::5", aliyunSignature(config.AliyunAppKey, proof.LotNumber)}
	message := "illegal gen_time " + strings.Join(private, " ") + " " + url.QueryEscape(config.AliyunAppKey) + " " + url.QueryEscape(proof.CaptchaOutput) + "\n" + strings.Repeat("诊断", 1000)
	body, err := json.Marshal(map[string]any{
		"status": "error", "code": "-50005", "msg": message,
		"desc":         map[string]any{"type": message, "unapproved": "unapproved-secret"},
		"request_id":   "upstream-request-123",
		"captcha_args": map[string]any{"user_ip": "192.0.2.25", "lot_number": "unapproved-lot"},
		"other":        "unapproved-other",
	})
	if err != nil {
		t.Fatal(err)
	}
	service := New(config, roundTripFunc(func(*http.Request) (*http.Response, error) { return jsonResponse(string(body)), nil }))
	verifyErr := service.Verify(context.Background(), proof, "203.0.113.8")
	if !errors.Is(verifyErr, ErrUnavailable) {
		t.Fatalf("预期上游错误: %v", verifyErr)
	}
	detail := DiagnosticDetails(verifyErr)
	if detail.Code != "UPSTREAM_ERROR" || detail.UpstreamCode != "-50005" || detail.RequestID != "upstream-request-123" || !strings.Contains(detail.Message, "illegal gen_time") {
		t.Fatalf("安全诊断缺少上下文: %+v", detail)
	}
	serialized, _ := json.Marshal(detail)
	for _, secret := range append(private, "unapproved-secret", "192.0.2.25", "unapproved-lot", "unapproved-other") {
		if strings.Contains(string(serialized), secret) || strings.Contains(string(serialized), url.QueryEscape(secret)) {
			t.Fatalf("诊断泄漏敏感字段: %q", secret)
		}
	}
	if len([]rune(detail.Message)) > 513 || len([]rune(detail.Description)) > 513 || strings.Contains(detail.Message, "\n") {
		t.Fatal("诊断长度或控制字符未约束")
	}
	if verifyErr.Error() != ErrUnavailable.Error() {
		t.Fatal("公开错误包含供应商详情")
	}
}

func TestTencentSafeStructuredErrorAndRejectedTicketDetails(t *testing.T) {
	config := testConfig()
	proof := &Proof{Ticket: "private-tencent-ticket", Randstr: "private-tencent-random"}
	for _, tt := range []struct {
		name, code string
		body       map[string]any
		want       error
	}{
		{"upstream-auth", "AUTH_FAILURE", map[string]any{"Error": map[string]string{"Code": "AuthFailure.SignatureFailure", "Message": "signature failed " + config.SecretKey + " " + config.AppSecretKey + " " + config.SecretID + " " + proof.Ticket + " 203.0.113.8"}, "RequestId": "safe-request-id"}, ErrUnavailable},
		{"rejected", "INVALID_TICKET", map[string]any{"CaptchaCode": 9, "CaptchaMsg": "ticket reused " + proof.Ticket + " " + proof.Randstr, "RequestId": "safe-request-id"}, ErrInvalid},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body, err := json.Marshal(map[string]any{"Response": tt.body})
			if err != nil {
				t.Fatal(err)
			}
			service := New(config, roundTripFunc(func(*http.Request) (*http.Response, error) { return jsonResponse(string(body)), nil }))
			verifyErr := service.Verify(context.Background(), proof, "203.0.113.8")
			detail := DiagnosticDetails(verifyErr)
			if !errors.Is(verifyErr, tt.want) || detail.Code != tt.code || detail.RequestID != "safe-request-id" || detail.Message == "" || detail.UpstreamCode == "" {
				t.Fatalf("腾讯结构化诊断: %+v, %v", detail, verifyErr)
			}
			serialized, _ := json.Marshal(detail)
			for _, secret := range []string{config.SecretKey, config.AppSecretKey, config.SecretID, proof.Ticket, proof.Randstr, "203.0.113.8"} {
				if strings.Contains(string(serialized), secret) {
					t.Fatalf("腾讯诊断泄漏: %q", secret)
				}
			}
		})
	}
	service := New(config, roundTripFunc(func(*http.Request) (*http.Response, error) {
		return jsonResponse("invalid-json private-raw-response"), nil
	}))
	detail := DiagnosticDetails(service.Verify(context.Background(), proof, "203.0.113.8"))
	if detail.Message != "" || detail.Description != "" {
		t.Fatal("SDK 解析错误中的原始响应被保留")
	}
}

func TestDiagnosticSensitiveAssignmentsAndTransportReuse(t *testing.T) {
	service := New(testAliyunConfig())
	detail := service.safeDiagnostic(Diagnostic{Message: `ticket=other-ticket randstr="other-random" user_ip=198.51.100.4 pass_token='other-pass' secretKey=other-secret signature=private-signature unrelated address 192.0.2.4:443 198.51.100.12. [2001:db8::6]`}, nil, "")
	for _, secret := range []string{"other-ticket", "other-random", "198.51.100.4", "other-pass", "other-secret", "private-signature", "192.0.2.4", "198.51.100.12", "2001:db8::6"} {
		if strings.Contains(detail.Message, secret) {
			t.Fatalf("敏感字段未脱敏: %s", detail.Message)
		}
	}
	calls := 0
	service = New(testConfig(), roundTripFunc(func(request *http.Request) (*http.Response, error) {
		calls++
		if request.URL.Host != "captcha.alicaptcha.com" {
			t.Fatalf("切换未选择阿里: %s", request.URL)
		}
		return jsonResponse(`{"status":"success","result":"success"}`), nil
	}))
	if err := service.WithConfig(testAliyunConfig()).Verify(context.Background(), testAliyunProof(), "203.0.113.8"); err != nil || calls != 1 {
		t.Fatalf("配置切换未复用传输: %v, %d", err, calls)
	}
}

func TestTencentHTTPFailureKeepsOnlySafeStructuredDetails(t *testing.T) {
	config := testConfig()
	proof := &Proof{Ticket: "private-http-ticket", Randstr: "private-http-random"}
	body, err := json.Marshal(map[string]any{"Response": map[string]any{
		"Error":     map[string]string{"Code": "AuthFailure.SecretIdNotFound", "Message": "credential error " + config.SecretID + " " + config.SecretKey + " " + proof.Ticket + " 203.0.113.8"},
		"RequestId": "safe-http-request", "Other": "unapproved-response-field",
	}})
	if err != nil {
		t.Fatal(err)
	}
	service := New(config, roundTripFunc(func(*http.Request) (*http.Response, error) {
		response := jsonResponse(string(body))
		response.StatusCode = http.StatusForbidden
		return response, nil
	}))
	verifyErr := service.Verify(context.Background(), proof, "203.0.113.8")
	detail := DiagnosticDetails(verifyErr)
	if !errors.Is(verifyErr, ErrUnavailable) || detail.Code != "UPSTREAM_HTTP_ERROR" || detail.HTTPStatus != 403 || detail.UpstreamCode != "AuthFailure.SecretIdNotFound" || detail.RequestID != "safe-http-request" {
		t.Fatalf("HTTP 错误诊断: %+v", detail)
	}
	raw, _ := json.Marshal(detail)
	for _, secret := range []string{config.SecretID, config.SecretKey, proof.Ticket, "203.0.113.8", "unapproved-response-field"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("HTTP 诊断含敏感值: %q", secret)
		}
	}
}
