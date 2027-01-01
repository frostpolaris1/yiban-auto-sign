package assembly

// Run 的「一次装配」不变量 e2e。
//
// # 功能
// 按生产入口启动进程，短延时后取消 ctx 模拟 SIGTERM。
// 断言一次 Run 只装配一次：
//   1. buildStack 计数恰为 1（结构性断言）；
//   2. 「无数据库」警告只打一次（行为断言，不看走哪条调用路径）。
// 双装配会让执行循环与 HTTP 各持一份 Stack：worker 事件进第一份 broker，
// SSE 订阅第二份，管理员永远收不到任务事件。
//
// # 口径
// 无数据库启动：不连真库、不占固定端口（HTTPAddr=127.0.0.1:0）。
// t.Setenv 与包级接缝替换互斥并行：本文件不调 t.Parallel。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/config"
	turnstileadapter "github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/turnstile"
	appsettings "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/settings"
	appworker "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/worker"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
)

// countingHandler 记录全部日志消息，供重复装配断言使用。
type countingHandler struct {
	mu   sync.Mutex
	msgs []string
}

func (h *countingHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *countingHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.msgs = append(h.msgs, r.Message)
	return nil
}

func (h *countingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *countingHandler) WithGroup(string) slog.Handler { return h }

// count 返回含 sub 的消息条数。
func (h *countingHandler) count(sub string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, m := range h.msgs {
		if strings.Contains(m, sub) {
			n++
		}
	}
	return n
}

// recordHandler 保留每条日志的级别与字段，供容量启动日志断言。
type recordHandler struct {
	mu      sync.Mutex
	records []map[string]any
}

func (h *recordHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *recordHandler) Handle(_ context.Context, r slog.Record) error {
	m := map[string]any{"level": r.Level.String(), "msg": r.Message}
	r.Attrs(func(a slog.Attr) bool {
		m[a.Key] = a.Value.Any()
		return true
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, m)
	return nil
}

func (h *recordHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *recordHandler) WithGroup(string) slog.Handler { return h }

// event 返回第一条 event 字段等于 name 的记录。
func (h *recordHandler) event(name string) map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, rec := range h.records {
		if rec["event"] == name {
			return rec
		}
	}
	return nil
}

// warnEvents 统计指定 event 的 WARN 条数。
func (h *recordHandler) warnEvents(name string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, rec := range h.records {
		if rec["level"] == slog.LevelWarn.String() && rec["event"] == name {
			n++
		}
	}
	return n
}

// capacityConfig 是最小可启动配置；容量字段由各测试覆盖。
func capacityConfig(t *testing.T) *config.Config {
	t.Helper()
	return &config.Config{
		Env:           "test",
		HTTPAddr:      "127.0.0.1:0",
		Timezone:      config.DefaultTimezone,
		DatabaseURL:   "",
		HashPepper:    []byte("0123456789abcdef0123456789abcdef"),
		CredentialKey: make([]byte, 32),
		PhotoDir:      t.TempDir(),
		Workers:       4,
		AvgAttempt:    3 * time.Second,
		EgressRate:    1,
		EdgeFront:     60 * time.Second,
		EdgeBack:      60 * time.Second,
	}
}

func wantRecordInt(t *testing.T, rec map[string]any, key string, want int) {
	t.Helper()
	got, ok := rec[key]
	if !ok {
		t.Fatalf("日志缺字段 %s：%v", key, rec)
	}
	switch v := got.(type) {
	case int:
		if v != want {
			t.Fatalf("%s = %d, want %d", key, v, want)
		}
	case int64:
		if v != int64(want) {
			t.Fatalf("%s = %d, want %d", key, v, want)
		}
	default:
		t.Fatalf("%s 类型 = %T, want 整数", key, got)
	}
}

