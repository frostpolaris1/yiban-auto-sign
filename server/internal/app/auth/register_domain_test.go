package auth_test

// 注册邮箱域名策略与域限流的进程内用例。
//
// # 功能
// 钉住五条判据：一次性域名在建号前被拒且不付 KDF；白名单制优先于黑名单；
// 追加黑名单生效；同域窗口到顶回 429 且不付 KDF；失败路径释放坑位。
// 本文件**不**连数据库，**不**发 HTTP。

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	appauth "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/auth"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/errs"
	coreuser "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/user"
)

// stepClock 是可按测试推进的时钟。域限流窗口判定不能依赖真实等待。
type stepClock struct{ t time.Time }

func (c *stepClock) Now() time.Time { return c.t }

// 一次性域名在协议/口令/KDF 之前被拒；文案不回显域名与命中表。
func TestRegisterRejectsOneTimeDomain(t *testing.T) {
	h := newHarnessWith(t, func(d *appauth.Deps) {
		d.EmailDomainPolicy = coreuser.NewEmailDomainPolicy("", "")
	})
	h.registrations.enabled = true

	in := validRegisterInput()
	in.Email = " disposable@Mailinator.COM "
	_, err := h.svc.Register(context.Background(), in)
	if errs.From(err).Code != errs.CodeValidation {
		t.Fatalf("一次性域名注册 = %v, want validation", err)
	}
	if strings.Contains(strings.ToLower(err.Error()), "mailinator") {
		t.Fatalf("错误文案回显了命中域名: %v", err)
	}
	if h.kdf.hashes.Load() != 0 {
		t.Fatalf("域名拒绝触发了 %d 次哈希，want 0", h.kdf.hashes.Load())
	}
	if len(h.users.byEmail) != 0 {
		t.Fatalf("域名拒绝却建了 %d 个用户", len(h.users.byEmail))
	}
	// 既有合法注册不受影响：同表策略下常规域照常通过。
	in.Email = "new-user@example.com"
	if _, err := h.svc.Register(context.Background(), in); err != nil {
		t.Fatalf("常规域注册失败: %v", err)
	}
}

// 白名单非空即白名单制：精确命中放行、子域拒绝，且优先于黑名单。
func TestRegisterAllowlistMode(t *testing.T) {
	h := newHarnessWith(t, func(d *appauth.Deps) {
		d.EmailDomainPolicy = coreuser.NewEmailDomainPolicy("example.com", "example.com, mailinator.com")
	})
	h.registrations.enabled = true

	in := validRegisterInput()
	in.Email = "a@sub.example.com"
	if _, err := h.svc.Register(context.Background(), in); errs.From(err).Code != errs.CodeValidation {
		t.Fatalf("白名单制放行子域 = %v, want validation", err)
	}
	in.Email = "a@other.invalid"
	if _, err := h.svc.Register(context.Background(), in); errs.From(err).Code != errs.CodeValidation {
		t.Fatalf("白名单制放行名单外域 = %v, want validation", err)
	}
	// example.com 同时在白名单与追加黑名单：白名单优先。
	in.Email = "a@example.com"
	if _, err := h.svc.Register(context.Background(), in); err != nil {
		t.Fatalf("白名单命中应放行（黑名单同名不生效）: %v", err)
	}
}

// 追加黑名单与内置表合并生效；不扩大拦截面。
func TestRegisterBlocklistExtra(t *testing.T) {
	h := newHarnessWith(t, func(d *appauth.Deps) {
		d.EmailDomainPolicy = coreuser.NewEmailDomainPolicy("", "spam.test")
	})
	h.registrations.enabled = true

	in := validRegisterInput()
	in.Email = "a@x.spam.test"
	if _, err := h.svc.Register(context.Background(), in); errs.From(err).Code != errs.CodeValidation {
		t.Fatalf("追加黑名单子域 = %v, want validation", err)
	}
	in.Email = "a@example.test"
	if _, err := h.svc.Register(context.Background(), in); err != nil {
		t.Fatalf("追加项不应误伤常规注册: %v", err)
	}
}

// 同域窗口内到顶回 429：带 Retry-After、不付 KDF、跨域不受影响、窗过释放。
func TestRegisterDomainThrottle(t *testing.T) {
	clk := &stepClock{t: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	h := newHarnessWith(t, func(d *appauth.Deps) {
		d.Clock = clk
		d.EmailDomainRegisterLimit = 2
		d.EmailDomainRegisterWindow = 10 * time.Minute
	})
	h.registrations.enabled = true

	for _, email := range []string{"a@example.com", "b@example.com"} {
		in := validRegisterInput()
		in.Email = email
		if _, err := h.svc.Register(context.Background(), in); err != nil {
			t.Fatalf("窗口内前两次注册失败 (%s): %v", email, err)
		}
	}
	in := validRegisterInput()
	in.Email = "c@example.com"
	_, err := h.svc.Register(context.Background(), in)
	if errs.From(err).Code != errs.CodeRateLimited {
		t.Fatalf("第 3 次同域注册 = %v, want rate_limited", err)
	}
	var throttled *appauth.EmailDomainThrottled
	if !errors.As(err, &throttled) || throttled.RetryAfter <= 0 || throttled.RetryAfter > 10*time.Minute {
		t.Fatalf("typed 错误或 RetryAfter 异常: %+v", err)
	}
	if strings.Contains(strings.ToLower(err.Error()), "example") {
		t.Fatalf("限流文案回显了域名: %v", err)
	}
	if h.kdf.hashes.Load() != 2 {
		t.Fatalf("被限流的注册付了 KDF: %d 次, want 2", h.kdf.hashes.Load())
	}
	// 跨域不受影响。
	in.Email = "a@example.org"
	if _, err := h.svc.Register(context.Background(), in); err != nil {
		t.Fatalf("另一域被误限: %v", err)
	}
	// 窗口滑过后原域释放。
	clk.t = clk.t.Add(10 * time.Minute)
	in.Email = "d@example.com"
	if _, err := h.svc.Register(context.Background(), in); err != nil {
		t.Fatalf("窗口滑过后仍被限: %v", err)
	}
}

// 占坑后失败（邮箱冲突 409）必须撤销坑位：失败不占域额度。
func TestRegisterThrottleReleasesFailedSlot(t *testing.T) {
	h := newHarnessWith(t, func(d *appauth.Deps) {
		d.EmailDomainRegisterLimit = 2
	})
	h.registrations.enabled = true

	in := validRegisterInput()
	in.Email = "first@example.com"
	if _, err := h.svc.Register(context.Background(), in); err != nil {
		t.Fatalf("首次注册失败: %v", err)
	}
	// 同邮箱重复注册：占坑成功（额度 2）后在事务里冲突，回 409 并撤销坑位。
	if _, err := h.svc.Register(context.Background(), in); errs.From(err).Code != errs.CodeConflict {
		t.Fatalf("重复邮箱注册 = %v, want conflict", err)
	}
	// 坑位若未释放，第二个邮箱会被误限。
	in.Email = "second@example.com"
	if _, err := h.svc.Register(context.Background(), in); err != nil {
		t.Fatalf("失败注册占用了域额度: %v", err)
	}
	// 此后额度用尽：同域第三个被 429。
	in.Email = "third@example.com"
	if _, err := h.svc.Register(context.Background(), in); errs.From(err).Code != errs.CodeRateLimited {
		t.Fatalf("额度用尽后 = %v, want rate_limited", err)
	}
}
