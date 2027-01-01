package pg_test

// 容量缩容的端到端判据（P0-1）。
//
// 判据：先按容量 80 建 64 行，再把容量降到 32 重建——库里 pending 恰 32 行，
// 另 32 行落 skipped(capacity_released)，ClaimDue 只领到 32 行。
// 这是「缩容后仍全量签」缺陷的回归门：只测 helper 不够，必须打真实
// Build → 事务 → 认领的整条接线。

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/pg"
	appschedule "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/schedule"
	coreschedule "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/schedule"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/signing/contract"
)

// fixedWindowDiscoverer 是计划构建的平台窗口替身：固定窗口，零网络。
type fixedWindowDiscoverer struct {
	window contract.Window
}

func (d fixedWindowDiscoverer) DiscoverWindow(context.Context, string) (contract.Window, error) {
	return d.window, nil
}

func TestBuildCapacityShrinkReleasesExcessRows(t *testing.T) {
	e := newEnv(t)
	school := e.createSchool("sched-shrink")
	taskID, err := e.sched.CreateSchoolTask(e.ctx, school.ID, "晨间签到")
	if err != nil {
		t.Fatalf("create school task: %v", err)
	}
	const demand = 64
	for i := 0; i < demand; i++ {
		owner := e.createUser(fmt.Sprintf("shrink-%d@example.com", i))
		acct := e.createAccount(school.ID, owner.ID, fmt.Sprintf("138%08d", i))
		if _, err := e.db.Exec(e.ctx,
			"UPDATE accounts SET status = 'active' WHERE id = $1::uuid", acct.ID); err != nil {
			t.Fatalf("activate account %d: %v", i, err)
		}
	}

	loc := time.FixedZone("CST", 8*3600)
	day := "2026-10-29"
	start := time.Date(2026, 10, 29, 6, 30, 0, 0, loc)
	end := start.Add(80 * time.Minute)
	svc, err := appschedule.NewService(appschedule.Deps{
		Windows:  e.sched,
		Plans:    e.sched,
		Accounts: e.sched,
		Tx:       e.db,
		Audit:    e.audits,
		Discover: fixedWindowDiscoverer{window: contract.Window{
			Start: start, End: end, Source: contract.WindowPlatform,
		}},
	})
	if err != nil {
		t.Fatalf("new schedule service: %v", err)
	}
	in := appschedule.Input{
		SchoolID: school.ID, SchoolTaskID: taskID, Day: day, Location: loc,
		Workers: 1, Avg: 60 * time.Second, Rate: 1, Util: 1.0,
		SlotsPerSlice: 10,
	}
	if _, err := svc.Build(e.ctx, in); err != nil {
		t.Fatalf("first build: %v", err)
	}
	if got := e.scalarInt(`SELECT count(*) FROM sign_tasks
		WHERE school_task_id = $1::uuid AND day = $2::date AND state = 'pending'`,
		taskID, day); got != demand {
		t.Fatalf("first build pending = %d, want %d", got, demand)
	}
	if got := e.scalarInt(`SELECT count(*) FROM audit_logs WHERE action = 'schedule.plan_build'`); got != 1 {
		t.Fatalf("schedule.plan_build audit rows = %d, want 1", got)
	}

	in.Util = 0.4 // 容量 32
	if _, err := svc.Build(e.ctx, in); err != nil {
		t.Fatalf("shrink build: %v", err)
	}
	if got := e.scalarInt(`SELECT count(*) FROM sign_tasks
		WHERE school_task_id = $1::uuid AND day = $2::date AND state = 'pending'`,
		taskID, day); got != 32 {
		t.Fatalf("after shrink pending = %d, want 32", got)
	}
	if got := e.scalarInt(`SELECT count(*) FROM sign_tasks
		WHERE school_task_id = $1::uuid AND day = $2::date
		  AND state = 'skipped' AND result = 'capacity_released'`,
		taskID, day); got != 32 {
		t.Fatalf("capacity_released rows = %d, want 32", got)
	}

	claimed, err := e.sched.ClaimDue(e.ctx, end.Add(time.Minute), day, 100)
	if err != nil {
		t.Fatalf("claim due: %v", err)
	}
	if len(claimed) != 32 {
		t.Fatalf("claimed = %d, want 32（超容量行不得再被认领）", len(claimed))
	}
}