func TestRunAssemblesOnce(t *testing.T) {
	t.Setenv("YIBAN_ENV", "test")
	t.Setenv("YIBAN_HTTP_ADDR", "127.0.0.1:0")
	t.Setenv("YIBAN_DATABASE_URL", "")
	t.Setenv("YIBAN_ALLOW_NO_DB", "1")
	t.Setenv("YIBAN_HASH_PEPPER", "0123456789abcdef0123456789abcdef")
	t.Setenv("YIBAN_CREDENTIAL_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	t.Setenv("YIBAN_PHOTO_DIR", t.TempDir())

	var calls int32
	orig := buildStack
	buildStack = func(cfg *config.Config, logger *slog.Logger) (*Stack, error) {
		atomic.AddInt32(&calls, 1)
		return orig(cfg, logger)
	}
	t.Cleanup(func() { buildStack = orig })

	handler := &countingHandler{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, slog.New(handler)) }()

	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run 返回错误: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("ctx 取消后 Run 未返回")
	}

	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("栈装配次数 = %d，want 1（0=未经单装配接缝，>1=双装配）", got)
	}
	// 「无数据库」警告由 Build 打印；双装配必然打两遍。
	// 该断言不看调用路径，接缝被绕过也能抓住。
	const warn = "YIBAN_DATABASE_URL is empty"
	if got := handler.count(warn); got != 2 {
		t.Fatalf("「%s」警告 %d 条，want 2（Build 打两条不同警告各一次：auth 一条、501 一条）", warn, got)
	}
	if got := handler.count("auth endpoints are disabled"); got != 1 {
		t.Fatalf("认证禁用警告 %d 条，want 1：一次 Run 只允许一次装配", got)
	}
}

// 默认窗口扣除两端各 60 秒，每轮执行 3 秒并等待 2 秒。
func TestBuildLogsConfiguredDailyCapacity(t *testing.T) {
	h := &recordHandler{}
	stack, err := Build(capacityConfig(t), slog.New(h))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	defer stack.Close()

	info := h.event("assembly.capacity_configured")
	if info == nil {
		t.Fatalf("缺启动容量 Info 日志：%v", h.records)
	}
	wantRecordInt(t, info, "workers", 4)
	wantRecordInt(t, info, "duration_ms", 3000)
	wantRecordInt(t, info, "window_s", 4680)
	wantRecordInt(t, info, "capacity", 2995)
	if got := info["binding"]; got != "workers" {
		t.Fatalf("binding = %v, want workers（4/5 低于 rate=1）", got)
	}
	if _, ok := info["rate"]; !ok {
		t.Fatalf("Info 缺 rate：%v", info)
	}
	if _, ok := info["util"]; !ok {
		t.Fatalf("Info 缺 util：%v", info)
	}
	if got := h.warnEvents("assembly.capacity_rate_bound"); got != 0 {
		t.Fatalf("默认 4 worker 不得触发超配 Warn，got %d", got)
	}
}

// worker 数明显超过 rate×轮次耗时拐点时，加 worker 不再增窗口容量：Warn 指向 rate。
func TestBuildWarnsWhenWorkersFarAboveRateKnee(t *testing.T) {
	cfg := capacityConfig(t)
	cfg.Workers = 11
	h := &recordHandler{}
	stack, err := Build(cfg, slog.New(h))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	defer stack.Close()

	warn := h.event("assembly.capacity_rate_bound")
	if warn == nil {
		t.Fatalf("11 worker / rate 1 / avg 3s 必须 Warn：%v", h.records)
	}
	wantRecordInt(t, warn, "workers", 11)
}

// 每轮 5 秒、出口每秒 1 次，超过拐点两倍才告警。
func TestBuildCapacityRateBoundWarnStrictlyAboveKnee(t *testing.T) {
	for _, tc := range []struct {
		name    string
		workers int
		want    bool
	}{
		{name: "at_threshold_10", workers: 10, want: false},
		{name: "above_threshold_11", workers: 11, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := capacityConfig(t)
			cfg.Workers = tc.workers
			h := &recordHandler{}
			stack, err := Build(cfg, slog.New(h))
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			defer stack.Close()

			info := h.event("assembly.capacity_configured")
			if info == nil {
				t.Fatalf("缺启动容量 Info：%v", h.records)
			}
			wantRecordInt(t, info, "workers", tc.workers)

			got := h.warnEvents("assembly.capacity_rate_bound")
			if !tc.want {
				if got != 0 {
					t.Fatalf("%d worker 恰在拐点，不得告警，got %d 条", tc.workers, got)
				}
				return
			}
			if got != 1 {
				t.Fatalf("%d worker 已超过拐点，必须恰好 1 条 Warn，got %d", tc.workers, got)
			}
			warn := h.event("assembly.capacity_rate_bound")
			if warn == nil {
				t.Fatalf("缺 rate_bound Warn：%v", h.records)
			}
			wantRecordInt(t, warn, "workers", tc.workers)
		})
	}
}

