package router_test

// /metrics 尾斜杠与编码变体不泄露端点存在性：
// 不改变全局 RedirectTrailingSlash，变体直接回 404（不 301），
// 且放行来源访问正路径仍 200。

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestMetricsTrailingSlashAndEncodedVariantsAnswer404(t *testing.T) {
	allow := mustPrefixes(t, "127.0.0.0/8", "10.0.0.0/8")
	var hits atomic.Int64
	engine := metricsTestEngine(t, allow, nil, &hits)
	for _, target := range []string{"/metrics/", "/metrics%2F"} {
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
	// 全局尾斜杠重定向行为保持不变：其它路由仍按 Gin 缺省走 301。
	other := serve(engine, httptest.NewRequest(http.MethodGet, "/healthz/", nil))
	if other.Code != http.StatusMovedPermanently {
		t.Fatalf("/healthz/ status = %d, want 301（全局 RedirectTrailingSlash 未改）", other.Code)
	}
}