// 容量回升只复活 capacity_released，且复活行 result 清空（N1/N3）。
// 把 ReviveCapacityReleased 的 `AND result = 'capacity_released'` 删掉时，
// window_closed 行会被误复活，本用例红。
func TestBuildCapacityRecoveryRevivesOnlyCapacityReleased(t *testing.T) {
	e := newEnv(t)
	school := e.createSchool("sched-revive")
	taskID, err := e.sched.CreateSchoolTask(e.ctx, school.ID, "晨间签到")
	if err != nil {
		t.Fatalf("create school task: %v", err)
	}
	const demand = 64
	for i := 0; i < demand; i++ {
		owner := e.createUser(fmt.Sprintf("revive-%d@example.com", i))
		acct := e.createAccount(school.ID, owner.ID, fmt.Sprintf("138%08d", 10000100+i))
		if _, err := e.db.Exec(e.ctx,
			"UPDATE accounts SET status = 'active' WHERE id = $1::uuid", acct.ID); err != nil {
			t.Fatalf("activate account %d: %v", i, err)
		}
	}
	windowOwner := e.createUser("revive-window@example.com")
	windowAcct := e.createAccount(school.ID, windowOwner.ID, "13800099999")
	if _, err := e.db.Exec(e.ctx,
		"UPDATE accounts SET status = 'active' WHERE id = $1::uuid", windowAcct.ID); err != nil {
		t.Fatalf("activate window account: %v", err)
	}

	loc := time.FixedZone("CST", 8*3600)
	day := "2026-10-29"
	start := time.Date(2026, 10, 29, 6, 30, 0, 0, loc)
	end := start.Add(80 * time.Minute)
	svc, err := appschedule.NewService(appschedule.Deps{
		Windows:  e.sched,
		Plans:    e.sched,
		Accounts: e.sched,
		Tx:       e.db,
		Audit:    e.audits,
		Discover: fixedWindowDiscoverer{window: contract.Window{
			Start: start, End: end, Source: contract.WindowPlatform,
		}},
	})
	if err != nil {
		t.Fatalf("new schedule service: %v", err)
	}
	in := appschedule.Input{
		SchoolID: school.ID, SchoolTaskID: taskID, Day: day, Location: loc,
		Workers: 1, Avg: 60 * time.Second, Rate: 1, Util: 1.0,
		SlotsPerSlice: 10,
	}
	if _, err := svc.Build(e.ctx, in); err != nil {
		t.Fatalf("first build: %v", err)
	}
	in.Util = 0.4 // 容量 32：32 行被释放
	if _, err := svc.Build(e.ctx, in); err != nil {
		t.Fatalf("shrink build: %v", err)
	}

	// 造一条 window_closed：先插行、落结论，再停用账号，避免重建把它当需求。
	if _, err := e.sched.InsertPlan(e.ctx, []coreschedule.PlanRow{{
		AccountID: windowAcct.ID, SchoolTaskID: taskID, Day: day, RunAt: start,
	}}); err != nil {
		t.Fatalf("insert window row: %v", err)
	}
	if _, err := e.sched.SkipPlanRows(e.ctx, taskID, day, []string{windowAcct.ID}, "window_closed"); err != nil {
		t.Fatalf("skip window row: %v", err)
	}
	if _, err := e.db.Exec(e.ctx,
		"UPDATE accounts SET status = 'paused_admin' WHERE id = $1::uuid", windowAcct.ID); err != nil {
		t.Fatalf("pause window account: %v", err)
	}

	in.Util = 1.0 // 容量回到 80：32 行复活
	if _, err := svc.Build(e.ctx, in); err != nil {
		t.Fatalf("recovery build: %v", err)
	}

	if got := e.scalarInt(`SELECT count(*) FROM sign_tasks
		WHERE school_task_id = $1::uuid AND day = $2::date
		  AND state = 'pending' AND result = ''`, taskID, day); got != demand {
		t.Fatalf("pending with empty result = %d, want %d（复活行 result 必须清空）", got, demand)
	}
	if got := e.scalarInt(`SELECT count(*) FROM sign_tasks
		WHERE school_task_id = $1::uuid AND day = $2::date
		  AND state = 'pending' AND result = 'capacity_released'`, taskID, day); got != 0 {
		t.Fatalf("pending with capacity_released = %d, want 0", got)
	}
	if got := e.scalarInt(`SELECT count(*) FROM sign_tasks
		WHERE school_task_id = $1::uuid AND day = $2::date
		  AND state = 'skipped' AND result = 'window_closed'`, taskID, day); got != 1 {
		t.Fatalf("window_closed rows = %d, want 1（不得被回升误复活）", got)
	}
}