// TestBuildWithoutDatabaseServesHealthz 是装配冒烟。
// 无数据库是受支持的启动形态：Engine 必须可用、Worker 必须为 nil、
// Close 可重复调用不 panic，且 /healthz 应答 200。
func TestBuildWithoutDatabaseServesHealthz(t *testing.T) {
	cfg := &config.Config{
		Env:           "test",
		HTTPAddr:      "127.0.0.1:0",
		Timezone:      config.DefaultTimezone,
		DatabaseURL:   "",
		HashPepper:    []byte("0123456789abcdef0123456789abcdef"),
		CredentialKey: make([]byte, 32),
		PhotoDir:      t.TempDir(),
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	stack, err := Build(cfg, logger)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if stack == nil {
		t.Fatal("Build 返回 nil Stack")
	}
	if stack.Engine == nil {
		t.Fatal("Engine 不得为 nil：无数据库时认证端点回 501，但路由必须存在")
	}
	if stack.Worker != nil {
		t.Fatal("无数据库时 Worker 必须为 nil（执行循环无库可跑）")
	}
	if stack.Close == nil {
		t.Fatal("Close 不得为 nil")
	}

	srv := httptest.NewServer(stack.Engine)
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/healthz = %d, want 200", resp.StatusCode)
	}
	var body struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode healthz: %v", err)
	}
	if body.Status != "ok" {
		t.Fatalf("healthz status = %q, want ok", body.Status)
	}

	// Close 幂等：srv.Shutdown 与显式收尾都会调它。
	stack.Close()
	stack.Close()
}

// fakeLoop 是执行循环替身：只记录 Run 有没有启动和停止它。
type fakeLoop struct {
	started bool
	stopped bool
}

func (f *fakeLoop) Start() error { f.started = true; return nil }

func (f *fakeLoop) Stop(context.Context) (int64, error) {
	f.stopped = true
	return 0, nil
}

func (f *fakeLoop) Err() error { return nil }

// TestRunStartsAndStopsWorkerLoop 钉住 Run 的启动块。
// 删掉 `if stack.Worker != nil` 整块时，假循环收不到 Start/Stop，本测红。
// 装配用假 Stack：Worker 非 nil 但方法不会被调用（假循环不碰它）。
func TestRunStartsAndStopsWorkerLoop(t *testing.T) {
	t.Setenv("YIBAN_ENV", "test")
	t.Setenv("YIBAN_HTTP_ADDR", "127.0.0.1:0")
	t.Setenv("YIBAN_DATABASE_URL", "")
	t.Setenv("YIBAN_ALLOW_NO_DB", "1")
	t.Setenv("YIBAN_HASH_PEPPER", "0123456789abcdef0123456789abcdef")
	t.Setenv("YIBAN_CREDENTIAL_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	t.Setenv("YIBAN_PHOTO_DIR", t.TempDir())

	fake := &fakeLoop{}
	origLoop, origBuild := newLoop, buildStack
	newLoop = func(*Stack, time.Duration, int) loopHandle { return fake }
	buildStack = func(*config.Config, *slog.Logger) (*Stack, error) {
		return &Stack{
			Engine: http.NewServeMux(),
			Worker: &appworker.Service{},
			Close:  func() {},
		}, nil
	}
	t.Cleanup(func() { newLoop, buildStack = origLoop, origBuild })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, slog.New(slog.NewTextHandler(io.Discard, nil))) }()

	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run 返回错误: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("ctx 取消后 Run 未返回")
	}
	if !fake.started {
		t.Fatal("Run 必须启动执行循环：Worker 非 nil 时删掉启动块会静默无循环")
	}
	if !fake.stopped {
		t.Fatal("ctx 结束后 Run 必须停止执行循环")
	}
}

// TestRunClosesPoolAfterWorkerDrain 钉住 Run 的停机顺序。
//
// 不变式：连接池不得在 worker 在飞结算完成前关闭。
// 旧形状 srv.RegisterOnShutdown(stack.Close) 让 srv.Shutdown 与 loop.Stop
// 并行关池：CountRunning 报 closed pool，在飞清零失败。
// 本测走 Run 的真实收尾路径（ctx 取消），用协调通道把竞态变成确定性判据：
//   - 修复后：Stop 等 100ms 仍未见关池 → sawClosed=false，收尾后才关池；
//   - 旧形状：Shutdown 立刻并行关池 → Stop 期间看到关池 → 红。
func TestRunClosesPoolAfterWorkerDrain(t *testing.T) {
	t.Setenv("YIBAN_ENV", "test")
	t.Setenv("YIBAN_HTTP_ADDR", "127.0.0.1:0")
	t.Setenv("YIBAN_DATABASE_URL", "")
	t.Setenv("YIBAN_ALLOW_NO_DB", "1")
	t.Setenv("YIBAN_HASH_PEPPER", "0123456789abcdef0123456789abcdef")
	t.Setenv("YIBAN_CREDENTIAL_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	t.Setenv("YIBAN_PHOTO_DIR", t.TempDir())

	var closed atomic.Bool
	closedCh := make(chan struct{})
	loop := &closeWatchingLoop{closedCh: closedCh}
	origLoop, origBuild := newLoop, buildStack
	newLoop = func(*Stack, time.Duration, int) loopHandle { return loop }
	buildStack = func(*config.Config, *slog.Logger) (*Stack, error) {
		return &Stack{
			Engine: http.NewServeMux(),
			Worker: &appworker.Service{},
			Close: func() {
				if closed.CompareAndSwap(false, true) {
					close(closedCh)
				}
			},
		}, nil
	}
	t.Cleanup(func() { newLoop, buildStack = origLoop, origBuild })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, slog.New(slog.NewTextHandler(io.Discard, nil))) }()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run 返回错误: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("ctx 取消后 Run 未返回")
	}
	if loop.sawClosed.Load() {
		t.Fatal("连接池在 worker 结算完成前被关闭：CountRunning 会报 closed pool")
	}
	if !closed.Load() {
		t.Fatal("Run 收尾后必须关闭连接池")
	}
}

