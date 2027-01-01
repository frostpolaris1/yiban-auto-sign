package main

// /metrics 的真装配 e2e：Build 挂出来的端点必须无凭据可读（运维面），
// 且四组族在同一次抓取里全部可见——结算与投递走 Stack 暴露的观测句柄
// （与路由挂载同一 registry 实例，装配错开即缺行），拒绝计数走假流
// 恒拒桶，队列四水位走真库 seed。
//
// yiban provider 端点在装配里硬编码，平台真实结论无法从 cmd e2e 注入；
// 端口→业务路径的接线由 app 层单测与 assembly 镜像判据分别钉住。

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/config"
	coreclock "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	corenotify "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/notify"
	corestatus "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/status"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/signing/contract"
)

// denyOnce 是恒拒令牌桶替身：只为在真 registry 上产一条拒绝样本。
type denyOnce struct{}

func (denyOnce) Admit(string, time.Time) bool { return false }

func (denyOnce) RetryAfter(string, time.Time) time.Duration { return time.Minute }

func TestMetricsEndpointServesFourFamilies(t *testing.T) {
	// 钉死时区：装配队列查询的日界与 seed 行必须同判据。
	// 主机 LoadLocation("") 解析为 UTC 时，不钉就会差一天。
	env := newAuthEnvWith(t, func(cfg *config.Config) {
		// 取配置缺省常量，不写字面量：时区词的属主是 core/clock。
		cfg.Timezone = config.DefaultTimezone
		// /metrics 来源白名单与生产同源：手工 Config 缺省为空会按 fail-closed 全部 404。
		cfg.MetricsAllowedCIDRs = config.DefaultMetricsAllowedCIDRs
	}, nil)
	mx := env.stack.Metrics
	if mx == nil {
		t.Fatal("Stack.Metrics 未接线：装配没有把埋点集合带出来")
	}

	// 结算与投递：与生产同源的观测句柄，各驱动一笔不同维度。
	// 词值全取常量：状态词的字面量属主是 core/status 与 contract。
	mx.Settle().ObserveSettle(string(contract.OutcomeSuccess), 3*time.Second)
	mx.Settle().ObserveSettle(string(contract.OutcomeChallenge), time.Second)
	mx.Delivery().ObserveDelivery(string(corenotify.ChannelEmail), corenotify.DeliveryStatusSent, 2*time.Second)
	mx.Delivery().ObserveDelivery(string(corenotify.ChannelWebhook), corenotify.DeliveryStatusSkipped, 0)
	gate := mx.WrapRate(denyOnce{})
	if gate.Admit("eg-e2e", coreclock.System{}.Now()) {
		t.Fatal("恒拒桶不该放行")
	}
	if got := gate.RetryAfter("eg-e2e", coreclock.System{}.Now()); got != time.Minute {
		t.Fatalf("RetryAfter 未透传: %v", got)
	}

	// 队列积压：真库四态各 seed 一行，scrape 时现查。
	// 每行独占一个 school_task：(account, task, day) 有唯一约束。
	owner := env.createUser("metrics-e2e@example.com", "passw0rd!A")
	schoolID := env.scalarString(`INSERT INTO schools (code, name) VALUES ($1, $2) RETURNING id::text`,
		"mt-e2e", "Metrics E2E")
	accountID := env.scalarString(`
		INSERT INTO accounts (school_id, owner_user_id, phone)
		VALUES ($1::uuid, $2::uuid, $3) RETURNING id::text`,
		schoolID, owner.ID, "13800000001")

	now := coreclock.System{}.Now().UTC()
	day := now.In(time.FixedZone("CST", 8*3600)).Format("2006-01-02")
	seed := func(name, state, result string, attempts int, runOffset, leaseOffset time.Duration) {
		env.t.Helper()
		taskID := env.scalarString(`INSERT INTO school_tasks (school_id, name) VALUES ($1::uuid, $2) RETURNING id::text`,
			schoolID, name)
		if _, err := env.db.Exec(env.ctx, `
			INSERT INTO sign_tasks (account_id, school_task_id, day, run_at, state,
			                        attempts, result, claimed_at, lease_expires_at, updated_at)
			VALUES ($1::uuid, $2::uuid, $3::date, $4::timestamptz + $8::interval, $5::sign_task_state,
			        $6, $7,
			        CASE WHEN $5::sign_task_state = 'running' THEN $4::timestamptz END,
			        CASE WHEN $5::sign_task_state = 'running' THEN $4::timestamptz + $9::interval END,
			        $4::timestamptz)`,
			accountID, taskID, day, now, state, attempts, result,
			runOffset.String(), leaseOffset.String()); err != nil {
			env.t.Fatalf("seed %s: %v", name, err)
		}
	}
	// pending 且到期 → due；pending 且带尝试 → retrying。
	seed("mt-due", string(corestatus.TaskPending), ``, 0, -time.Hour, 0)
	seed("mt-retry", string(corestatus.TaskPending), ``, 2, 2*time.Hour, 0)
	// running 且租约未过期 → inflight。
	seed("mt-run", string(corestatus.TaskRunning), ``, 1, -time.Minute, 10*time.Minute)
	// 当日终态 → today_final。result 取结论词常量，账本与指标同词。
	seed("mt-final", string(corestatus.TaskSuccess), string(contract.OutcomeSuccess), 1, -time.Hour, 0)

	resp, raw := env.do(http.MethodGet, "/metrics", nil, nil)
	body := string(raw)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("未认证 GET /metrics = %d, want 200（publicPaths 豁免未生效？）body=%s",
			resp.StatusCode, truncate(body))
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("Content-Type = %q, want text/plain 前缀", ct)
	}
	// 期望行由常量拼装：状态词不出现在本文件的字面量里。
	wants := []string{
		fmt.Sprintf(`yiban_worker_settle_total{outcome=%q} 1`, contract.OutcomeSuccess),
		fmt.Sprintf(`yiban_worker_settle_total{outcome=%q} 1`, contract.OutcomeChallenge),
		fmt.Sprintf(`yiban_worker_settle_duration_seconds_count{outcome=%q} 1`, contract.OutcomeSuccess),
		`yiban_egress_rate_rejections_total{egress="eg-e2e"} 1`,
		fmt.Sprintf(`yiban_notify_delivery_total{channel=%q,result=%q} 1`,
			corenotify.ChannelEmail, corenotify.DeliveryStatusSent),
		fmt.Sprintf(`yiban_notify_delivery_total{channel=%q,result=%q} 1`,
			corenotify.ChannelWebhook, corenotify.DeliveryStatusSkipped),
		`yiban_queue_inflight 1`,
		`yiban_queue_due 1`,
		`yiban_queue_today_final 1`,
		`yiban_queue_retrying 1`,
	}
	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Errorf("抓取缺行 %q", want)
		}
	}
	// 队列源随 schema 生效：本用例的 seed 不得泄漏进其它 schema 的计数
	//（authEnv 每用例独立 search_path，若此处读到别人的行即为串台）。
	if strings.Contains(body, "yiban_queue_inflight 2") {
		t.Error("inflight 计数疑似跨 schema 串台")
	}
}

func truncate(s string) string {
	if len(s) > 400 {
		return s[:400] + "…"
	}
	return s
}