// 多出口容量口径（批 7，F1 修复）：
// N = 「已绑定且启用」的出口行数，不是 enabled 全量。
//
// 粘性绑定下，零绑定的新行不承载账号；提前计容会让计划不截行，
// 存量账号仍挤在原行，窗口尾静默 window_closed。
// 判据走真实 CountUsable → Build → 事务 → capacity_released 整条接线：
//  1. 插两行启用但零绑定 → 计 0，回退单出口（120），截 30 行；
//  2. 绑定到两行（另一行停用也绑一条）→ 计 2（停用不计数），240 全落库；
//  3. 解绑到 0 行 → 计 0，回退单出口，重建再截 30 行。
func TestBuildCapacityCountsBoundEnabledEgressRows(t *testing.T) {
	e := newEnv(t)
	school := e.createSchool("sched-multi-egress")
	taskID, err := e.sched.CreateSchoolTask(e.ctx, school.ID, "晨间签到")
	if err != nil {
		t.Fatalf("create school task: %v", err)
	}
	const demand = 150
	owner := e.createUser("multi-egress-owner@example.com")
	accountIDs := make([]string, 0, demand)
	for i := 0; i < demand; i++ {
		id, err := e.db.QueryString(e.ctx, `
			INSERT INTO accounts (school_id, owner_user_id, phone, status)
			VALUES ($1::uuid, $2::uuid, $3, 'active') RETURNING id::text`,
			school.ID, owner.ID, fmt.Sprintf("139%08d", i))
		if err != nil {
			t.Fatalf("insert active account %d: %v", i, err)
		}
		accountIDs = append(accountIDs, id)
	}
	egOne := e.seedEgress("https://eg-one.example", true)
	egTwo := e.seedEgress("https://eg-two.example", true)
	egDisabled := e.seedEgress("https://eg-disabled.example", false)

	// 已绑定且启用的计数：绑到停用行不计数。
	bind := func(accountID, egressID string) {
		if _, err := e.db.Exec(e.ctx,
			`INSERT INTO account_egress (account_id, egress_id) VALUES ($1::uuid, $2::uuid)`,
			accountID, egressID); err != nil {
			t.Fatalf("bind %s -> %s: %v", accountID, egressID, err)
		}
	}

	repo := pg.NewEgressRepo(e.db)
	count := func() int {
		n, err := repo.CountUsable(e.ctx)
		if err != nil {
			t.Fatalf("CountUsable: %v", err)
		}
		return n
	}
	if got := count(); got != 0 {
		t.Fatalf("CountUsable = %d, want 0：零绑定的新行不得计入", got)
	}

	loc := time.FixedZone("CST", 8*3600)
	day := "2026-10-29"
	start := time.Date(2026, 10, 29, 6, 30, 0, 0, loc)
	end := start.Add(5 * time.Minute)
	svc, err := appschedule.NewService(appschedule.Deps{
		Windows:  e.sched,
		Plans:    e.sched,
		Accounts: e.sched,
		Tx:       e.db,
		Audit:    e.audits,
		Discover: fixedWindowDiscoverer{window: contract.Window{
			Start: start, End: end, Source: contract.WindowPlatform,
		}},
		EgressCount: repo.CountUsable,
	})
	if err != nil {
		t.Fatalf("new schedule service: %v", err)
	}
	in := appschedule.Input{
		SchoolID: school.ID, SchoolTaskID: taskID, Day: day, Location: loc,
		Workers: 6, Avg: 3 * time.Second, Rate: 1, Util: 0.4,
		SlotsPerSlice: 10,
	}
	pending := func() int64 {
		return e.scalarInt(`SELECT count(*) FROM sign_tasks
			WHERE school_task_id = $1::uuid AND day = $2::date AND state = 'pending'`,
			taskID, day)
	}
	released := func() int64 {
		return e.scalarInt(`SELECT count(*) FROM sign_tasks
			WHERE school_task_id = $1::uuid AND day = $2::date
			  AND state = 'skipped' AND result = 'capacity_released'`,
			taskID, day)
	}

	// 1. 零绑定：容量 300×1×0.4=120，截掉 30 行（保守方向）。
	if _, err := svc.Build(e.ctx, in); err != nil {
		t.Fatalf("unbound build: %v", err)
	}
	if got := pending(); got != 120 {
		t.Fatalf("零绑定 pending = %d, want 120（新行不得计容）", got)
	}
	// 首建只插得下 120 行，其余 30 个账号从未有行可释放。
	if got := released(); got != 0 {
		t.Fatalf("零绑定 capacity_released = %d, want 0（首建无既有行）", got)
	}

	// 2. 两行都有绑定（停用行也绑一条）：计 2，容量 240，150 行全落库。
	bind(accountIDs[0], egOne)
	bind(accountIDs[1], egTwo)
	bind(accountIDs[2], egDisabled)
	if got := count(); got != 2 {
		t.Fatalf("CountUsable = %d, want 2：停用行不得计数", got)
	}
	if _, err := svc.Build(e.ctx, in); err != nil {
		t.Fatalf("bound build: %v", err)
	}
	if got := pending(); got != int64(demand) {
		t.Fatalf("已绑定 pending = %d, want %d（复活后被容量吸收）", got, demand)
	}
	if got := released(); got != 0 {
		t.Fatalf("已绑定 capacity_released = %d, want 0", got)
	}

	// 3. 解绑到 0 行：回退单出口口径，重建再截 30 行。
	if _, err := e.db.Exec(e.ctx, `DELETE FROM account_egress`); err != nil {
		t.Fatalf("delete bindings: %v", err)
	}
	if got := count(); got != 0 {
		t.Fatalf("CountUsable = %d, want 0：解绑后不得再计容", got)
	}
	if _, err := svc.Build(e.ctx, in); err != nil {
		t.Fatalf("unbound rebuild: %v", err)
	}
	if got := pending(); got != 120 {
		t.Fatalf("解绑后 pending = %d, want 120（回退单出口）", got)
	}
	if got := released(); got != int64(demand-120) {
		t.Fatalf("解绑后 capacity_released = %d, want %d", got, demand-120)
	}
}

