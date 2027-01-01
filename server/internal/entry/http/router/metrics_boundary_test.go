package router_test

// /metrics 的来源网段边界判据：
//   - 回环、RFC1918、ULA 与链路本地来源可抓取（200）；
//   - 公网来源一律 404，且不执行指标处理器；
//   - 配可信代理时取真实客户端 IP 判定；
//   - 未配可信代理时只看直连对端，忽略 X-Forwarded-For；
//   - 白名单为空即全部拒绝（fail-closed）。

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/ratelimit"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/router"
)

func mustPrefixes(t *testing.T, raw ...string) []ratelimit.Prefix {
	t.Helper()
	out := make([]ratelimit.Prefix, 0, len(raw))
	for _, item := range raw {
		p, err := netip.ParsePrefix(item)
		if err != nil {
			t.Fatalf("ParsePrefix: %q: %v", item, err)
		}
		out = append(out, p)
	}
	return out
}

func metricsTestEngine(t *testing.T, allow []ratelimit.Prefix, trusted []ratelimit.Prefix, hits *atomic.Int64) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("metrics-ok"))
	})
	engine, err := router.New(router.Options{
		Sessions:       newStubIssuer(),
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		Metrics:        handler,
		MetricsAllow:   allow,
		TrustedProxies: trusted,
	})
	if err != nil {
		t.Fatalf("router.New: %v", err)
	}
	return engine
}

func metricsRequest(remoteAddr, forwarded string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.RemoteAddr = remoteAddr
	if forwarded != "" {
		req.Header.Set("X-Forwarded-For", forwarded)
	}
	return req
}

func TestMetricsAllowedFromLoopbackAndPrivateRanges(t *testing.T) {
	allow := mustPrefixes(t, "127.0.0.0/8", "::1/128", "10.0.0.0/8",
		"172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "fc00::/7", "fe80::/10")
	var hits atomic.Int64
	engine := metricsTestEngine(t, allow, nil, &hits)
	for _, addr := range []string{
		"127.0.0.1:47183",
		"[::1]:47183",
		"10.1.2.3:5555",
		"172.16.4.5:5555",
		"192.168.1.9:5555",
		"169.254.10.20:5555",
		"[fc00::1]:5555",
		"[fe80::1]:5555",
	} {
		rec := serve(engine, metricsRequest(addr, ""))
		if rec.Code != http.StatusOK {
			t.Fatalf("来源 %s status = %d, want 200; body=%q", addr, rec.Code, rec.Body.String())
		}
	}
	if hits.Load() != 8 {
		t.Fatalf("指标处理器执行 %d 次, want 8", hits.Load())
	}
}

func TestMetricsPublicSourceAnswers404(t *testing.T) {
	allow := mustPrefixes(t, "127.0.0.0/8", "::1/128", "10.0.0.0/8",
		"172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "fc00::/7", "fe80::/10")
	var hits atomic.Int64
	engine := metricsTestEngine(t, allow, nil, &hits)
	rec := serve(engine, metricsRequest("203.0.113.5:5555", ""))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("公网来源 status = %d, want 404; body=%q", rec.Code, rec.Body.String())
	}
	if env := decodeEnvelope(t, rec); env.Error.Code != "not_found" {
		t.Fatalf("code = %q, want not_found（不暴露存在性）", env.Error.Code)
	}
	if hits.Load() != 0 {
		t.Fatalf("公网来源仍执行了指标处理器 %d 次, want 0", hits.Load())
	}
}

func TestMetricsIgnoresForwardedForWithoutTrustedProxy(t *testing.T) {
	allow := mustPrefixes(t, "127.0.0.0/8")
	var hits atomic.Int64
	engine := metricsTestEngine(t, allow, nil, &hits)
	// 直连对端是公网，XFF 伪造成回环不得放行。
	rec := serve(engine, metricsRequest("203.0.113.5:5555", "127.0.0.1"))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("无可信代理 + 伪造 XFF status = %d, want 404", rec.Code)
	}
	if hits.Load() != 0 {
		t.Fatalf("无可信代理 + 伪造 XFF 仍执行了指标处理器: %d", hits.Load())
	}
}

