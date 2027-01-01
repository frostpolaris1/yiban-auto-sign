package router_test

// 限流缺口补齐后的入口判据：
//   - 两个导出端点走独立每 IP 桶：超限 429 带 Retry-After，限额内不拦（走到鉴权）；
//   - 导出桶与通用桶互不占额度；
//   - device-refresh 进通用每 IP 桶：超限 429，且与登录共用同一桶。

import (
	"net/http"
	"testing"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/errs"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/ratelimit"
)

func errsUnauthorized() error {
	return errs.New(errs.CodeUnauthorized, "invalid email or password")
}

func TestExportEndpointsRateLimitedByDedicatedBucket(t *testing.T) {
	for _, path := range []string{"/api/admin/audit/export", "/api/admin/tasks/export"} {
		t.Run(path, func(t *testing.T) {
			svc := &countingAuth{}
			guard := &ratelimit.Guard{
				IP:      mustLimiter(t, ratelimit.Quota{PerMinute: 1000, Burst: 1000}),
				Account: mustLimiter(t, ratelimit.Quota{PerMinute: 1000, Burst: 1000}),
				Export:  mustLimiter(t, ratelimit.Quota{PerMinute: 1, Burst: 1}),
			}
			engine := newLimitedEngine(t, svc, guard)
			first := serveWithAddr(engine, http.MethodGet, path, "", "198.51.100.7:5555")
			if first.Code != http.StatusUnauthorized {
				t.Fatalf("首次 %s = %d, want 401（限额内放行到鉴权）: %s", path, first.Code, first.Body.String())
			}
			second := serveWithAddr(engine, http.MethodGet, path, "", "198.51.100.7:5555")
			if second.Code != http.StatusTooManyRequests {
				t.Fatalf("第二次 %s = %d, want 429: %s", path, second.Code, second.Body.String())
			}
			if retry := second.Header().Get("Retry-After"); retry == "" || retry == "0" {
				t.Fatalf("Retry-After = %q, want 正整数秒", retry)
			}
			if env := decodeEnvelope(t, second); env.Error.Code != "rate_limited" {
				t.Fatalf("code = %q, want rate_limited", env.Error.Code)
			}
			// 不同 IP 不受影响。
			other := serveWithAddr(engine, http.MethodGet, path, "", "198.51.100.8:5555")
			if other.Code != http.StatusUnauthorized {
				t.Fatalf("另一 IP %s = %d, want 401: %s", path, other.Code, other.Body.String())
			}
		})
	}
}

// 导出桶与通用桶独立：通用桶打满不连带封锁导出，反之亦然。
func TestExportBucketIndependentFromGenericIP(t *testing.T) {
	svc := &countingAuth{loginErr: errsUnauthorized()}
	guard := &ratelimit.Guard{
		IP:      mustLimiter(t, ratelimit.Quota{PerMinute: 1, Burst: 1}),
		Account: mustLimiter(t, ratelimit.Quota{PerMinute: 1000, Burst: 1000}),
		Export:  mustLimiter(t, ratelimit.Quota{PerMinute: 1000, Burst: 1000}),
	}
	engine := newLimitedEngine(t, svc, guard)
	loginBody := `{"email":"a@example.com","password":"x"}`
	_ = serveWithAddr(engine, http.MethodPost, "/api/auth/login", loginBody, "198.51.100.7:5555")
	flooded := serveWithAddr(engine, http.MethodPost, "/api/auth/login", loginBody, "198.51.100.7:5555")
	if flooded.Code != http.StatusTooManyRequests {
		t.Fatalf("登录第二次 = %d, want 429", flooded.Code)
	}
	export := serveWithAddr(engine, http.MethodGet, "/api/admin/audit/export", "", "198.51.100.7:5555")
	if export.Code != http.StatusUnauthorized {
		t.Fatalf("通用桶打满后导出 = %d, want 401（导出独立桶）: %s", export.Code, export.Body.String())
	}
}

