package router_test

// 公开注册的每 IP 独立桶判据：
//   - 同一 IP 10 分钟内第 6 次注册回 429，带 Retry-After，且不再调用用例；
//   - 不同 IP 互不影响；
//   - 通用 IP 桶打满不连带封锁注册，注册桶打满也不污染登录；
//   - 来源 IP 走可信代理解析：只有可信对端的 X-Forwarded-For 才换桶。

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/errs"
	ratelimit "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/ratelimit"
)

const registerLimitBody = `{"email":"a@example.com","password":"Correct-horse-9!","agree_terms":true,"agree_privacy":true,"terms_version":1,"privacy_version":1}`

func mustWindow(t *testing.T, limit int, window time.Duration) *ratelimit.WindowThrottle {
	t.Helper()
	l, err := ratelimit.NewWindowThrottle(limit, window)
	if err != nil {
		t.Fatalf("NewWindowThrottle: %v", err)
	}
	return l
}

func registerRequest(remoteAddr, forwarded string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/auth/register", strings.NewReader(registerLimitBody))
	req.RemoteAddr = remoteAddr
	if forwarded != "" {
		req.Header.Set("X-Forwarded-For", forwarded)
	}
	return req
}

// 同一 IP 第 6 次注册 -> 429 带 Retry-After，且第 6 次不再调用用例。
func TestRegisterPerIPBucketRejectsSixthAttempt(t *testing.T) {
	svc := &countingAuth{}
	guard := &ratelimit.Guard{
		IP:       mustLimiter(t, ratelimit.Quota{PerMinute: 1000, Burst: 1000}),
		Account:  mustLimiter(t, ratelimit.Quota{PerMinute: 1000, Burst: 1000}),
		Register: mustWindow(t, 5, 10*time.Minute),
	}
	engine := newLimitedEngine(t, svc, guard)
	for i := 0; i < 5; i++ {
		rec := serve(engine, registerRequest("198.51.100.7:5555", ""))
		if rec.Code != http.StatusCreated {
			t.Fatalf("第 %d 次注册 status = %d, want 201; body=%q", i+1, rec.Code, rec.Body.String())
		}
	}
	rec := serve(engine, registerRequest("198.51.100.7:5555", ""))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("第 6 次注册 status = %d, want 429; body=%q", rec.Code, rec.Body.String())
	}
	if retry := rec.Header().Get("Retry-After"); retry == "" || retry == "0" {
		t.Fatalf("Retry-After = %q, want 正整数秒", retry)
	}
	if env := decodeEnvelope(t, rec); env.Error.Code != "rate_limited" {
		t.Fatalf("code = %q, want rate_limited", env.Error.Code)
	}
	if svc.registers != 5 {
		t.Fatalf("注册用例调用 = %d, want 5（第 6 次不得进入用例）", svc.registers)
	}
}

// 不同 IP 互不影响：同一 IP 打满后，另一个 IP 仍可注册。
func TestRegisterPerIPBucketDoesNotBlockOtherIP(t *testing.T) {
	svc := &countingAuth{}
	guard := &ratelimit.Guard{
		IP:       mustLimiter(t, ratelimit.Quota{PerMinute: 1000, Burst: 1000}),
		Account:  mustLimiter(t, ratelimit.Quota{PerMinute: 1000, Burst: 1000}),
		Register: mustWindow(t, 1, 10*time.Minute),
	}
	engine := newLimitedEngine(t, svc, guard)
	if rec := serve(engine, registerRequest("198.51.100.7:5555", "")); rec.Code != http.StatusCreated {
		t.Fatalf("IP A 首次注册 = %d, want 201: %s", rec.Code, rec.Body.String())
	}
	if rec := serve(engine, registerRequest("198.51.100.7:5556", "")); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("IP A 第二次注册 = %d, want 429", rec.Code)
	}
	if rec := serve(engine, registerRequest("198.51.100.8:5555", "")); rec.Code != http.StatusCreated {
		t.Fatalf("IP B 注册 = %d, want 201（不同 IP 独立）: %s", rec.Code, rec.Body.String())
	}
}

// 通用 IP 桶打满不得连带封锁注册：两桶独立。
func TestGenericFloodDoesNotBlockRegister(t *testing.T) {
	svc := &countingAuth{loginErr: errs.New(errs.CodeUnauthorized, "invalid email or password")}
	guard := &ratelimit.Guard{
		IP:       mustLimiter(t, ratelimit.Quota{PerMinute: 1, Burst: 1}),
		Account:  mustLimiter(t, ratelimit.Quota{PerMinute: 1000, Burst: 1000}),
		Register: mustWindow(t, 5, 10*time.Minute),
	}
	engine := newLimitedEngine(t, svc, guard)
	loginBody := `{"email":"a@example.com","password":"x"}`
	first := serveWithAddr(engine, http.MethodPost, "/api/auth/login", loginBody, "198.51.100.7:5555")
	if first.Code != http.StatusUnauthorized {
		t.Fatalf("登录第一次 = %d, want 401: %s", first.Code, first.Body.String())
	}
	second := serveWithAddr(engine, http.MethodPost, "/api/auth/login", loginBody, "198.51.100.7:5555")
	if second.Code != http.StatusTooManyRequests {
		t.Fatalf("登录第二次 = %d, want 429", second.Code)
	}
	reg := serve(engine, registerRequest("198.51.100.7:5555", ""))
	if reg.Code != http.StatusCreated {
		t.Fatalf("通用桶打满后注册 = %d, want 201（注册独立桶）: %s", reg.Code, reg.Body.String())
	}
}

