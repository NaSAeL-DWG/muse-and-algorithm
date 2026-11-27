package node

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// 上游临时拒绝凭据后，冷却期间不重复调用，期满重新验证同一凭据。
func TestProviderAuthRecoversAfterCooldown(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"message":"temporarily forbidden"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()
	cfg := ProviderConfig{Provider: "HUAWEI_MAAS", BaseURL: server.URL, APIKeys: []string{"auth-recovery-test"}, Model: "qwen-image", TimeoutMS: 1000, AllowHTTP: true}
	call := func() error {
		_, _, err := providerJSON(context.Background(), cfg, "/images/generations", map[string]string{"prompt": "test"}, true, "auth-recovery", 1024)
		return err
	}
	if err := call(); err == nil {
		t.Fatal("首次鉴权拒绝应返回错误")
	}
	if err := call(); err == nil || calls != 1 {
		t.Fatal("冷却期间应阻止重复调用")
	}
	// 推进认证失败时间，验证同一凭据在默认冷却期满后的恢复路径。
	id := credentialID(cfg.BaseURL, cfg.APIKeys[0])
	formalKeyPool.Lock()
	state := formalKeyPool.Keys[id]
	state.AuthFailedAt = time.Now().Add(-301 * time.Second)
	formalKeyPool.Keys[id] = state
	formalKeyPool.Unlock()
	if err := call(); err != nil {
		t.Fatalf("冷却结束后应重新请求上游：%v", err)
	}
	if calls != 2 {
		t.Fatalf("上游实际调用次数 = %d，期望 2", calls)
	}
}

func TestProviderAuthCooldownChangesApplyToExistingKey(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				w.WriteHeader(status)
			}))
			defer server.Close()
			cfg := ProviderConfig{Provider: "OPENAI", BaseURL: server.URL, APIKeys: []string{"same-key", "another-key"}, Model: "mock-model", TimeoutMS: 1000, AllowHTTP: true}
			_, _, err := providerJSON(context.Background(), cfg, "/images/generations", map[string]string{"prompt": "test"}, true, "mock-task", 1024)
			failure, ok := err.(*providerFailure)
			if !ok || !failure.Retryable || calls != 1 {
				t.Fatalf("认证拒绝应允许下次切换健康Key，本次只请求一次: %v calls=%d", err, calls)
			}
			cfg.APIKeys = cfg.APIKeys[:1]
			if _, err := selectProviderKey(cfg); err == nil {
				t.Fatal("默认冷却期间应隔离原Key")
			}
			id := credentialID(cfg.BaseURL, cfg.APIKeys[0])
			formalKeyPool.Lock()
			state := formalKeyPool.Keys[id]
			failedAt := state.AuthFailedAt
			formalKeyPool.Unlock()
			seconds := 10
			cfg.AuthCooldownSeconds = &seconds
			if _, err := selectProviderKeyAt(cfg, failedAt.Add(9*time.Second)); err == nil {
				t.Fatal("新冷却时长尚未到期")
			}
			if _, err := selectProviderKeyAt(cfg, failedAt.Add(10*time.Second)); err != nil {
				t.Fatalf("缩短冷却应立即生效: %v", err)
			}
			_, _, err = providerJSON(context.Background(), cfg, "/images/generations", map[string]string{"prompt": "test"}, true, "new-mock-task", 1024)
			if err == nil || calls != 2 {
				t.Fatalf("新请求应只调用一次并返回认证错误: %v calls=%d", err, calls)
			}
			seconds = 0
			_, _, err = providerJSON(context.Background(), cfg, "/images/generations", map[string]string{"prompt": "test"}, true, "third-mock-task", 1024)
			failure, ok = err.(*providerFailure)
			if !ok || failure.Retryable || calls != 3 {
				t.Fatalf("关闭冷却应立即试原Key并结束认证失败: %v calls=%d", err, calls)
			}
		})
	}
}

func TestProviderAuthCooldownDisabledPreservesRateLimit(t *testing.T) {
	seconds := 0
	cfg := ProviderConfig{BaseURL: "https://rate-limit-test.example", APIKeys: []string{"key"}, AuthCooldownSeconds: &seconds}
	now := time.Now()
	id := credentialID(cfg.BaseURL, cfg.APIKeys[0])
	formalKeyPool.Lock()
	formalKeyPool.Keys[id] = providerCredential{AuthFailedAt: now, Cooldown: now.Add(time.Minute)}
	formalKeyPool.Unlock()
	if _, err := selectProviderKeyAt(cfg, now); err == nil {
		t.Fatal("关闭认证冷却应保留429限流")
	}
	if _, err := selectProviderKeyAt(cfg, now.Add(time.Minute)); err != nil {
		t.Fatalf("429限流期满后应恢复: %v", err)
	}
}

func TestFormalAuthCooldownDisabledRespectsAttemptBudget(t *testing.T) {
	for _, anotherKey := range []bool{false, true} {
		t.Run(map[bool]string{false: "唯一坏Key", true: "另有健康Key"}[anotherKey], func(t *testing.T) {
			var calls atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Header.Get("Authorization") == "Bearer bad-key" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]string{"b64_json": base64.StdEncoding.EncodeToString(tinyPNG())}}})
			}))
			defer provider.Close()
			service := newTestService(t, posterConfig(t))
			input := formalInput(provider.URL)
			seconds := 0
			input.Generation.AuthCooldownSeconds = &seconds
			input.Generation.APIKeys = []string{"bad-key"}
			input.Generation.MaxRetries = 3
			input.Moderation.Enabled = false
			expectedPhase, expectedCalls := "FAILED", int32(1)
			if anotherKey {
				input.Generation.APIKeys = append(input.Generation.APIKeys, "healthy-key")
				expectedPhase, expectedCalls = "COMPLETED", 2
			}
			service.Start(context.Background())
			requireStatus(t, requestHTTP(service, http.MethodPut, "/internal/v1/jobs/zero-auth-cooldown", input), http.StatusAccepted)
			job := awaitJob(t, service, "zero-auth-cooldown", func(job Job) bool { return job.Phase == expectedPhase })
			if calls.Load() != expectedCalls || !anotherKey && (job.Error == nil || job.Error.Code != "AUTH_FAILED") {
				t.Fatalf("关闭冷却后的跨Key预算行为错误: calls=%d job=%+v", calls.Load(), job)
			}
			if !anotherKey {
				// 原任务保持失败；新任务可立即再次尝试同一Key。
				requireStatus(t, requestHTTP(service, http.MethodPut, "/internal/v1/jobs/new-zero-auth-cooldown", input), http.StatusAccepted)
				awaitJob(t, service, "new-zero-auth-cooldown", func(job Job) bool { return job.Phase == "FAILED" })
				if calls.Load() != 2 {
					t.Fatal("关闭冷却的新任务应只再次尝试一次")
				}
			}
		})
	}
}
