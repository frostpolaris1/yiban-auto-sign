package main

// 限流缺口补齐后的端到端判据（真库、真 HTTP、真会话）：
//   - 导出端点走独立每 IP 桶：限额内 master 导出 200；超限 429 带 Retry-After，
//     且被拒请求不落 audit.export 行；
//   - device-refresh 进通用每 IP 桶：限额内正常进入用例；超限 429 带 Retry-After。
//
// # 归属
// cmd/server 是唯一可同时引用 adapters、app、entry 的位置。
//
// # 口径
// 缺 DSN 时由 newAuthEnvWith 打可见跳过横幅，跳过不是绿。

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/config"
	coreauth "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/auth"
)

// 导出端点：同 IP 限额 1 次，第 2 次 429 带 Retry-After，且不落审计行。
func TestRateLimitExportEndpointsE2E(t *testing.T) {
	e := newAuthEnvWith(t, func(cfg *config.Config) {
		cfg.RateLimitEnabled = true
		cfg.RateIPPerMin = 1000
		cfg.RateIPBurst = 1000
		cfg.RateAccountPerMin = 1000
		cfg.RateAccountBurst = 1000
		cfg.RateCreatePerMin = 1000
		cfg.RateCreateBurst = 1000
		cfg.RateExportPerMin = 1
		cfg.RateExportBurst = 1
		cfg.RegisterIPLimit = 0
	}, nil)
	phcLoginMaster(t, e, "rl-export-master@example.com", "master-pass-42")

	resp, payload := e.do(http.MethodGet, "/api/admin/audit/export", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("首次审计导出 = %d, want 200; body=%q", resp.StatusCode, payload)
	}
	resp, payload = e.do(http.MethodGet, "/api/admin/audit/export", nil, nil)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("第二次审计导出 = %d, want 429; body=%q", resp.StatusCode, payload)
	}
	if code, _ := errorCode(t, payload); code != "rate_limited" {
		t.Fatalf("第二次审计导出 code = %q, want rate_limited", code)
	}
	retryAfter := resp.Header.Get("Retry-After")
	if retryAfter == "" {
		t.Fatal("导出 429 缺 Retry-After")
	}
	if seconds, err := strconv.Atoi(retryAfter); err != nil || seconds <= 0 {
		t.Fatalf("Retry-After = %q, want 正整数", retryAfter)
	}
	if n := e.scalarInt("SELECT count(*) FROM audit_logs WHERE action = 'audit.export'"); n != 1 {
		t.Fatalf("audit.export 行 = %d, want 1（被拒请求不得进入导出用例）", n)
	}

	// 任务导出同一独立桶：桶已在该 IP 上打满，同样 429 带 Retry-After。
	resp, payload = e.do(http.MethodGet, "/api/admin/tasks/export", nil, nil)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("桶满后任务导出 = %d, want 429; body=%q", resp.StatusCode, payload)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Fatal("任务导出 429 缺 Retry-After")
	}
}

// device-refresh 进通用每 IP 桶：登录占 1 格后第一次刷新放行，第二次同 IP 429 带 Retry-After。
func TestRateLimitDeviceRefreshUsesGenericBucketE2E(t *testing.T) {
	e := newAuthEnvWith(t, func(cfg *config.Config) {
		cfg.RateLimitEnabled = true
		cfg.RateIPPerMin = 2
		cfg.RateIPBurst = 2
		cfg.RateAccountPerMin = 1000
		cfg.RateAccountBurst = 1000
		cfg.RateCreatePerMin = 1000
		cfg.RateCreateBurst = 1000
		cfg.RateExportPerMin = 1000
		cfg.RateExportBurst = 1000
		cfg.RegisterIPLimit = 0
	}, nil)
	owner := w2dSeedUser(t, e, "rl-device@example.com", "owner-pass-42", coreauth.RoleUser)
	account := ux8SeedAccount(t, e, owner.ID, "13800000017")
	client := u1FreshClient(t)
	session := u1LoginOn(e, client, "rl-device@example.com", "owner-pass-42")
	path := "/api/accounts/" + account.ID + "/device-refresh"
	body := map[string]any{"current_password": "owner-pass-42"}
	csrf := map[string]string{"X-CSRF-Token": session.CSRFToken}

	first, firstPayload := e.doAs(client, http.MethodPost, path, body, csrf)
	if first.StatusCode == http.StatusTooManyRequests || first.StatusCode == http.StatusUnauthorized ||
		first.StatusCode == http.StatusForbidden || first.StatusCode == http.StatusBadRequest {
		t.Fatalf("限额内 device-refresh 被拒: %d; body=%q", first.StatusCode, firstPayload)
	}
	second, secondPayload := e.doAs(client, http.MethodPost, path, body, csrf)
	if second.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("第二次 device-refresh = %d, want 429; body=%q", second.StatusCode, secondPayload)
	}
	if code, _ := errorCode(t, secondPayload); code != "rate_limited" {
		t.Fatalf("device-refresh 429 code = %q, want rate_limited", code)
	}
	if second.Header.Get("Retry-After") == "" {
		t.Fatal("device-refresh 429 缺 Retry-After")
	}
}
