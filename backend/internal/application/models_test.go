package application

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"

	"ai-gallery/backend/internal/ai"
)

func TestDiscoverModelsReusesVersionCredentialsWithoutSaving(t *testing.T) {
	for _, kind := range []string{"GENERATION", "MODERATION"} {
		t.Run(kind, func(t *testing.T) {
			a, _, _ := fullFixture(t)
			a.options.AllowHTTP = true
			auth := make(chan string, 4)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				auth <- r.Header.Get("Authorization")
				if r.URL.Path != "/v1/models" || r.Method != http.MethodGet {
					t.Errorf("发现请求地址: %s %s", r.Method, r.URL.Path)
				}
				_, _ = io.WriteString(w, `{"data":[{"id":"model-a"}]}`)
			}))
			defer server.Close()
			cipher, err := a.encrypt("stored-key")
			if err != nil {
				t.Fatal(err)
			}
			setConfigs(t, a, func(gen *GenerationConfig, mod *ModerationConfig) {
				gen.BaseURL, gen.Model, gen.KeyCipher = server.URL+"/v1", "", cipher
				mod.BaseURL, mod.Model, mod.KeyCipher = server.URL+"/v1", "", cipher
			})
			if _, err := a.DB.Exec(`UPDATE config_versions SET tested='{"generation":true,"text":true}' WHERE kind=?`, kind); err != nil {
				t.Fatal(err)
			}
			before, err := a.ConfigView(context.Background(), kind)
			if err != nil {
				t.Fatal(err)
			}
			var versionCount, actions int
			if err := a.DB.QueryRow(`SELECT count(*) FROM config_versions`).Scan(&versionCount); err != nil {
				t.Fatal(err)
			}
			if err := a.DB.QueryRow(`SELECT count(*) FROM admin_actions`).Scan(&actions); err != nil {
				t.Fatal(err)
			}
			version := before["active"].(map[string]any)["configVersion"].(int64)
			input := ModelDiscoveryInput{BaseURL: server.URL + "/v1/", ExpectedVersion: version}
			items, err := a.DiscoverModels(context.Background(), kind, input)
			if err != nil || !reflect.DeepEqual(items, []ai.Model{{ID: "model-a"}}) || <-auth != "Bearer stored-key" {
				t.Fatalf("复用已存凭据查询失败: %+v %v", items, err)
			}
			input.APIKey = " new-form-key "
			if _, err := a.DiscoverModels(context.Background(), kind, input); err != nil || <-auth != "Bearer new-form-key" {
				t.Fatalf("未使用表单新填密钥: %v", err)
			}
			input.APIKeys = []string{" pool-key ", "pool-key"}
			if _, err := a.DiscoverModels(context.Background(), kind, input); err != nil || <-auth != "Bearer pool-key" {
				t.Fatalf("未使用表单密钥池: %v", err)
			}
			input.APIKey, input.APIKeys, input.ClearAPIKey = "", nil, true
			if _, err := a.DiscoverModels(context.Background(), kind, input); err != nil || <-auth != "" {
				t.Fatalf("显式清空后仍发送凭据: %v", err)
			}
			after, err := a.ConfigView(context.Background(), kind)
			if err != nil || encode(before) != encode(after) {
				t.Fatalf("模型发现改写了配置或测试结果: %v", err)
			}
			var afterVersions, afterActions int
			if err := a.DB.QueryRow(`SELECT count(*) FROM config_versions`).Scan(&afterVersions); err != nil {
				t.Fatal(err)
			}
			if err := a.DB.QueryRow(`SELECT count(*) FROM admin_actions`).Scan(&afterActions); err != nil {
				t.Fatal(err)
			}
			if afterVersions != versionCount || afterActions != actions {
				t.Fatal("模型发现创建了持久化配置变更")
			}
		})
	}
}