// closeWatchingLoop 在 Stop 期间观察连接池是否被关闭（最多 100ms）。
type closeWatchingLoop struct {
	closedCh  <-chan struct{}
	sawClosed atomic.Bool
}

func (l *closeWatchingLoop) Start() error { return nil }

func (l *closeWatchingLoop) Stop(context.Context) (int64, error) {
	select {
	case <-l.closedCh:
		l.sawClosed.Store(true)
	case <-time.After(100 * time.Millisecond):
	}
	return 0, nil
}

func (l *closeWatchingLoop) Err() error { return nil }

// TestNewServerClosesPoolOnHTTPShutdown 钉住 NewServer 的既有契约：
// 调用方没有显式收尾，Shutdown 必须释放连接池。
func TestNewServerClosesPoolOnHTTPShutdown(t *testing.T) {
	var closed atomic.Bool
	stack := &Stack{Engine: http.NewServeMux(), Close: func() { closed.Store(true) }}
	srv := newServerFromStack(&config.Config{HTTPAddr: "127.0.0.1:0"}, stack, true)
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	// Shutdown 用 goroutine 跑 onShutdown，给它一个调度窗口。
	// 时刻必须走 clock 包：canonical 的 clock.now 规则管到 _test.go，
	// `server/scripts/verify.sh` 会以 -tests 跑该门。
	clk := clock.System{}
	deadline := clk.Now().Add(time.Second)
	for !closed.Load() && clk.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !closed.Load() {
		t.Fatal("NewServer 的 server 在 Shutdown 后必须释放连接池")
	}
}

// TestRosterEntriesOnlyServerScope 钉住设置页的 scope 边界。
// scope=cli 的键（backup 口令、迁移旧钥、bench DSN）只服务运维 CLI，
// 列进 GET /api/admin/settings 会把运维工具的密钥位暴露给管理员界面。
func TestRosterEntriesOnlyServerScope(t *testing.T) {
	entries, err := config.Registry()
	if err != nil {
		t.Fatalf("Registry: %v", err)
	}
	out := rosterEntries(entries)
	byKey := map[string]bool{}
	for _, entry := range out {
		byKey[entry.Key] = true
	}
	cli := []string{"YIBAN_BACKUP_PASSPHRASE", "YIBAN_LEGACY_ACCOUNTS_KEY", "YIBAN_TEST_DATABASE_URL"}
	for _, key := range cli {
		if byKey[key] {
			t.Fatalf("scope=cli 的 %s 不得进入设置名册", key)
		}
	}
	server, _, err := countScope(entries)
	if err != nil {
		t.Fatalf("countScope: %v", err)
	}
	if len(out) != server {
		t.Fatalf("rosterEntries = %d 条，want 全部 %d 条 scope=server", len(out), server)
	}
	if len(out) == 0 {
		t.Fatal("设置名册为空——过滤面塌了即拒判")
	}
}

// countScope 数名册里 scope=server 的条目数（本文件用，不进生产代码）。
func countScope(entries []config.RegistryEntry) (int, int, error) {
	server, cli := 0, 0
	for _, entry := range entries {
		switch entry.Scope {
		case config.ScopeServer:
			server++
		case config.ScopeCLI:
			cli++
		default:
			return 0, 0, fmt.Errorf("unknown scope %q", entry.Scope)
		}
	}
	return server, cli, nil
}