// 注册桶打满不得污染登录：反向同样独立。
func TestRegisterFloodDoesNotBlockLogin(t *testing.T) {
	svc := &countingAuth{loginErr: errs.New(errs.CodeUnauthorized, "invalid email or password")}
	guard := &ratelimit.Guard{
		IP:       mustLimiter(t, ratelimit.Quota{PerMinute: 1000, Burst: 1000}),
		Account:  mustLimiter(t, ratelimit.Quota{PerMinute: 1000, Burst: 1000}),
		Register: mustWindow(t, 1, 10*time.Minute),
	}
	engine := newLimitedEngine(t, svc, guard)
	if rec := serve(engine, registerRequest("198.51.100.7:5555", "")); rec.Code != http.StatusCreated {
		t.Fatalf("首次注册 = %d, want 201", rec.Code)
	}
	if rec := serve(engine, registerRequest("198.51.100.7:5555", "")); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("第二次注册 = %d, want 429", rec.Code)
	}
	login := serveWithAddr(engine, http.MethodPost, "/api/auth/login",
		`{"email":"a@example.com","password":"x"}`, "198.51.100.7:5555")
	if login.Code != http.StatusUnauthorized {
		t.Fatalf("注册桶打满后登录 = %d, want 401（不受注册桶影响）: %s", login.Code, login.Body.String())
	}
}

// 无可信代理时伪造 X-Forwarded-For 不换桶：同一对端第二次仍被拒。
func TestRegisterBucketIgnoresSpoofedForwardedFor(t *testing.T) {
	svc := &countingAuth{}
	guard := &ratelimit.Guard{
		IP:       mustLimiter(t, ratelimit.Quota{PerMinute: 1000, Burst: 1000}),
		Account:  mustLimiter(t, ratelimit.Quota{PerMinute: 1000, Burst: 1000}),
		Register: mustWindow(t, 1, 10*time.Minute),
	}
	engine := newLimitedEngine(t, svc, guard)
	if rec := serve(engine, registerRequest("198.51.100.7:5555", "203.0.113.1")); rec.Code != http.StatusCreated {
		t.Fatalf("首次注册 = %d, want 201: %s", rec.Code, rec.Body.String())
	}
	rec := serve(engine, registerRequest("198.51.100.7:5555", "203.0.113.2"))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("伪造新 XFF status = %d, want 429（同一对端共用桶）", rec.Code)
	}
}

// 可信对端才采信 XFF：不同客户端地址落不同桶，同一客户端仍被限。
func TestRegisterBucketUsesForwardedForFromTrustedProxy(t *testing.T) {
	svc := &countingAuth{}
	trusted, err := ratelimit.ParseTrustedProxies("127.0.0.1/32")
	if err != nil {
		t.Fatalf("ParseTrustedProxies: %v", err)
	}
	guard := &ratelimit.Guard{
		IP:       mustLimiter(t, ratelimit.Quota{PerMinute: 1000, Burst: 1000}),
		Account:  mustLimiter(t, ratelimit.Quota{PerMinute: 1000, Burst: 1000}),
		Register: mustWindow(t, 1, 10*time.Minute),
		Trusted:  trusted,
	}
	engine := newLimitedEngine(t, svc, guard)
	if rec := serve(engine, registerRequest("127.0.0.1:5555", "203.0.113.1")); rec.Code != http.StatusCreated {
		t.Fatalf("client1 首次注册 = %d, want 201: %s", rec.Code, rec.Body.String())
	}
	if rec := serve(engine, registerRequest("127.0.0.1:5555", "203.0.113.1")); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("client1 第二次注册 = %d, want 429", rec.Code)
	}
	if rec := serve(engine, registerRequest("127.0.0.1:5555", "203.0.113.2")); rec.Code != http.StatusCreated {
		t.Fatalf("client2 注册 = %d, want 201（不同客户端独立）: %s", rec.Code, rec.Body.String())
	}
}

// serveWithAddr 以指定 RemoteAddr 发一次请求。
func serveWithAddr(engine *gin.Engine, method, path, body, remoteAddr string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = remoteAddr
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	return rec
}