func TestDiscoverModelsDraftVersionAndAddressCredentialIsolation(t *testing.T) {
	for _, kind := range []string{"GENERATION", "MODERATION"} {
		t.Run(kind, func(t *testing.T) {
			a, _, _ := fullFixture(t)
			a.options.AllowHTTP = true
			auth := make(chan string, 4)
			var originalCalls, changedCalls atomic.Int32
			original := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				originalCalls.Add(1)
				auth <- r.Header.Get("Authorization")
				_, _ = io.WriteString(w, `{"data":[{"id":"draft-model"}]}`)
			}))
			defer original.Close()
			changed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				changedCalls.Add(1)
				auth <- r.Header.Get("Authorization")
				_, _ = io.WriteString(w, `{"data":[{"id":"new-provider-model"}]}`)
			}))
			defer changed.Close()
			before, err := a.ConfigView(context.Background(), kind)
			if err != nil {
				t.Fatal(err)
			}
			activeVersion := before["active"].(map[string]any)["configVersion"].(int64)
			fields := map[string]json.RawMessage{
				"expectedVersion": json.RawMessage(encode(activeVersion)),
				"baseUrl":         json.RawMessage(encode(original.URL)),
				"apiKeys":         json.RawMessage(`["draft-secret"]`),
			}
			if kind == "GENERATION" {
				fields["source"] = json.RawMessage(`"FALLBACK"`)
			}
			draftVersion, err := a.SaveConfig(context.Background(), kind, fields, "admin")
			if err != nil {
				t.Fatal(err)
			}
			input := ModelDiscoveryInput{BaseURL: original.URL, ExpectedVersion: activeVersion}
			_, err = a.DiscoverModels(context.Background(), kind, input)
			requireAPI(t, err, "VERSION_CONFLICT")
			if originalCalls.Load() != 0 {
				t.Fatal("旧表单取得了新版本凭据并调用供应商")
			}
			input.ExpectedVersion = draftVersion
			if _, err := a.DiscoverModels(context.Background(), kind, input); err != nil || <-auth != "Bearer draft-secret" {
				t.Fatalf("草稿凭据复用失败: %v", err)
			}
			input.BaseURL = changed.URL
			_, err = a.DiscoverModels(context.Background(), kind, input)
			requireAPI(t, err, "MODEL_CREDENTIALS_REQUIRED")
			input.APIKey = " "
			_, err = a.DiscoverModels(context.Background(), kind, input)
			requireAPI(t, err, "MODEL_CREDENTIALS_REQUIRED")
			if changedCalls.Load() != 0 {
				t.Fatal("已存凭据被发送到了新API地址")
			}
			input.APIKey = "new-provider-secret"
			if _, err := a.DiscoverModels(context.Background(), kind, input); err != nil || <-auth != "Bearer new-provider-secret" {
				t.Fatalf("新地址未使用显式密钥: %v", err)
			}
			input.APIKey, input.ClearAPIKey = "", true
			if _, err := a.DiscoverModels(context.Background(), kind, input); err != nil || <-auth != "" {
				t.Fatalf("新地址匿名请求失败: %v", err)
			}
		})
	}
}

func TestDiscoverModelsValidatesFormAndNormalizesProviderErrors(t *testing.T) {
	a, _, _ := fullFixture(t)
	view, err := a.ConfigView(context.Background(), "GENERATION")
	if err != nil {
		t.Fatal(err)
	}
	version := view["active"].(map[string]any)["configVersion"].(int64)
	for _, input := range []ModelDiscoveryInput{
		{BaseURL: "https://api.invalid", ExpectedVersion: 0},
		{BaseURL: "https://api.invalid", ExpectedVersion: version, APIKeys: []string{}},
		{BaseURL: "https://api.invalid", ExpectedVersion: version, APIKeys: []string{""}},
		{BaseURL: "https://api.invalid", ExpectedVersion: version, APIKey: "bad\nkey"},
	} {
		_, err := a.DiscoverModels(context.Background(), "GENERATION", input)
		requireAPI(t, err, "INVALID_CONFIG")
	}
	_, err = a.DiscoverModels(context.Background(), "GENERATION", ModelDiscoveryInput{BaseURL: "http://api.invalid", ExpectedVersion: version})
	requireAPI(t, err, "INVALID_URL")
	for _, code := range []string{"AUTH_FAILED", "MODELS_NOT_SUPPORTED", "EMPTY_MODELS", "INVALID_RESPONSE", "TIMEOUT", "NETWORK_ERROR", "RATE_LIMITED"} {
		err := modelDiscoveryProblem(&ai.CallError{Code: code, Detail: "sensitive-provider-message"})
		requireAPI(t, err, code)
		if err.Error() == "sensitive-provider-message" {
			t.Fatal("公开错误包含供应商原始响应")
		}
	}
}