func TestMetricsUsesRealClientIPBehindTrustedProxy(t *testing.T) {
	allow := mustPrefixes(t, "127.0.0.0/8", "10.0.0.0/8")
	trusted := mustPrefixes(t, "127.0.0.1/32")
	var hits atomic.Int64
	engine := metricsTestEngine(t, allow, trusted, &hits)
	if rec := serve(engine, metricsRequest("127.0.0.1:5555", "203.0.113.9")); rec.Code != http.StatusNotFound {
		t.Fatalf("可信代理 + 公网 XFF status = %d, want 404; body=%q", rec.Code, rec.Body.String())
	}
	if rec := serve(engine, metricsRequest("127.0.0.1:5555", "10.0.0.7")); rec.Code != http.StatusOK {
		t.Fatalf("可信代理 + 私网 XFF status = %d, want 200; body=%q", rec.Code, rec.Body.String())
	}
	if hits.Load() != 1 {
		t.Fatalf("指标处理器执行 %d 次, want 1（公网请求不得进入）", hits.Load())
	}
	if !strings.Contains(serve(engine, metricsRequest("127.0.0.1:5555", "10.0.0.8")).Body.String(), "metrics-ok") {
		t.Fatal("放行请求未得到指标输出")
	}
}

func TestMetricsEmptyAllowlistDeniesAll(t *testing.T) {
	var hits atomic.Int64
	engine := metricsTestEngine(t, nil, nil, &hits)
	rec := serve(engine, metricsRequest("127.0.0.1:47183", ""))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("空白名单 + 回环 status = %d, want 404（fail-closed）", rec.Code)
	}
	if hits.Load() != 0 {
		t.Fatalf("空白名单仍执行了指标处理器: %d", hits.Load())
	}
}

func TestMetricsIPv4MappedAddresses(t *testing.T) {
	allow := mustPrefixes(t, "127.0.0.0/8", "10.0.0.0/8")
	trusted := mustPrefixes(t, "10.0.0.0/8")
	var hits atomic.Int64
	engine := metricsTestEngine(t, allow, trusted, &hits)
	// 映射形式的私网可信代理 + 公网 XFF：1 必须认出代理并取 XFF，回 404。
	if rec := serve(engine, metricsRequest("[::ffff:10.0.0.5]:5555", "203.0.113.9")); rec.Code != http.StatusNotFound {
		t.Fatalf("映射代理 + 公网 XFF status = %d, want 404; body=%q", rec.Code, rec.Body.String())
	}
	if hits.Load() != 0 {
		t.Fatalf("映射代理 + 公网 XFF 仍执行了指标处理器: %d", hits.Load())
	}
	// 映射形式的私网可信代理 + 私网 XFF：放行。
	if rec := serve(engine, metricsRequest("[::ffff:10.0.0.5]:5555", "10.0.0.7")); rec.Code != http.StatusOK {
		t.Fatalf("映射代理 + 私网 XFF status = %d, want 200; body=%q", rec.Code, rec.Body.String())
	}
	// 映射回环直连：放行。
	if rec := serve(engine, metricsRequest("[::ffff:127.0.0.1]:47183", "")); rec.Code != http.StatusOK {
		t.Fatalf("映射回环直连 status = %d, want 200; body=%q", rec.Code, rec.Body.String())
	}
	// 映射公网直连：拒绝。
	if rec := serve(engine, metricsRequest("[::ffff:203.0.113.5]:5555", "")); rec.Code != http.StatusNotFound {
		t.Fatalf("映射公网直连 status = %d, want 404; body=%q", rec.Code, rec.Body.String())
	}
	if hits.Load() != 2 {
		t.Fatalf("指标处理器执行 %d 次, want 2（只有放行路径进入）", hits.Load())
	}
}
