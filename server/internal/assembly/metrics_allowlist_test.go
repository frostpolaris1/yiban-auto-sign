package assembly

// /metrics 空白名单的配置→路由端到端判据：
// 显式空的 YIBAN_METRICS_ALLOWED_CIDRS 经 LoadFrom 得到空列表，
// 任一来源（回环/私网/公网）访问 /metrics 都是 404，指标处理器零调用。

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/config"
	coreauth "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/auth"
	ratelimit "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/ratelimit"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/router"
)

type metricTestSource map[string]string

func (m metricTestSource) Lookup(key string) (string, bool) {
	v, ok := m[key]
	return v, ok
}

type emptySessionIssuer struct{}

func (emptySessionIssuer) Issue(context.Context, coreauth.User) (coreauth.Issued, error) {
	return coreauth.Issued{}, nil
}
func (emptySessionIssuer) Resolve(context.Context, string) (coreauth.Session, error) {
	return coreauth.Session{}, coreauth.ErrNoSession
}
func (emptySessionIssuer) Revoke(context.Context, string) error           { return nil }
func (emptySessionIssuer) RevokeAllForUser(context.Context, string) error { return nil }

func TestEmptyMetricsAllowlistThroughConfigAndRouter(t *testing.T) {
	src := metricTestSource{
		"YIBAN_ENV":                   "development",
		"YIBAN_HASH_PEPPER":           "0123456789abcdef0123456789abcdef",
		"YIBAN_CREDENTIAL_KEY":        "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=",
		"YIBAN_ALLOW_NO_DB":           "1",
		"YIBAN_METRICS_ALLOWED_CIDRS": "",
	}
	cfg, err := config.LoadFrom(src)
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if cfg.MetricsAllowedCIDRs != "" {
		t.Fatalf("显式空白名单 = %q, want 空串", cfg.MetricsAllowedCIDRs)
	}
	allow, err := ratelimit.ParsePrefixes(cfg.MetricsAllowedCIDRs)
	if err != nil {
		t.Fatalf("ParsePrefixes: %v", err)
	}
	var hits atomic.Int64
	metrics := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("metrics-ok"))
	})
	gin.SetMode(gin.TestMode)
	engine, err := router.New(router.Options{
		Sessions:     emptySessionIssuer{},
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		Metrics:      metrics,
		MetricsAllow: allow,
	})
	if err != nil {
		t.Fatalf("router.New: %v", err)
	}
	for _, addr := range []string{"127.0.0.1:47183", "10.1.2.3:5555", "203.0.113.5:5555"} {
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		req.RemoteAddr = addr
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("空白名单来源 %s = %d, want 404; body=%q", addr, rec.Code, rec.Body.String())
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("空白名单仍调用指标处理器 %d 次, want 0", hits.Load())
	}
}