// 导出放行面：限额内连续请求不出现 429。
func TestExportWithinLimitNotThrottled(t *testing.T) {
	svc := &countingAuth{}
	guard := &ratelimit.Guard{
		IP:      mustLimiter(t, ratelimit.Quota{PerMinute: 1000, Burst: 1000}),
		Account: mustLimiter(t, ratelimit.Quota{PerMinute: 1000, Burst: 1000}),
		Export:  mustLimiter(t, ratelimit.Quota{PerMinute: 6, Burst: 2}),
	}
	engine := newLimitedEngine(t, svc, guard)
	for i := 0; i < 2; i++ {
		rec := serveWithAddr(engine, http.MethodGet, "/api/admin/tasks/export", "", "198.51.100.7:5555")
		if rec.Code == http.StatusTooManyRequests {
			t.Fatalf("burst 内第 %d 次导出 = 429", i+1)
		}
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("burst 内第 %d 次导出 = %d, want 401: %s", i+1, rec.Code, rec.Body.String())
		}
	}
}

// device-refresh 进通用每 IP 桶：第 2 次同 IP 回 429 带 Retry-After；
// 不同 IP 不受影响；限额内放行到鉴权（401）。
func TestDeviceRefreshUsesGenericIPBucket(t *testing.T) {
	svc := &countingAuth{}
	guard := &ratelimit.Guard{
		IP:      mustLimiter(t, ratelimit.Quota{PerMinute: 1, Burst: 1}),
		Account: mustLimiter(t, ratelimit.Quota{PerMinute: 1000, Burst: 1000}),
	}
	engine := newLimitedEngine(t, svc, guard)
	path := "/api/accounts/00000000-0000-4000-8000-000000000001/device-refresh"
	first := serveWithAddr(engine, http.MethodPost, path, `{}`, "198.51.100.7:5555")
	if first.Code != http.StatusUnauthorized {
		t.Fatalf("首次 device-refresh = %d, want 401（限额内放行到鉴权）: %s", first.Code, first.Body.String())
	}
	second := serveWithAddr(engine, http.MethodPost, path, `{}`, "198.51.100.7:5555")
	if second.Code != http.StatusTooManyRequests {
		t.Fatalf("第二次 device-refresh = %d, want 429: %s", second.Code, second.Body.String())
	}
	if retry := second.Header().Get("Retry-After"); retry == "" || retry == "0" {
		t.Fatalf("Retry-After = %q, want 正整数秒", retry)
	}
	if env := decodeEnvelope(t, second); env.Error.Code != "rate_limited" {
		t.Fatalf("code = %q, want rate_limited", env.Error.Code)
	}
	other := serveWithAddr(engine, http.MethodPost, path, `{}`, "198.51.100.8:5555")
	if other.Code != http.StatusUnauthorized {
		t.Fatalf("另一 IP device-refresh = %d, want 401: %s", other.Code, other.Body.String())
	}
	// 与登录共用通用桶：同 IP 登录先打满后，device-refresh 同样被拦。
	flood := &ratelimit.Guard{
		IP:      mustLimiter(t, ratelimit.Quota{PerMinute: 1, Burst: 1}),
		Account: mustLimiter(t, ratelimit.Quota{PerMinute: 1000, Burst: 1000}),
	}
	engine2 := newLimitedEngine(t, &countingAuth{loginErr: errsUnauthorized()}, flood)
	loginBody := `{"email":"a@example.com","password":"x"}`
	if rec := serveWithAddr(engine2, http.MethodPost, "/api/auth/login", loginBody, "198.51.100.7:5555"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("登录首次 = %d, want 401: %s", rec.Code, rec.Body.String())
	}
	shared := serveWithAddr(engine2, http.MethodPost, path, `{}`, "198.51.100.7:5555")
	if shared.Code != http.StatusTooManyRequests {
		t.Fatalf("登录打满通用桶后 device-refresh = %d, want 429（同桶）: %s", shared.Code, shared.Body.String())
	}
}
