package main

// 注册邮箱域名策略在真装配上的 e2e。
//
// # 功能
// 钉住三条判据：内置一次性域名缺省即拦（400 且不回显域名）；
// ALLOWLIST 非空转白名单制；域限流到顶回 429 并带 Retry-After、跨域不受影响。
// 既有夹具全部走 example.com 一族域，内置表不含占位域，
// 所以缺省策略在场也不影响其余注册 e2e。

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/config"
)

func TestRegisterOneTimeDomainRejectedThroughAssembly(t *testing.T) {
	e := newAuthEnv(t)
	csrf := s05Master(t, e)
	s05SetRegistration(t, e, csrf, true)

	// 大小写混合也拦：归一口径贯穿到装配层。
	resp, payload := s05Do(t, e, s05Client(t), http.MethodPost, "/api/auth/register",
		s05RegisterBody("disposable@Mailinator.com", s05Password), nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("一次性域名注册 = %d, want 400; body=%q", resp.StatusCode, payload)
	}
	if code, message := errorCode(t, payload); code != "validation_failed" || strings.Contains(strings.ToLower(message), "mailinator") {
		t.Fatalf("域名拒绝回包异常: code=%q message=%q", code, message)
	}
	if n := e.scalarInt("SELECT count(*) FROM users WHERE email = 'disposable@mailinator.com'"); n != 0 {
		t.Fatalf("域名拒绝建了 %d 行用户", n)
	}
	// 常规域照常通过（既有合法注册不受策略影响）。
	if resp, payload := s05Do(t, e, s05Client(t), http.MethodPost, "/api/auth/register",
		s05RegisterBody("regular@example.com", s05Password), nil); resp.StatusCode != http.StatusCreated {
		t.Fatalf("常规域注册 = %d, want 201; body=%q", resp.StatusCode, payload)
	}
}

func TestRegisterEmailDomainAllowlistThroughAssembly(t *testing.T) {
	e := newAuthEnvWith(t, func(cfg *config.Config) {
		cfg.EmailDomainAllowlist = "example.com"
	}, nil)
	csrf := s05Master(t, e)
	s05SetRegistration(t, e, csrf, true)

	if resp, payload := s05Do(t, e, s05Client(t), http.MethodPost, "/api/auth/register",
		s05RegisterBody("a@other.invalid", s05Password), nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("白名单制放行名单外域 = %d, want 400; body=%q", resp.StatusCode, payload)
	}
	if resp, payload := s05Do(t, e, s05Client(t), http.MethodPost, "/api/auth/register",
		s05RegisterBody("a@example.com", s05Password), nil); resp.StatusCode != http.StatusCreated {
		t.Fatalf("白名单命中被拒 = %d, want 201; body=%q", resp.StatusCode, payload)
	}
}

func TestRegisterEmailDomainThrottleThroughAssembly(t *testing.T) {
	e := newAuthEnvWith(t, func(cfg *config.Config) {
		cfg.EmailDomainRegisterLimit = 2
	}, nil)
	csrf := s05Master(t, e)
	s05SetRegistration(t, e, csrf, true)

	for _, email := range []string{"dom-1@example.com", "dom-2@example.com"} {
		if resp, payload := s05Do(t, e, s05Client(t), http.MethodPost, "/api/auth/register",
			s05RegisterBody(email, s05Password), nil); resp.StatusCode != http.StatusCreated {
			t.Fatalf("窗口内注册 (%s) = %d, want 201; body=%q", email, resp.StatusCode, payload)
		}
	}
	resp, payload := s05Do(t, e, s05Client(t), http.MethodPost, "/api/auth/register",
		s05RegisterBody("dom-3@example.com", s05Password), nil)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("同域第 3 次注册 = %d, want 429; body=%q", resp.StatusCode, payload)
	}
	if code, message := errorCode(t, payload); code != "rate_limited" || strings.Contains(strings.ToLower(message), "example") {
		t.Fatalf("域限流回包异常: code=%q message=%q", code, message)
	}
	if ra := resp.Header.Get("Retry-After"); ra == "" {
		t.Fatal("域限流 429 缺 Retry-After")
	} else if secs, err := strconv.Atoi(ra); err != nil || secs < 1 {
		t.Fatalf("Retry-After = %q, want >=1 的秒数", ra)
	}
	if n := e.scalarInt("SELECT count(*) FROM users WHERE email = 'dom-3@example.com'"); n != 0 {
		t.Fatalf("被限流注册建了 %d 行用户", n)
	}
	// 另一域名不受该域额度影响。
	if resp, payload := s05Do(t, e, s05Client(t), http.MethodPost, "/api/auth/register",
		s05RegisterBody("dom-1@example.org", s05Password), nil); resp.StatusCode != http.StatusCreated {
		t.Fatalf("跨域注册被误限 = %d, want 201; body=%q", resp.StatusCode, payload)
	}
}
