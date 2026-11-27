package application

import (
	"context"
	"errors"

	"ai-gallery/backend/internal/captcha"
)

// CaptchaConfig 返回参与者初始化验证码所需的公开字段。
func (a *App) CaptchaConfig() captcha.PublicConfig {
	a.captchaMu.RLock()
	defer a.captchaMu.RUnlock()
	return a.options.Captcha.PublicConfig()
}

// CaptchaStatus 为管理员提供安全的配置诊断，凭据留在服务端。
func (a *App) CaptchaStatus() captcha.Status {
	a.captchaMu.RLock()
	defer a.captchaMu.RUnlock()
	return a.options.Captcha.Status()
}

func generationRequestHash(input GenerationInput) string {
	content := struct {
		ActivityID string `json:"activityId"`
		Nickname   string `json:"nickname"`
		Prompt     string `json:"prompt"`
		StyleID    string `json:"styleId"`
	}{input.ActivityID, input.Nickname, input.Prompt, input.StyleID}
	return digest(encode(content))
}

func captchaProblem(err error) error {
	switch {
	case errors.Is(err, captcha.ErrConfigChanged):
		return captchaVersionProblem()
	case errors.Is(err, captcha.ErrRequired):
		return problem(400, "CAPTCHA_REQUIRED", "请先完成人机验证")
	case errors.Is(err, captcha.ErrInvalid):
		return problem(403, "CAPTCHA_INVALID", "人机验证已失效，请重新验证")
	default:
		return problem(503, "CAPTCHA_UNAVAILABLE", "人机验证暂不可用，请稍后重试")
	}
}

type submissionLock struct {
	token chan struct{}
	users int
}

// lockSubmission 串行验证同一会话的受理请求，引用归零后释放锁记录。
func (a *App) lockSubmission(ctx context.Context, sessionHash string) (func(), error) {
	a.submissionMu.Lock()
	if a.submissions == nil {
		a.submissions = make(map[string]*submissionLock)
	}
	lock := a.submissions[sessionHash]
	if lock == nil {
		lock = &submissionLock{token: make(chan struct{}, 1)}
		lock.token <- struct{}{}
		a.submissions[sessionHash] = lock
	}
	lock.users++
	a.submissionMu.Unlock()
	forget := func() {
		a.submissionMu.Lock()
		lock.users--
		if lock.users == 0 {
			delete(a.submissions, sessionHash)
		}
		a.submissionMu.Unlock()
	}
	select {
	case <-ctx.Done():
		forget()
		return nil, ctx.Err()
	case <-lock.token:
		return func() {
			lock.token <- struct{}{}
			forget()
		}, nil
	}
}
