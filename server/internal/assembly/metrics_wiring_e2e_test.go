package assembly

// /metrics 埋点的装配接线守卫（规则 7：门要咬接线）。
//
// 只测 adapters/metrics 与 app 端口不够：把 Build 里三条注入
// （gatedLimiter→worker、mx.Settle()→worker、mx.Delivery()→dispatcher）
// 回退成裸桶或漏掉，单元测试仍全绿，指标面静默失守。
//
// 两道判据分工：
//  1. 源钉（TestAssemblyWiresMetricsObservers）：读本包全部装配源
//     （assembly*.go，不含测试文件），钉住三条注入的正向与负向写法——
//     改回裸实例即红，无库也跑。
//  2. 运行时 e2e（TestBuildWiresMetricsObservers）：真调 Build 走全量
//     装配，只用库面路径驱动三组指标，抓 /metrics 验证。
//     缺 YIBAN_TEST_DATABASE_URL 时 SKIP；装配用独立 schema。

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	coreclock "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	corerate "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/rate"
)

// readAssemblySources 读本包全部装配源并拼接：接线行可能落在任一域文件。
// 扫不到两个以上文件即失败：空扫描不得当绿。
func readAssemblySources(t *testing.T) string {
	t.Helper()
	paths, err := filepath.Glob("assembly*.go")
	if err != nil {
		t.Fatalf("glob assembly sources: %v", err)
	}
	var b strings.Builder
	read := 0
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		b.Write(raw)
		b.WriteString("\n")
		read++
	}
	if read < 2 {
		t.Fatalf("assembly sources = %d files, want >= 2", read)
	}
	return b.String()
}

// TestAssemblyWiresMetricsObservers 钉住 Build 里的三条埋点注入。
func TestAssemblyWiresMetricsObservers(t *testing.T) {
	src := readAssemblySources(t)

	wants := []struct {
		name    string
		pattern string
	}{
		{"装饰限速器构造", `gatedLimiter\s*:=\s*mx\.WrapRate\(egressLimiter\)`},
		{"交互面收装饰限速器", `newEgressGate\(egressSvc,\s*gatedLimiter,\s*clk,\s*pausedGate\)`},
		{"worker 收装饰限速器", `limiter:\s+gatedLimiter,`},
		{"worker 收结算观察者", `settle:\s+mx\.Settle\(\),`},
		{"dispatcher 收投递观察者", `Delivery:\s+mx\.Delivery\(\),`},
	}
	for _, want := range wants {
		if !regexp.MustCompile(want.pattern).MatchString(src) {
			t.Errorf("装配接线缺失：%s（pattern %q）", want.name, want.pattern)
		}
	}

	// 负向：不得把裸限速器直接喂给任一面；观察者行必须保留。
	bads := []struct {
		name    string
		pattern string
	}{
		{"worker 收裸限速器", `limiter:\s+egressLimiter,`},
		{"交互面收裸限速器", `newEgressGate\(egressSvc,\s*egressLimiter,`},
		{"worker 结算观察者漏注入", `settle:\s+nil,`},
		{"dispatcher 投递观察者漏注入", `Delivery:\s+nil,`},
	}
	for _, bad := range bads {
		if regexp.MustCompile(bad.pattern).MatchString(src) {
			t.Errorf("装配接线回退：%s（pattern %q）", bad.name, bad.pattern)
		}
	}
}

