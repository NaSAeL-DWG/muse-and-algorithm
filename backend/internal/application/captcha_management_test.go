package application

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ai-gallery/backend/internal/captcha"
)

func captchaSettingsForTest(version int64) CaptchaSettingsInput {
	input := CaptchaSettingsInput{ConfigVersion: version, Enabled: true, Provider: "TENCENT"}
	input.Tencent.AppID = "1000000000"
	input.Tencent.AppSecretKey = "configuration-app-secret"
	input.Tencent.SecretID = "configuration-cloud-id"
	input.Tencent.SecretKey = "configuration-cloud-secret"
	return input
}

func TestCaptchaConfigurationEncryptionRetentionRestartAndClear(t *testing.T) {
	a, _, _ := fullFixture(t)
	ctx := context.Background()
	initial, err := a.CaptchaSettings(ctx)
	if err != nil || initial.Source != "ENV" || initial.ConfigVersion != 0 {
		t.Fatalf("初始配置: %+v %v", initial, err)
	}
	input := captchaSettingsForTest(0)
	input.Aliyun.AppID, input.Aliyun.AppKey = "ali-app", "ali-private-key"
	saved, err := a.SaveCaptchaSettings(ctx, input, "admin")
	if err != nil || saved.ConfigVersion != 1 || !saved.Configured || saved.Source != "DATABASE" {
		t.Fatalf("保存配置: %+v %v", saved, err)
	}
	var cipher string
	if err := a.DB.QueryRow(`SELECT config_cipher FROM captcha_settings`).Scan(&cipher); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{input.Tencent.AppSecretKey, input.Tencent.SecretID, input.Tencent.SecretKey, input.Aliyun.AppKey} {
		if strings.Contains(cipher, secret) || strings.Contains(encode(saved), secret) {
			t.Fatal("数据库或读取接口包含明文秘密")
		}
	}
	keep := CaptchaSettingsInput{ConfigVersion: 1, Enabled: true, Provider: "ALIYUN_PNVS"}
	keep.Tencent.AppID, keep.Aliyun.AppID = input.Tencent.AppID, input.Aliyun.AppID
	saved, err = a.SaveCaptchaSettings(ctx, keep, "admin")
	if err != nil || saved.ConfigVersion != 2 || !saved.Tencent.SecretKeyConfigured || !saved.Aliyun.AppKeyConfigured {
		t.Fatalf("切换保留凭据: %+v %v", saved, err)
	}
	options := a.options
	options.Captcha = captcha.New(captcha.Config{Enabled: false})
	restarted, err := New(a.DB, options)
	if err != nil {
		t.Fatal(err)
	}
	current, err := restarted.CaptchaSettings(ctx)
	if err != nil || current.Provider != "ALIYUN_PNVS" || !current.Enabled || current.ConfigVersion != 2 {
		t.Fatalf("重启配置: %+v %v", current, err)
	}
	keep.ConfigVersion, keep.Aliyun.ClearAppKey = 2, true
	_, err = restarted.SaveCaptchaSettings(ctx, keep, "admin")
	requireAPI(t, err, "INVALID_CAPTCHA_CONFIG")
	keep.Enabled = false
	cleared, err := restarted.SaveCaptchaSettings(ctx, keep, "admin")
	if err != nil || cleared.Aliyun.AppKeyConfigured || cleared.ConfigVersion != 3 || !cleared.Tencent.SecretKeyConfigured {
		t.Fatalf("关闭后清空: %+v %v", cleared, err)
	}
	_, err = restarted.SaveCaptchaSettings(ctx, keep, "admin")
	requireAPI(t, err, "CAPTCHA_CONFIG_CHANGED")
	options.MasterKey = []byte("01234567890123456789012345678901")
	if _, err := New(a.DB, options); err == nil {
		t.Fatal("错误主密钥仍能启动认证数据库")
	}
}

