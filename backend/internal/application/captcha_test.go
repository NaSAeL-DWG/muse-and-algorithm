package application

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ai-gallery/backend/internal/captcha"
)

type captchaTransportFunc func(*http.Request) (*http.Response, error)

func (f captchaTransportFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func captchaForTest(transport captchaTransportFunc) *captcha.Service {
	return captcha.New(captcha.Config{Enabled: true, AppID: "1000000000", AppSecretKey: "test-app-secret", SecretID: "test-cloud-id", SecretKey: "test-cloud-secret"}, transport)
}

func captchaTestResponse(code string) *http.Response {
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"Response":{"CaptchaCode":` + code + `,"EvilLevel":0}}`))}
}

func TestCaptchaRequiredInvalidUnavailableDoNotCreateJobsOrReserveQuota(t *testing.T) {
	a, input, session := fullFixture(t)
	a.options.Captcha = captchaForTest(func(*http.Request) (*http.Response, error) {
		return captchaTestResponse("15"), nil
	})
	_, err := a.Submit(context.Background(), session, "missing", input, "203.0.113.8")
	requireAPI(t, err, "CAPTCHA_REQUIRED")
	input.Captcha = &captcha.Proof{Ticket: "forged-ticket", Randstr: "random"}
	_, err = a.Submit(context.Background(), session, "invalid", input, "203.0.113.8")
	requireAPI(t, err, "CAPTCHA_INVALID")
	a.options.Captcha = captchaForTest(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("upstream-test-secret")
	})
	input.Captcha.Ticket = "new-unavailable-ticket"
	_, err = a.Submit(context.Background(), session, "unavailable", input, "203.0.113.8")
	requireAPI(t, err, "CAPTCHA_UNAVAILABLE")
	a.options.Captcha = captcha.New(captcha.Config{Enabled: true, AppID: "1000000000"})
	_, err = a.Submit(context.Background(), session, "configuration", input, "203.0.113.8")
	requireAPI(t, err, "CAPTCHA_UNAVAILABLE")
	for _, table := range []string{"jobs", "generation_quota_jobs"} {
		var count int
		if err := a.DB.QueryRow(`SELECT count(*) FROM ` + table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("验证码失败仍写入%s: count=%d err=%v", table, count, err)
		}
	}
}

func TestConcurrentCaptchaRetriesReuseAcceptedJobAndExcludeProofFromHash(t *testing.T) {
	a, input, session := fullFixture(t)
	var calls atomic.Int32
	a.options.Captcha = captchaForTest(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		time.Sleep(20 * time.Millisecond)
		return captchaTestResponse("1"), nil
	})
	input.Captcha = &captcha.Proof{Ticket: "test-ticket-not-persisted", Randstr: "test-rand-not-persisted"}
	type outcome struct {
		id  string
		err error
	}
	results := make(chan outcome, 12)
	var workers sync.WaitGroup
	start := make(chan struct{})
	for range 12 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			id, err := a.Submit(context.Background(), session, "same-key", input, "203.0.113.8")
			results <- outcome{id, err}
		}()
	}
	close(start)
	workers.Wait()
	close(results)
	id := ""
	for result := range results {
		if result.err != nil || result.id == "" || (id != "" && result.id != id) {
			t.Fatalf("并发幂等结果: id=%s err=%v", result.id, result.err)
		}
		id = result.id
	}
	input.Captcha = nil
	if retried, err := a.Submit(context.Background(), session, "same-key", input); err != nil || retried != id {
		t.Fatalf("已受理任务要求再次验票: %s %v", retried, err)
	}
	var storedHash, snapshots string
	if err := a.DB.QueryRow(`SELECT request_hash,moderation_snapshot || generation_snapshot || keywords_snapshot FROM jobs WHERE id=?`, id).Scan(&storedHash, &snapshots); err != nil {
		t.Fatal(err)
	}
	if storedHash != digest(encode(input)) || strings.Contains(snapshots, "not-persisted") {
		t.Fatal("验证码参与业务摘要或被写入任务快照")
	}
	input.Prompt = "修改后的校园描述"
	_, err := a.Submit(context.Background(), session, "same-key", input)
	requireAPI(t, err, "IDEMPOTENCY_CONFLICT")
	if calls.Load() != 1 {
		t.Fatalf("相同任务重复验证%d次", calls.Load())
	}
	if len(a.submissions) != 0 {
		t.Fatal("完成的会话锁仍被保留")
	}
	var jobs, reservations int
	if err := a.DB.QueryRow(`SELECT count(*) FROM jobs`).Scan(&jobs); err != nil {
		t.Fatal(err)
	}
	if err := a.DB.QueryRow(`SELECT count(*) FROM generation_quota_jobs WHERE state='RESERVED'`).Scan(&reservations); err != nil {
		t.Fatal(err)
	}
	if jobs != 1 || reservations != 1 {
		t.Fatalf("重复受理或预占: %d %d", jobs, reservations)
	}
}

func TestExistingJobCreatedBeforeCaptchaEnabledRemainsIdempotent(t *testing.T) {
	a, input, session := fullFixture(t)
	id, err := a.Submit(context.Background(), session, "previous-job", input)
	if err != nil {
		t.Fatal(err)
	}
	a.options.Captcha = captcha.New(captcha.Config{Enabled: true})
	input.Captcha = &captcha.Proof{Ticket: "changed-ticket", Randstr: "changed-rand"}
	retried, err := a.Submit(context.Background(), session, "previous-job", input)
	if err != nil || retried != id {
		t.Fatalf("启用后无法恢复既有受理任务: %s %v", retried, err)
	}
}

func TestRepeatedTicketAcrossSessionsCannotCreateSecondJob(t *testing.T) {
	a, input, first := fullFixture(t)
	_, second, err := a.Session(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	var used atomic.Bool
	a.options.Captcha = captchaForTest(func(*http.Request) (*http.Response, error) {
		if used.CompareAndSwap(false, true) {
			return captchaTestResponse("1"), nil
		}
		return captchaTestResponse("9"), nil
	})
	input.Captcha = &captcha.Proof{Ticket: "shared-ticket", Randstr: "shared-rand"}
	results := make(chan error, 2)
	for _, session := range []Session{first, second} {
		go func() {
			_, err := a.Submit(context.Background(), session, "unique-key", input, "203.0.113.8")
			results <- err
		}()
	}
	succeeded, invalid := 0, 0
	for range 2 {
		err := <-results
		if err == nil {
			succeeded++
		} else {
			requireAPI(t, err, "CAPTCHA_INVALID")
			invalid++
		}
	}
	if succeeded != 1 || invalid != 1 || len(a.submissions) != 0 {
		t.Fatalf("重复票据受理结果: %d %d", succeeded, invalid)
	}
}

func TestCancelledSubmissionWaitReleasesLockReference(t *testing.T) {
	a := &App{}
	release, err := a.lockSubmission(context.Background(), "session")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, err := a.lockSubmission(ctx, "session"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("等待受理锁未响应取消: %v", err)
	}
	release()
	if len(a.submissions) != 0 {
		t.Fatal("取消请求造成会话锁积累")
	}
}
