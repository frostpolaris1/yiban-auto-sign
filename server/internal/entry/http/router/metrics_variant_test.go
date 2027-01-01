package router_test

// /metrics 尾斜杠、多斜杠与编码变体不泄露端点存在性：
// 不改变全局 RedirectTrailingSlash；变体直接回 404（不 301），
// 且放行来源访问正路径仍 200；其它路径的基线行为不被误伤。

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/router"
)

func TestMetricsTrailingSlashAndEncodedVariantsAnswer404(t *testing.T) {
	allow := mustPrefixes(t, "127.0.0.0/8", "10.0.0.0/8")
	var hits atomic.Int64
	engine := metricsTestEngine(t, allow, nil, &hits)
	variants := []string{
		"/metrics/",
		"/metrics%2F",
		"/metrics//",
		"/metrics//?x=1",
		"/metrics%2F%2F",
		"/metrics%2f%2f",
		"/metrics/%2F",
		"/%6dmetrics//",
		"//metrics//",
	}
	for _, target := range variants {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.RemoteAddr = "127.0.0.1:47183"
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s status = %d, want 404（不 301、不泄露存在性）; Location=%q body=%q",
				target, rec.Code, rec.Header().Get("Location"), rec.Body.String())
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("变体路径调用了指标处理器 %d 次, want 0", hits.Load())
	}
	// 正路径放行不变。
	okRec := serve(engine, metricsRequest("127.0.0.1:47183", ""))
	if okRec.Code != http.StatusOK {
		t.Fatalf("/metrics 正路径 status = %d, want 200; body=%q", okRec.Code, okRec.Body.String())
	}
	if hits.Load() != 1 {
		t.Fatalf("正路径指标处理器调用 = %d, want 1", hits.Load())
	}
	// 对照：其它路径保持基线行为，不被变体守卫误伤。
	for _, path := range []string{"/healthz//", "/foo//"} {
		rec := serveWithAddr(engine, http.MethodGet, path, "", "127.0.0.1:47183")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("对照路径 %s status = %d, want 404（基线行为不变）: %s", path, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Location") != "" {
			t.Fatalf("对照路径 %s 不得被重定向: Location=%q", path, rec.Header().Get("Location"))
		}
	}
	// 全局尾斜杠重定向行为保持不变：其它路由仍按 Gin 缺省走 301。
	other := serveWithAddr(engine, http.MethodGet, "/healthz/", "", "127.0.0.1:47183")
	if other.Code != http.StatusMovedPermanently {
		t.Fatalf("/healthz/ status = %d, want 301（全局 RedirectTrailingSlash 未改）", other.Code)
	}
	if loc := other.Header().Get("Location"); loc != "/healthz" {
		t.Fatalf("/healthz/ Location = %q, want /healthz", loc)
	}
}

func TestMetricsVariantGuardInactiveWithoutMetrics(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine, err := router.New(router.Options{
		Sessions: newStubIssuer(),
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("router.New: %v", err)
	}
	for _, path := range []string{"/metrics", "/metrics/", "/metrics//"} {
		rec := serveWithAddr(engine, http.MethodGet, path, "", "127.0.0.1:47183")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("未挂指标时 %s status = %d, want 404; body=%q", path, rec.Code, rec.Body.String())
		}
	}
	// 未挂指标时不得登记 /metrics 相关路由或变体守卫。
	for _, route := range engine.Routes() {
		if strings.Contains(route.Path, "metrics") {
			t.Fatalf("未挂指标时仍登记了路由 %s %s", route.Method, route.Path)
		}
	}
	// 对照路径行为不变。
	if rec := serveWithAddr(engine, http.MethodGet, "/healthz/", "", "127.0.0.1:47183"); rec.Code != http.StatusMovedPermanently {
		t.Fatalf("/healthz/ status = %d, want 301", rec.Code)
	}
}