func TestCaptchaConcurrentConfigSaveAndEnvironmentRestore(t *testing.T) {
	a, _, _ := fullFixture(t)
	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := a.SaveCaptchaSettings(context.Background(), captchaSettingsForTest(0), "admin")
			results <- err
		}()
	}
	success, conflict := 0, 0
	for range 2 {
		err := <-results
		if err == nil {
			success++
		} else {
			requireAPI(t, err, "CAPTCHA_CONFIG_CHANGED")
			conflict++
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatalf("并发配置: %d %d", success, conflict)
	}
	t.Setenv("GALLERY_CAPTCHA_ENABLED", "true")
	t.Setenv("GALLERY_CAPTCHA_PROVIDER", "ALIYUN_PNVS")
	t.Setenv("GALLERY_CAPTCHA_ALIYUN_APP_ID", "env-ali-app")
	t.Setenv("GALLERY_CAPTCHA_ALIYUN_APP_KEY", "env-ali-private-key")
	value, err := a.RestoreCaptchaEnvironment(context.Background(), 1, "admin")
	if err != nil || value.ConfigVersion != 2 || value.Provider != "ALIYUN_PNVS" || value.Source != "DATABASE" {
		t.Fatalf("环境恢复: %+v %v", value, err)
	}
	var audits int
	if err := a.DB.QueryRow(`SELECT count(*) FROM admin_actions WHERE action='CAPTCHA_CONFIG_RESTORE_ENV'`).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("恢复审计: %d %v", audits, err)
	}
	t.Setenv("GALLERY_CAPTCHA_ENABLED", "invalid-enabled-value")
	_, err = a.RestoreCaptchaEnvironment(context.Background(), 2, "admin")
	requireAPI(t, err, "INVALID_CAPTCHA_CONFIG")
}

func TestCaptchaInterruptedRecordRecoveryAndExactTimeBoundary(t *testing.T) {
	a, _, _ := fullFixture(t)
	timestamp := "2026-10-31T10:00:00.100000000Z"
	_, err := a.DB.Exec(`INSERT INTO captcha_records(`+captchaRecordColumns+`)VALUES('interrupted',?,'TENCENT','SUBMIT',0,'','BLOCKED',0,'PENDING','request-interrupted','',0,0,'{}')`, timestamp)
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.DB.Exec(`INSERT INTO captcha_consumptions(digest,record_id,created_at)VALUES('irreversible-digest','interrupted',?)`, timestamp)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(a.DB, a.options); err != nil {
		t.Fatal(err)
	}
	page, err := a.CaptchaRecords(context.Background(), CaptchaQuery{Start: "2026-10-31T10:00:00.1Z", End: "2026-10-31T10:00:01Z"})
	if err != nil || page.Total != 1 || page.Items[0].Result != "ERROR" || page.Items[0].Code != "INTERRUPTED" || page.Items[0].UpstreamCalled {
		t.Fatalf("中断恢复或起始时间边界: %+v %v", page, err)
	}
	page, err = a.CaptchaRecords(context.Background(), CaptchaQuery{Start: "2026-10-31T09:00:00Z", End: "2026-10-31T10:00:00.1Z"})
	if err != nil || page.Total != 0 {
		t.Fatalf("结束时间应为开区间: %+v %v", page, err)
	}
	var consumers int
	if err := a.DB.QueryRow(`SELECT count(*) FROM captcha_consumptions`).Scan(&consumers); err != nil || consumers != 1 {
		t.Fatal("重启丢失消费摘要", err)
	}
}

func TestCaptchaStatisticsLatencyAndExplicitDenominator(t *testing.T) {
	a, _, _ := fullFixture(t)
	for index, item := range []struct {
		result   string
		duration int
		called   bool
	}{
		{"PASSED", 10, true}, {"REJECTED", 20, true}, {"ERROR", 90, true}, {"BLOCKED", 0, false},
	} {
		_, err := a.DB.Exec(`INSERT INTO captcha_records(`+captchaRecordColumns+`)VALUES(?,?,'TENCENT','SUBMIT',0,'',?,?,'TEST_CODE',?,'',0,?,'{}')`, "stats-"+string(rune('a'+index)), "2026-10-31T01:00:00.000000000Z", item.result, item.duration, "stats-request-"+string(rune('a'+index)), item.called)
		if err != nil {
			t.Fatal(err)
		}
	}
	stats, err := a.CaptchaStats(context.Background(), CaptchaQuery{Start: "2026-10-31T00:00:00Z", End: "2026-11-01T00:00:00Z", Interval: "hour"})
	if err != nil || stats.Total != 3 || stats.PassRate != .5 || stats.AverageDurationMS != 40 || stats.P95DurationMS != 90 || len(stats.Trend) != 1 || stats.Trend[0].Blocked != 1 {
		t.Fatalf("耗时与分母: %+v %v", stats, err)
	}
}

