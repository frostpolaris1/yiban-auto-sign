package router_test

// /metrics 尾斜杠、多斜杠与编码变体不泄露端点存在性：
// 不改变全局 RedirectTrailingSlash；变体直接回 404（不 301），
// 且放行来源访问正路径仍 200；其它路径的基线行为不被误伤。

import (
	"bytes"
	"encoding/json"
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

// /metrics 路径变体的 404 必须与其它路径的 404 同口径：
// 有 X-Request-Id、三项安全头、响应体 trace_id 非空且与头一致、写一条访问日志；
// 否则公网仍可借响应形状差异识别 /metrics 端点。同时确认变体不消耗限流桶/不进入处理器。
func TestMetricsVariant404MatchesOther404ResponseShape(t *testing.T) {
	gin.SetMode(gin.TestMode)
	allow := mustPrefixes(t, "127.0.0.0/8", "10.0.0.0/8")
	var hits atomic.Int64
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("metrics-ok"))
	})
	var logs bytes.Buffer
	engine, err := router.New(router.Options{
		Sessions:     newStubIssuer(),
		Logger:       slog.New(slog.NewTextHandler(&logs, nil)),
		Metrics:      handler,
		MetricsAllow: allow,
	})
	if err != nil {
		t.Fatalf("router.New: %v", err)
	}

	type shape struct {
		code            int
		hasRequestID    bool
		requestID       string
		contentTypeOpts string
		frameOptions    string
		csp             string
		referrerPolicy  string
		traceID         string
		traceMatchesID  bool
		accessLogCount  int
		accessLogStatus string
	}
	capture := func(target string) shape {
		t.Helper()
		logs.Reset()
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.RemoteAddr = "127.0.0.1:47183"
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		var env struct {
			Error struct {
				Code    string `json:"code"`
				TraceID string `json:"trace_id"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("%s body 不是 JSON 信封: %v; body=%q", target, err, rec.Body.String())
		}
		reqID := rec.Header().Get("X-Request-Id")
		lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
		accessCount := 0
		accessStatus := ""
		for _, line := range lines {
			if strings.Contains(line, `msg="http request"`) {
				accessCount++
				if strings.Contains(line, "status=404") {
					accessStatus = "404"
				}
			}
		}
		return shape{
			code:            rec.Code,
			hasRequestID:    reqID != "",
			requestID:       reqID,
			contentTypeOpts: rec.Header().Get("X-Content-Type-Options"),
			frameOptions:    rec.Header().Get("X-Frame-Options"),
			csp:             rec.Header().Get("Content-Security-Policy"),
			referrerPolicy:  rec.Header().Get("Referrer-Policy"),
			traceID:         env.Error.TraceID,
			traceMatchesID:  env.Error.TraceID != "" && env.Error.TraceID == reqID,
			accessLogCount:  accessCount,
			accessLogStatus: accessStatus,
		}
	}

	control := capture("/foo//")
	if control.code != http.StatusNotFound {
		t.Fatalf("对照 /foo// status = %d, want 404", control.code)
	}
	// 对照本身必须具备完整响应形状（证明比较基线不是空的）。
	if !control.hasRequestID || control.contentTypeOpts != "nosniff" ||
		control.frameOptions != "DENY" || control.csp == "" || control.referrerPolicy != "no-referrer" ||
		!control.traceMatchesID || control.accessLogCount != 1 || control.accessLogStatus != "404" {
		t.Fatalf("对照 /foo// 响应形状不完整: %+v", control)
	}

	targets := []string{"/metrics/", "/metrics//", "/metrics%2F%2F", "/%6dmetrics//", "/metrics/foo"}
	for _, target := range targets {
		got := capture(target)
		if got.code != http.StatusNotFound {
			t.Fatalf("%s status = %d, want 404", target, got.code)
		}
		if !got.hasRequestID {
			t.Errorf("%s 缺 X-Request-Id", target)
		}
		if got.contentTypeOpts != control.contentTypeOpts || got.frameOptions != control.frameOptions ||
			got.csp != control.csp || got.referrerPolicy != control.referrerPolicy {
			t.Errorf("%s 安全头与 /foo// 不一致: got=%+v control=%+v", target, got, control)
		}
		if !got.traceMatchesID {
			t.Errorf("%s trace_id=%q 与 X-Request-Id=%q 不一致或为空", target, got.traceID, got.requestID)
		}
		if got.accessLogCount != 1 || got.accessLogStatus != "404" {
			t.Errorf("%s 访问日志 = count %d status %q, want 1 条 status=404（日志: %s）",
				target, got.accessLogCount, got.accessLogStatus, logs.String())
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("变体与子路径调用了指标处理器 %d 次, want 0", hits.Load())
	}

	// 正路径放行/拒绝行为不变。
	loopback := metricsRequest("127.0.0.1:47183", "")
	if rec := serve(engine, loopback); rec.Code != http.StatusOK {
		t.Fatalf("/metrics 回环 status = %d, want 200; body=%q", rec.Code, rec.Body.String())
	}
	public := metricsRequest("203.0.113.5:5555", "")
	if rec := serve(engine, public); rec.Code != http.StatusNotFound {
		t.Fatalf("/metrics 公网 status = %d, want 404; body=%q", rec.Code, rec.Body.String())
	}
	if hits.Load() != 1 {
		t.Fatalf("指标处理器调用 = %d, want 1（仅回环放行）", hits.Load())
	}
}
