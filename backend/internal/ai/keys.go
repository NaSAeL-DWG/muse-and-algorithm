package ai

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
	"time"
)

type credentialState struct {
	authFailedAt  time.Time
	cooldownUntil time.Time
}

const (
	DefaultAuthCooldownSeconds = 300
	MaxAuthCooldownSeconds     = 86400
)

// AuthCooldownSeconds 为旧配置补齐五分钟冷却，显式0允许后续请求重新验证凭据。
func AuthCooldownSeconds(value *int) int {
	if value == nil {
		return DefaultAuthCooldownSeconds
	}
	return *value
}

func (state credentialState) authCooling(now time.Time, cooldown time.Duration) bool {
	return cooldown > 0 && !state.authFailedAt.IsZero() && state.authFailedAt.Add(cooldown).After(now)
}

// 池仅保留供应商与凭据的摘要、轮询位置和限流状态，原始Key只在调用栈内使用。
type credentialPool struct {
	mu        sync.Mutex
	providers map[string]*providerCredentials
}

type providerCredentials struct {
	keys    map[string]credentialState
	cursors map[string]int
}

type credentialSelection struct {
	providerHash string
	keyHash      string
	poolHashes   []string
	authCooldown time.Duration
}

var providerKeyPool = credentialPool{providers: map[string]*providerCredentials{}}

func hashCredential(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func configuredKeys(config Config) []string {
	values := config.APIKeys
	if len(values) == 0 && config.APIKey != "" {
		values = []string{config.APIKey}
	}
	keys := []string{}
	seen := map[string]bool{}
	for _, value := range values {
		key := strings.TrimSpace(value)
		if key != "" && !seen[key] {
			keys = append(keys, key)
			seen[key] = true
		}
	}
	return keys
}

func (pool *credentialPool) selectKey(config Config, now time.Time) (string, credentialSelection, error) {
	keys := configuredKeys(config)
	if len(keys) == 0 {
		// 受控自托管服务可以没有认证头，不建立匿名凭据状态。
		return "", credentialSelection{}, nil
	}
	hashes := make([]string, len(keys))
	for index, key := range keys {
		hashes[index] = hashCredential(key)
	}
	providerHash := hashCredential(strings.TrimRight(config.BaseURL, "/"))
	poolHash := hashCredential(strings.Join(hashes, ":"))
	pool.mu.Lock()
	defer pool.mu.Unlock()
	provider := pool.providers[providerHash]
	if provider == nil {
		provider = &providerCredentials{keys: map[string]credentialState{}, cursors: map[string]int{}}
		pool.providers[providerHash] = provider
	}
	start := provider.cursors[poolHash] % len(keys)
	authCooldown := time.Duration(AuthCooldownSeconds(config.AuthCooldownSeconds)) * time.Second
	for offset := 0; offset < len(keys); offset++ {
		index := (start + offset) % len(keys)
		state := provider.keys[hashes[index]]
		if state.authCooling(now, authCooldown) || state.cooldownUntil.After(now) {
			continue
		}
		// 冷却按本次快照即时计算，改为0或期满后清除旧的认证隔离。
		if !state.authFailedAt.IsZero() {
			state.authFailedAt = time.Time{}
			provider.keys[hashes[index]] = state
		}
		provider.cursors[poolHash] = (index + 1) % len(keys)
		return keys[index], credentialSelection{providerHash: providerHash, keyHash: hashes[index], poolHashes: hashes, authCooldown: authCooldown}, nil
	}
	return "", credentialSelection{}, unavailableCredentials(provider, hashes, now, authCooldown)
}

func unavailableCredentials(provider *providerCredentials, hashes []string, now time.Time, authCooldown time.Duration) *CallError {
	var earliest time.Time
	for _, hash := range hashes {
		state := provider.keys[hash]
		if state.authCooling(now, authCooldown) {
			continue
		}
		if !state.cooldownUntil.After(now) {
			return &CallError{Code: "RATE_LIMITED", Retryable: true}
		}
		if earliest.IsZero() || state.cooldownUntil.Before(earliest) {
			earliest = state.cooldownUntil
		}
	}
	if earliest.IsZero() {
		return &CallError{Code: "AUTH_FAILED"}
	}
	return &CallError{Code: "RATE_LIMITED", Retryable: true, RetryAfter: earliest.Sub(now)}
}

// recordFailure 只更新本次使用的Key，下一次调用仍由上层持久化预算决定。
func (pool *credentialPool) recordFailure(selection credentialSelection, failure *CallError, now time.Time) {
	if selection.keyHash == "" || failure.HTTPStatus != 429 && failure.HTTPStatus != 401 && failure.HTTPStatus != 403 {
		return
	}
	pool.mu.Lock()
	defer pool.mu.Unlock()
	provider := pool.providers[selection.providerHash]
	if provider == nil {
		return
	}
	state := provider.keys[selection.keyHash]
	if failure.HTTPStatus == 401 || failure.HTTPStatus == 403 {
		state.authFailedAt = now
	} else {
		delay := failure.RetryAfter
		if delay <= 0 {
			delay = time.Second
		}
		until := now.Add(delay)
		if until.After(state.cooldownUntil) {
			state.cooldownUntil = until
		}
	}
	provider.keys[selection.keyHash] = state
	if failure.HTTPStatus == 401 || failure.HTTPStatus == 403 {
		// 当前失败Key排除在本次预算的候选之外，关闭冷却也可安全切换其他Key。
		alternatives := make([]string, 0, len(selection.poolHashes)-1)
		for _, hash := range selection.poolHashes {
			if hash != selection.keyHash {
				alternatives = append(alternatives, hash)
			}
		}
		availability := unavailableCredentials(provider, alternatives, now, selection.authCooldown)
		failure.Retryable = availability.Retryable
		failure.RetryAfter = availability.RetryAfter
		return
	}
	availability := unavailableCredentials(provider, selection.poolHashes, now, selection.authCooldown)
	failure.Retryable = availability.Retryable
	failure.RetryAfter = availability.RetryAfter
}