func TestCaptchaConfigSwitchDuringVerificationPreservesPassWithoutAcceptance(t *testing.T) {
	a, input, session := fullFixture(t)
	started, finish := make(chan struct{}), make(chan struct{})
	a.options.Captcha = captchaForTest(func(*http.Request) (*http.Response, error) {
		close(started)
		<-finish
		return captchaTestResponse("1"), nil
	})
	input.Captcha = &captcha.Proof{Ticket: "switch-ticket", Randstr: "switch-rand"}
	result := make(chan error, 1)
	go func() {
		_, err := a.Submit(context.Background(), session, "switch", input, "203.0.113.8", "request-switch")
		result <- err
	}()
	<-started
	settings := captchaSettingsForTest(0)
	settings.Enabled = false
	if _, err := a.SaveCaptchaSettings(context.Background(), settings, "admin"); err != nil {
		t.Fatal(err)
	}
	close(finish)
	requireAPI(t, <-result, "CAPTCHA_CONFIG_CHANGED")
	page, err := a.CaptchaRecords(context.Background(), CaptchaQuery{RequestID: "request-switch"})
	if err != nil || len(page.Items) != 1 || page.Items[0].Result != "PASSED" || page.Items[0].Accepted {
		t.Fatalf("切换期间核验记录: %+v %v", page, err)
	}
	var jobs, quota int
	if err := a.DB.QueryRow(`SELECT count(*) FROM jobs`).Scan(&jobs); err != nil {
		t.Fatal(err)
	}
	if err := a.DB.QueryRow(`SELECT count(*) FROM generation_quota_jobs`).Scan(&quota); err != nil || jobs != 0 || quota != 0 {
		t.Fatalf("配置改变仍受理: jobs=%d quota=%d %v", jobs, quota, err)
	}
}