// TestBuildWiresMetricsObservers 真调 Build 取证三组埋点。
//
// 驱动方式全部落在库面，不发平台请求：
//   - 七个账号各一条到期待办，共用唯一出口，burst=6 → 至少一笔限速拒绝；
//   - 账号不建 credentials 行 → 凭据读取即失败 → 结算 credential_invalid；
//   - 失败触发用户邮件入账，SMTP 未配置 → 投递 skipped。
//
// 三组计数只能来自 Build 的真实注入：装饰器缺失则拒绝族为 0，
// 观察者缺失则结算/投递族为 0 或缺失。
func TestBuildWiresMetricsObservers(t *testing.T) {
	dsn, _ := startupLockTestDSN(t)
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect seed: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()

	scalar := func(sql string, args ...any) string {
		t.Helper()
		var out string
		if err := conn.QueryRow(ctx, sql, args...).Scan(&out); err != nil {
			t.Fatalf("seed %q: %v", sql, err)
		}
		return out
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed %q: %v", sql, err)
		}
	}

	cfg := capacityConfig(t)
	cfg.DatabaseURL = dsn
	// 出厂速率 0.2/s：七个并发认领里第七笔必被拒（burst=6）。
	cfg.EgressRate = corerate.RateMin

	stack, err := Build(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	defer stack.Close()
	if stack.Metrics == nil {
		t.Fatal("Stack.Metrics 未接线")
	}

	userID := scalar(`INSERT INTO users (email, password_hash)
		VALUES ('metrics-wiring@example.com', 'argon2id$test') RETURNING id::text`)
	schoolID := scalar(`INSERT INTO schools (code, name)
		VALUES ('metrics-wiring', 'Metrics Wiring') RETURNING id::text`)
	// 唯一启用的出口：全部账号粘到它，共享同一令牌桶。
	egressID := scalar(`INSERT INTO egresses (identity)
		VALUES ('metrics-wiring-egress') RETURNING id::text`)
	taskID := scalar(`INSERT INTO school_tasks (school_id, name)
		VALUES ($1::uuid, 'metrics-wiring-task') RETURNING id::text`, schoolID)

	// 日界与装配同判据：config.DefaultTimezone（Asia/Shanghai）无夏令时，
	// 固定 +8 偏移与它逐日一致；时区字面量只此一处（clock.tz 门豁免面
	// 不收测试文件，故用 FixedZone 表达事实而不是再落一个时区名）。
	now := coreclock.System{}.Now()
	day := now.In(time.FixedZone("CST", 8*3600)).Format(time.DateOnly)
	// 开窗区间包住 now：窗口判定放行后才会走到出口限速与凭据。
	exec(`INSERT INTO window_cache (school_task_id, day, start_at, end_at, source)
		VALUES ($1::uuid, $2::date, $3, $4, 'platform')`,
		taskID, day, now.Add(-time.Hour), now.Add(time.Hour))

	// 七个账号各一条到期任务。账号状态必须 active（认领查询的门）。
	// 手机号运行期拼号：138 + 零填充序号，与登记块同源，不落字面量。
	for i := 1; i <= 7; i++ {
		phone := fmt.Sprintf("138000000%02d", i)
		accountID := scalar(`INSERT INTO accounts (school_id, owner_user_id, phone, status)
			VALUES ($1::uuid, $2::uuid, $3, 'active') RETURNING id::text`,
			schoolID, userID, phone)
		exec(`INSERT INTO sign_tasks (account_id, school_task_id, day, run_at)
			VALUES ($1::uuid, $2::uuid, $3::date, $4)`,
			accountID, taskID, day, now.Add(-time.Minute))
	}

	if _, err := stack.Worker.Step(ctx, 7); err != nil {
		t.Fatalf("Step: %v", err)
	}

	rec := httptest.NewRecorder()
	stack.Metrics.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("scrape = %d, want 200", rec.Code)
	}
	body := rec.Body.String()

	if got := sampleValue(t, body, `yiban_worker_settle_total{outcome="credential_invalid"}`); got < 1 {
		t.Errorf("结算埋点未接线：credential_invalid = %v, want ≥1", got)
	}
	if got := sampleValue(t, body, "yiban_worker_settle_duration_seconds_count{outcome=\"credential_invalid\"}"); got < 1 {
		t.Errorf("结算耗时未接线：credential_invalid count = %v, want ≥1", got)
	}
	if got := sampleValue(t, body, `yiban_egress_rate_rejections_total{egress="`+egressID+`"}`); got < 1 {
		t.Errorf("限速拒绝未接线：egress=%s = %v, want ≥1", egressID, got)
	}
	if got := sampleValue(t, body, `yiban_notify_delivery_total{channel="email",result="skipped"}`); got < 1 {
		t.Errorf("投递埋点未接线：email/skipped = %v, want ≥1", got)
	}
	// Step(ctx, 7) 认领恰好 7 条，达到 limit 为满批：只记一笔 full 样本。
	if got := sampleValue(t, body, `yiban_worker_batch_duration_seconds_count{fill="full"}`); got != 1 {
		t.Errorf("批次耗时未接线：fill=full count = %v, want 1", got)
	}
}

// sampleValue 读 Prometheus 文本里某条样本的值。缺样本即判失败：
// 负向空间的断言不能把「族不存在」读成 0 后放过。
func sampleValue(t *testing.T, body, sample string) float64 {
	t.Helper()
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, sample+" ") {
			continue
		}
		value, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(line, sample+" ")), 64)
		if err != nil {
			t.Fatalf("sample %q 值不可解析: %v", sample, err)
		}
		return value
	}
	t.Fatalf("抓取缺样本 %q", sample)
	return 0
}