// TestScheduleEnvFromConfig 钉住名册 3 枚可写调度键的 env vs default 来源识别口径。
func TestScheduleEnvFromConfig(t *testing.T) {
	cfg := &config.Config{
		EdgeFront:     30 * time.Second,
		EdgeBack:      60 * time.Second,
		AllowTimePref: true,
	}
	got := scheduleEnvFromConfig(cfg, configMapSource{
		"YIBAN_WINDOW_EDGE_FRONT_SEC": "30",
		"YIBAN_ALLOW_TIME_PREF":       "true",
	})
	if got.EdgeFrontSec.Value != 30 || got.EdgeFrontSec.Source != appsettings.ScheduleSourceEnv {
		t.Fatalf("EdgeFrontSec = %+v, want 30/env", got.EdgeFrontSec)
	}
	if got.EdgeBackSec.Value != 60 || got.EdgeBackSec.Source != appsettings.ScheduleSourceDefault {
		t.Fatalf("EdgeBackSec = %+v, want 60/default", got.EdgeBackSec)
	}
	if !got.AllowTimePref.Value || got.AllowTimePref.Source != appsettings.ScheduleSourceEnv {
		t.Fatalf("AllowTimePref = %+v, want true/env", got.AllowTimePref)
	}
}

// 人机验证装配的传参：私钥与两个可选的令牌绑定期望同源进校验器，
// 回执主机名不符按「令牌不合格」处理，不是服务不可达。
// 本测试只钉 newHumanVerifier 的传参；Build 的 humanOn 分支当前无单测
// 覆盖，只有启动路径实际走到，不要把它算作已测。
func TestNewHumanVerifierWiresTokenBindings(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"success":true,"hostname":"other.example","action":"register"}`))
	}))
	defer srv.Close()

	human, siteKey, err := newHumanVerifier(&config.Config{
		TurnstileSiteKey:          "site-key",
		TurnstileSecret:           "secret",
		TurnstileExpectedHostname: "reg.example",
		TurnstileExpectedAction:   "register",
	})
	if err != nil {
		t.Fatalf("newHumanVerifier: %v", err)
	}
	if siteKey != "site-key" {
		t.Fatalf("site key = %q, want the configured key", siteKey)
	}
	verifier, ok := human.(*turnstileadapter.Verifier)
	if !ok {
		t.Fatalf("human verifier = %T, want *turnstile.Verifier", human)
	}
	verifier.Endpoint = srv.URL
	passed, codes, verr := verifier.Verify(context.Background(), "token", "")
	if verr != nil {
		t.Fatalf("binding mismatch must be a token verdict, not an availability error: %v", verr)
	}
	if passed || len(codes) != 1 || codes[0] != "hostname-mismatch" {
		t.Fatalf("Verify = (%v, %v), want a hostname mismatch", passed, codes)
	}
}

type configMapSource map[string]string

func (m configMapSource) Lookup(key string) (string, bool) {
	v, ok := m[key]
	return v, ok
}

// Gin 运行模式按现有环境模型定型：staging/production 用 release，
// 生产启动不得把整张路由表打印到 stdout；test 用 test，development 用 debug。
func TestBuildSetsGinModeByEnvironment(t *testing.T) {
	cases := []struct {
		env       string
		wantMode  string
		wantDebug bool
	}{
		{"production", gin.ReleaseMode, false},
		{"staging", gin.ReleaseMode, false},
		{"test", gin.TestMode, false},
		{"development", gin.DebugMode, true},
	}
	for _, tc := range cases {
		t.Run(tc.env, func(t *testing.T) {
			cfg := capacityConfig(t)
			cfg.Env = tc.env
			if tc.env == "production" {
				cfg.RateLimitEnabled = true
				cfg.RateIPPerMin, cfg.RateIPBurst = 60, 10
				cfg.RateAccountPerMin, cfg.RateAccountBurst = 30, 5
				cfg.RateCreatePerMin, cfg.RateCreateBurst = 10, 3
				// 导出桶开启时额度必须为正；注册桶上限为 0 即关闭，可不填。
				cfg.RateExportPerMin, cfg.RateExportBurst = 6, 2
			}
			gin.SetMode(gin.DebugMode)
			var out bytes.Buffer
			origWriter := gin.DefaultWriter
			gin.DefaultWriter = &out
			t.Cleanup(func() { gin.DefaultWriter = origWriter })

			stack, err := Build(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			defer stack.Close()
			if gin.Mode() != tc.wantMode {
				t.Fatalf("gin mode = %q, want %q", gin.Mode(), tc.wantMode)
			}
			hasRoutes := strings.Contains(out.String(), "[GIN-debug]")
			if hasRoutes != tc.wantDebug {
				t.Fatalf("route debug output present = %v, want %v; output=%q",
					hasRoutes, tc.wantDebug, out.String())
			}
		})
	}
}