func TestCaptchaReplayBlockedLocallyAndAcceptedRetryReusesRecord(t *testing.T) {
	a, input, first := fullFixture(t)
	var calls atomic.Int32
	a.options.Captcha = captchaForTest(func(*http.Request) (*http.Response, error) { calls.Add(1); return captchaTestResponse("1"), nil })
	input.Captcha = &captcha.Proof{Ticket: "locally-consumed-ticket", Randstr: "first-rand"}
	id, err := a.Submit(context.Background(), first, "original", input, "203.0.113.8")
	if err != nil {
		t.Fatal(err)
	}
	input.Captcha = nil
	if repeated, err := a.Submit(context.Background(), first, "original", input); err != nil || repeated != id {
		t.Fatalf("幂等恢复: %s %v", repeated, err)
	}
	_, second, err := a.Session(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	input.Captcha = &captcha.Proof{Ticket: "locally-consumed-ticket", Randstr: "different-rand"}
	_, err = a.Submit(context.Background(), second, "another", input, "203.0.113.9")
	requireAPI(t, err, "CAPTCHA_INVALID")
	if calls.Load() != 1 {
		t.Fatalf("本地重放调用供应商: %d", calls.Load())
	}
	page, err := a.CaptchaRecords(context.Background(), CaptchaQuery{})
	if err != nil || page.Total != 2 || page.Items[0].Code != "REPLAYED_PROOF" || !page.Items[1].Accepted || page.Items[1].JobID != id {
		t.Fatalf("消费与受理记录: %+v %v", page, err)
	}
	if strings.Contains(encode(page), input.Captcha.Ticket) || strings.Contains(encode(page), "203.0.113") {
		t.Fatal("认证历史包含票据或IP")
	}
}

func TestCaptchaPreflightAndStatisticsExcludeTestsAndBlocked(t *testing.T) {
	a, input, session := fullFixture(t)
	var calls atomic.Int32
	a.options.Captcha = captchaForTest(func(*http.Request) (*http.Response, error) {
		switch calls.Add(1) {
		case 1:
			return captchaTestResponse("1"), nil
		case 2:
			return captchaTestResponse("9"), nil
		default:
			return nil, errors.New("private-provider-error")
		}
	})
	bad := input
	bad.StyleID = "missing-style"
	_, err := a.Submit(context.Background(), session, "invalid-style", bad, "203.0.113.8")
	requireAPI(t, err, "INVALID_STYLE")
	if calls.Load() != 0 {
		t.Fatal("本地校验失败仍核验供应商")
	}
	_, err = a.Submit(context.Background(), session, "missing", input, "203.0.113.8")
	requireAPI(t, err, "CAPTCHA_REQUIRED")
	for index := range 3 {
		proof := &captcha.Proof{Ticket: "stats-ticket-" + string(rune('a'+index)), Randstr: "stats-rand"}
		_, _ = a.verifyCaptcha(context.Background(), a.options.Captcha, proof, "203.0.113.8", input.ActivityID, "SUBMIT", "")
	}
	testConfig := captchaSettingsForTest(0)
	testConfig.Enabled = false
	record, err := a.TestCaptcha(context.Background(), testConfig, &captcha.Proof{Ticket: "admin-test-ticket", Randstr: "rand"}, "203.0.113.8", "admin-request")
	if err != nil || record.Purpose != "ADMIN_TEST" || record.Result != "ERROR" {
		t.Fatalf("管理员测试: %+v %v", record, err)
	}
	stats, err := a.CaptchaStats(context.Background(), CaptchaQuery{ActivityID: input.ActivityID})
	if err != nil || stats.Total != 3 || stats.Passed != 1 || stats.Rejected != 1 || stats.Errors != 1 || stats.Blocked != 1 || stats.PassRate != .5 {
		t.Fatalf("统计口径: %+v %v", stats, err)
	}
	all, err := a.CaptchaStats(context.Background(), CaptchaQuery{IncludeTests: true})
	if err != nil || all.Total != 4 || all.Errors != 2 {
		t.Fatalf("测试统计: %+v %v", all, err)
	}
	page, err := a.CaptchaRecords(context.Background(), CaptchaQuery{Page: 2, PageSize: 2})
	if err != nil || page.Total != 5 || len(page.Items) != 2 {
		t.Fatalf("分页: %+v %v", page, err)
	}
	_, err = a.CaptchaRecords(context.Background(), CaptchaQuery{Start: time.Now().AddDate(-2, 0, 0).Format(time.RFC3339)})
	requireAPI(t, err, "INVALID_INPUT")
	view, err := a.CaptchaSettings(context.Background())
	if err != nil || view.LastVerification == nil || !view.LastVerification.UpstreamCalled || view.LastVerification.Purpose != "SUBMIT" {
		t.Fatalf("最近核验结果: %+v %v", view, err)
	}
}

func TestCaptchaUnsavedAdminTestDoesNotOverrideSavedConfigurationVerification(t *testing.T) {
	a, _, _ := fullFixture(t)
	ctx := context.Background()
	var calls atomic.Int32
	a.options.Captcha = captchaForTest(func(*http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			return captchaTestResponse("9"), nil
		}
		return captchaTestResponse("1"), nil
	})
	if _, err := a.SaveCaptchaSettings(ctx, captchaSettingsForTest(0), "admin"); err != nil {
		t.Fatal(err)
	}
	unsaved := captchaSettingsForTest(1)
	unsaved.Tencent.SecretKey = "unsaved-test-secret-key"
	adminProof := &captcha.Proof{Provider: "TENCENT", ConfigVersion: 1, Ticket: "unsaved-form-test-ticket", Randstr: "rand"}
	adminResult, err := a.TestCaptcha(ctx, unsaved, adminProof, "203.0.113.8", "unsaved-admin-request")
	if err != nil || adminResult.Result != "REJECTED" || adminResult.Purpose != "ADMIN_TEST" {
		t.Fatalf("未保存表单体验: %+v %v", adminResult, err)
	}
	view, err := a.CaptchaSettings(ctx)
	if err != nil || view.LastVerification != nil {
		t.Fatalf("只有管理员体验时已保存配置应无正式核验结果: %+v %v", view, err)
	}
	formalProof := &captcha.Proof{Provider: "TENCENT", ConfigVersion: 1, Ticket: "saved-form-submit-ticket", Randstr: "rand"}
	formal, err := a.verifyCaptcha(ctx, a.options.Captcha, formalProof, "203.0.113.8", "", "SUBMIT", "formal-submit-request")
	if err != nil || formal.Result != "PASSED" {
		t.Fatalf("已保存配置正式核验: %+v %v", formal, err)
	}
	adminProof.Ticket = "later-unsaved-form-ticket"
	if _, err := a.TestCaptcha(ctx, unsaved, adminProof, "203.0.113.8", "later-admin-request"); err != nil {
		t.Fatal(err)
	}
	view, err = a.CaptchaSettings(ctx)
	if err != nil || view.LastVerification == nil || view.LastVerification.ID != formal.ID || view.LastVerification.Purpose != "SUBMIT" {
		t.Fatalf("同版本较新管理员体验覆盖了已保存配置正式核验: %+v %v", view, err)
	}
	if a.options.Captcha.Config().SecretKey == unsaved.Tencent.SecretKey {
		t.Fatal("体验验证修改了已保存密钥")
	}
}
