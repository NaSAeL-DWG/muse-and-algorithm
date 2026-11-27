package ai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newTestPool() *credentialPool {
	return &credentialPool{providers: map[string]*providerCredentials{}}
}

func TestCredentialRoundRobinAndHashedState(t *testing.T) {
	pool := newTestPool()
	cfg := Config{BaseURL: "https://provider.example/v1", APIKeys: []string{" key-a ", "key-b", "key-a"}}
	for _, expected := range []string{"key-a", "key-b", "key-a", "key-b"} {
		key, _, err := pool.selectKey(cfg, time.Now())
		if err != nil || key != expected {
			t.Fatalf("轮询选择: got=%q err=%v", key, err)
		}
	}
	for providerHash, provider := range pool.providers {
		if strings.Contains(providerHash, "provider") || len(providerHash) != 64 {
			t.Fatal("保留了明文供应商标识")
		}
		for keyHash := range provider.keys {
			if len(keyHash) != 64 || strings.Contains(keyHash, "key-") {
				t.Fatal("保留了明文Key状态")
			}
		}
	}
	raw, _ := json.Marshal(cfg)
	if strings.Contains(string(raw), "key-a") || strings.Contains(string(raw), "key-b") {
		t.Fatal("配置序列化泄露Key池")
	}
}

func TestCredentialCooldownAndInvalidation(t *testing.T) {
	pool := newTestPool()
	now := time.Now()
	cfg := Config{BaseURL: "https://provider.example", APIKeys: []string{"key-a", "key-b"}}
	_, first, _ := pool.selectKey(cfg, now)
	rate := &CallError{Code: "RATE_LIMITED", HTTPStatus: 429, RetryAfter: 10 * time.Second}
	pool.recordFailure(first, rate, now)
	if !rate.Retryable || rate.RetryAfter != 0 {
		t.Fatal("健康Key没有获得下次调用机会")
	}
	key, second, err := pool.selectKey(cfg, now)
	if err != nil || key != "key-b" {
		t.Fatal("限流Key未被冷却")
	}
	pool.recordFailure(second, &CallError{Code: "RATE_LIMITED", HTTPStatus: 429, RetryAfter: 3 * time.Second}, now)
	_, _, err = pool.selectKey(cfg, now)
	var failure *CallError
	if !errors.As(err, &failure) || failure.Code != "RATE_LIMITED" || failure.RetryAfter != 3*time.Second {
		t.Fatalf("全部冷却的最短等待: %+v", failure)
	}
	key, second, err = pool.selectKey(cfg, now.Add(4*time.Second))
	if err != nil || key != "key-b" {
		t.Fatal("冷却结束后未恢复Key")
	}
	auth := &CallError{Code: "AUTH_FAILED", HTTPStatus: 401}
	pool.recordFailure(second, auth, now.Add(4*time.Second))
	if !auth.Retryable || auth.RetryAfter != 6*time.Second {
		t.Fatal("认证失效后未保留其他Key的冷却恢复")
	}
	key, first, err = pool.selectKey(cfg, now.Add(11*time.Second))
	if err != nil || key != "key-a" {
		t.Fatal("失效Key仍被选择")
	}
	pool.recordFailure(first, &CallError{Code: "AUTH_FAILED", HTTPStatus: 403}, now.Add(11*time.Second))
	_, _, err = pool.selectKey(cfg, now.Add(12*time.Second))
	if !errors.As(err, &failure) || failure.Code != "AUTH_FAILED" || failure.Retryable {
		t.Fatal("全Key失效后仍允许重试")
	}
}

func TestSingleCredentialAuthFailureIsTerminal(t *testing.T) {
	pool := newTestPool()
	cfg := Config{BaseURL: "https://provider.example", APIKey: "single-key"}
	_, selection, _ := pool.selectKey(cfg, time.Now())
	failure := &CallError{Code: "AUTH_FAILED", HTTPStatus: 401}
	pool.recordFailure(selection, failure, time.Now())
	if failure.Retryable {
		t.Fatal("单Key认证失败应终止")
	}
}

func TestHTTPKeyPoolUsesOneRequestPerAttempt(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") == "Bearer first-key" {
			w.WriteHeader(401)
			return
		}
		_ = json.NewEncoder(w).Encode(chatEnvelope(`{"verdict":"PASS","categories":[],"reason":"可展示"}`, "stop", nil))
	}))
	defer server.Close()
	cfg := Config{BaseURL: server.URL, Model: "test", AllowHTTP: true, APIKeys: []string{"first-key", "second-key"}}
	_, err := Moderate(context.Background(), cfg, "校园风景", nil)
	var failure *CallError
	if !errors.As(err, &failure) || !failure.Retryable || requests.Load() != 1 {
		t.Fatal("适配器进行了隐藏的跨Key重试")
	}
	decision, err := Moderate(context.Background(), cfg, "校园风景", nil)
	if err != nil || !decision.Allowed || requests.Load() != 2 {
		t.Fatalf("后续调用未切换健康Key: %v", err)
	}
}