// 停校后重建不得复活已不在新计划名单里的 capacity_released 行（BIZ-08）。
// 旧实现复活该任务当日全部 capacity_released 行，ClaimDue 又不按学校状态过滤，
// 停校仍 active 的账号会被重新认领。新实现只复活本次计划 rows 中的账号。
func TestBuildDisabledSchoolDoesNotReviveReleasedRows(t *testing.T) {
	e := newEnv(t)
	school := e.createSchool("sched-disabled-revive")
	taskID, err := e.sched.CreateSchoolTask(e.ctx, school.ID, "晨间签到")
	if err != nil {
		t.Fatalf("create school task: %v", err)
	}
	const demand = 64
	for i := 0; i < demand; i++ {
		owner := e.createUser(fmt.Sprintf("disrevive-%d@example.com", i))
		acct := e.createAccount(school.ID, owner.ID, fmt.Sprintf("138%08d", 20000000+i))
		if _, err := e.db.Exec(e.ctx,
			"UPDATE accounts SET status = 'active' WHERE id = $1::uuid", acct.ID); err != nil {
			t.Fatalf("activate account %d: %v", i, err)
		}
	}
	loc := time.FixedZone("CST", 8*3600)
	day := "2026-10-29"
	start := time.Date(2026, 10, 29, 6, 30, 0, 0, loc)
	end := start.Add(80 * time.Minute)
	svc, err := appschedule.NewService(appschedule.Deps{
		Windows:  e.sched,
		Plans:    e.sched,
		Accounts: e.sched,
		Tx:       e.db,
		Audit:    e.audits,
		Discover: fixedWindowDiscoverer{window: contract.Window{
			Start: start, End: end, Source: contract.WindowPlatform,
		}},
	})
	if err != nil {
		t.Fatalf("new schedule service: %v", err)
	}
	in := appschedule.Input{
		SchoolID: school.ID, SchoolTaskID: taskID, Day: day, Location: loc,
		Workers: 1, Avg: 60 * time.Second, Rate: 1, Util: 1.0,
		SlotsPerSlice: 10,
	}
	if _, err := svc.Build(e.ctx, in); err != nil {
		t.Fatalf("first build: %v", err)
	}
	in.Util = 0.4 // 容量 32：32 行被释放
	if _, err := svc.Build(e.ctx, in); err != nil {
		t.Fatalf("shrink build: %v", err)
	}
	if got := e.scalarInt(`SELECT count(*) FROM sign_tasks
		WHERE school_task_id = $1::uuid AND day = $2::date
		  AND state = 'skipped' AND result = 'capacity_released'`, taskID, day); got != 32 {
		t.Fatalf("capacity_released rows = %d, want 32", got)
	}
	if _, err := e.db.Exec(e.ctx,
		"UPDATE schools SET status = 'disabled' WHERE id = $1::uuid", school.ID); err != nil {
		t.Fatalf("disable school: %v", err)
	}
	in.Util = 1.0 // 容量回升，但停校后名册为空：新计划 0 行
	if _, err := svc.Build(e.ctx, in); err != nil {
		t.Fatalf("rebuild after disabling: %v", err)
	}
	if got := e.scalarInt(`SELECT count(*) FROM sign_tasks
		WHERE school_task_id = $1::uuid AND day = $2::date AND state = 'pending'`, taskID, day); got != 32 {
		t.Fatalf("停校重建后 pending = %d, want 32（原有计划行保持；释放行不得复活）", got)
	}
	if got := e.scalarInt(`SELECT count(*) FROM sign_tasks
		WHERE school_task_id = $1::uuid AND day = $2::date
		  AND state = 'skipped' AND result = 'capacity_released'`, taskID, day); got != 32 {
		t.Fatalf("停校重建后 capacity_released = %d, want 32（不在新计划名单的释放行保持 skipped）", got)
	}
	claimed, err := e.sched.ClaimDue(e.ctx, end.Add(time.Minute), day, 100)
	if err != nil {
		t.Fatalf("claim due: %v", err)
	}
	if len(claimed) != 32 {
		t.Fatalf("claimed = %d, want 32（只领原有计划行，被释放行不得复活）", len(claimed))
	}
}