func TestAuthCooldownUsesCurrentConfigAndRecovers(t *testing.T) {
	for _, status := range []int{401, 403} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			pool := newTestPool()
			now := time.Now()
			cfg := Config{BaseURL: "https://provider.example", APIKey: "recovering-key"}
			_, selection, _ := pool.selectKey(cfg, now)
			failure := &CallError{Code: "AUTH_FAILED", HTTPStatus: status}
			pool.recordFailure(selection, failure, now)
			if _, _, err := pool.selectKey(cfg, now.Add(299*time.Second)); err == nil {
				t.Fatal("旧配置应采用300秒认证冷却")
			}
			if _, _, err := pool.selectKey(cfg, now.Add(300*time.Second)); err != nil {
				t.Fatalf("默认冷却期满后同一Key应恢复: %v", err)
			}
			// 重新记录同一时刻失败，独立检查调整时长的即时效果。
			pool.recordFailure(selection, failure, now)
			seconds := 10
			cfg.AuthCooldownSeconds = &seconds
			if _, _, err := pool.selectKey(cfg, now.Add(9*time.Second)); err == nil {
				t.Fatal("修改冷却时长后应按失败时间计算期限")
			}
			key, _, err := pool.selectKey(cfg, now.Add(10*time.Second))
			if err != nil || key != cfg.APIKey {
				t.Fatalf("缩短冷却应立即生效并恢复Key: %v", err)
			}
			_, selection, _ = pool.selectKey(cfg, now.Add(11*time.Second))
			pool.recordFailure(selection, failure, now.Add(11*time.Second))
			seconds = 0
			if key, _, err = pool.selectKey(cfg, now.Add(11*time.Second)); err != nil || key != cfg.APIKey {
				t.Fatalf("关闭冷却后同一Key应立即可试: %v", err)
			}
			seconds = 300
			if _, _, err = pool.selectKey(cfg, now.Add(12*time.Second)); err != nil {
				t.Fatalf("已经恢复的认证状态应清除: %v", err)
			}
		})
	}
}

func TestAuthCooldownDisabledKeepsRateLimitsAndTerminalAuthFailure(t *testing.T) {
	pool := newTestPool()
	seconds := 0
	cfg := Config{BaseURL: "https://provider.example", APIKey: "test-key", AuthCooldownSeconds: &seconds}
	now := time.Now()
	_, selection, _ := pool.selectKey(cfg, now)
	auth := &CallError{Code: "AUTH_FAILED", HTTPStatus: 401, Retryable: true}
	pool.recordFailure(selection, auth, now)
	if auth.Retryable {
		t.Fatal("关闭冷却时认证失败也应终止当前任务")
	}
	_, selection, err := pool.selectKey(cfg, now)
	if err != nil {
		t.Fatalf("关闭冷却应允许新调用: %v", err)
	}
	pool.recordFailure(selection, &CallError{Code: "RATE_LIMITED", HTTPStatus: 429, RetryAfter: 20 * time.Second}, now)
	if _, _, err = pool.selectKey(cfg, now.Add(time.Second)); err == nil {
		t.Fatal("关闭认证冷却应保留429限流")
	}
}

func TestAuthCooldownDisabledStillSwitchesToAnotherKey(t *testing.T) {
	pool := newTestPool()
	seconds := 0
	cfg := Config{BaseURL: "https://provider.example", APIKeys: []string{"bad-key", "healthy-key"}, AuthCooldownSeconds: &seconds}
	now := time.Now()
	_, selection, _ := pool.selectKey(cfg, now)
	failure := &CallError{Code: "AUTH_FAILED", HTTPStatus: 401}
	pool.recordFailure(selection, failure, now)
	if !failure.Retryable {
		t.Fatal("关闭冷却时仍应允许在预算内切换另一健康Key")
	}
	if key, _, err := pool.selectKey(cfg, now); err != nil || key != "healthy-key" {
		t.Fatalf("未轮询到其他健康Key: key=%q err=%v", key, err)
	}
}

func TestInvalidModelDoesNotDisableCredential(t *testing.T) {
	pool := newTestPool()
	cfg := Config{BaseURL: "https://provider.example", APIKey: "single-key"}
	_, selection, _ := pool.selectKey(cfg, time.Now())
	pool.recordFailure(selection, &CallError{Code: "INVALID_MODEL", HTTPStatus: 400}, time.Now())
	if key, _, err := pool.selectKey(cfg, time.Now()); err != nil || key != "single-key" {
		t.Fatal("模型配置错误使Key失效")
	}
}

func TestAllCredentialsCoolingAvoidsAnotherHTTPRequest(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Retry-After", "10")
		w.WriteHeader(429)
	}))
	defer server.Close()
	cfg := Config{BaseURL: server.URL, Model: "test", AllowHTTP: true, APIKey: "limited-key"}
	for attempt := 0; attempt < 2; attempt++ {
		_, err := Moderate(context.Background(), cfg, "校园风景", nil)
		var failure *CallError
		if !errors.As(err, &failure) || failure.Code != "RATE_LIMITED" || !failure.Retryable || failure.RetryAfter < 9*time.Second {
			t.Fatalf("未保留限流等待: %+v", failure)
		}
	}
	if requests.Load() != 1 {
		t.Fatal("全部冷却时仍向供应商发送请求")
	}
}
