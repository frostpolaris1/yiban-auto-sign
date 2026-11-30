package pg_test

// 停用属主即止损：名下账号立刻退出铺点与认领面。
// 依赖真实 PostgreSQL：CTE 认领与属主 EXISTS 谓词都在库侧执行。

import (
	"testing"
	"time"

	coreauth "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/auth"
	coreschedule "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/schedule"
	corestatus "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/status"
)

// TestDisabledOwnerStopsClaimAndPlan 钉住停用用户的止损面。
//
// 一个属主名下两个账号、另一个活跃属主一个账号，三行同时到期。
// 停用第一个属主后：ActiveAccounts 不含其账号，ClaimDue 只领活跃属主的行，
// 停用属主的行保持 pending 且没有 claimed_at。
// 重新启用后：两行回到可认领面，ActiveAccounts 恢复三行。
// 本用例钉住 ClaimDue 的 SQL 谓词：worker.Service.Step 经此取行，但用例
// 不直接驱动 Step。手动签到入队另有属主前置门（worker.Request 先查
// ScheduleRepo.AccountOwnerActive），停用属主不再产生新的 pending 行；
// 会话解析也拦停用用户，本人无法调用任何签到端点。
func TestDisabledOwnerStopsClaimAndPlan(t *testing.T) {
	e := newEnv(t)
	school := e.createSchool("owner-off")
	taskID, err := e.sched.CreateSchoolTask(e.ctx, school.ID, "晨间签到")
	mustNotError(t, err, "create school task")

	disabledOwner := e.createUser("owner-off-a@example.com")
	activeOwner := e.createUser("owner-off-b@example.com")
	mutedA := e.createAccount(school.ID, disabledOwner.ID, "13800031001")
	mutedB := e.createAccount(school.ID, disabledOwner.ID, "13800031002")
	control := e.createAccount(school.ID, activeOwner.ID, "13800031003")
	for _, id := range []string{mutedA.ID, mutedB.ID, control.ID} {
		e.activateAccount(id)
	}

	day := "2026-10-29"
	due := time.Date(2026, 10, 29, 6, 40, 0, 0, time.UTC)
	if _, err := e.sched.InsertPlan(e.ctx, []coreschedule.PlanRow{
		{AccountID: mutedA.ID, SchoolTaskID: taskID, Day: day, RunAt: due},
		{AccountID: mutedB.ID, SchoolTaskID: taskID, Day: day, RunAt: due},
		{AccountID: control.ID, SchoolTaskID: taskID, Day: day, RunAt: due},
	}); err != nil {
		t.Fatalf("insert plan: %v", err)
	}

	before, err := e.sched.ActiveAccounts(e.ctx, school.ID)
	mustNotError(t, err, "active accounts before disable")
	if len(before) != 3 {
		t.Fatalf("停用前铺点面 = %d 行, want 3: %+v", len(before), before)
	}

	if err := e.users.SetStatus(e.ctx, disabledOwner.ID, coreauth.StatusDisabled, due); err != nil {
		t.Fatalf("disable owner: %v", err)
	}

	after, err := e.sched.ActiveAccounts(e.ctx, school.ID)
	mustNotError(t, err, "active accounts after disable")
	if len(after) != 1 || after[0].ID != control.ID {
		t.Fatalf("停用后铺点面 = %+v, want only %s", after, control.ID)
	}

	claimed, err := e.sched.ClaimDue(e.ctx, due.Add(time.Minute), day, 10)
	mustNotError(t, err, "claim due after disable")
	if len(claimed) != 1 || claimed[0].AccountID != control.ID {
		t.Fatalf("停用后认领 = %+v, want only the active owner's account %s", claimed, control.ID)
	}
	for _, id := range []string{mutedA.ID, mutedB.ID} {
		rowID := e.taskRowID(id, taskID, day)
		if got := e.taskState(rowID); got != string(corestatus.TaskPending) {
			t.Fatalf("停用属主的行被改写: state = %q, want pending", got)
		}
		if got := e.scalarInt("SELECT (claimed_at IS NULL)::int FROM sign_tasks WHERE id = $1::uuid", rowID); got != 1 {
			t.Fatalf("停用属主的行写了 claimed_at")
		}
	}

	if err := e.users.SetStatus(e.ctx, disabledOwner.ID, coreauth.StatusActive, due.Add(2*time.Minute)); err != nil {
		t.Fatalf("re-enable owner: %v", err)
	}
	renewed, err := e.sched.ActiveAccounts(e.ctx, school.ID)
	mustNotError(t, err, "active accounts after re-enable")
	if len(renewed) != 3 {
		t.Fatalf("重新启用后铺点面 = %d 行, want 3: %+v", len(renewed), renewed)
	}

	// 活跃属主的行已在 running，重新启用后的认领只应命中停用属主的两行。
	again, err := e.sched.ClaimDue(e.ctx, due.Add(3*time.Minute), day, 10)
	mustNotError(t, err, "claim due after re-enable")
	got := map[string]bool{}
	for _, row := range again {
		got[row.AccountID] = true
	}
	if len(again) != 2 || !got[mutedA.ID] || !got[mutedB.ID] {
		t.Fatalf("重新启用后认领 = %+v, want the two accounts of %s", again, disabledOwner.ID)
	}
}

// TestAccountOwnerActiveGate 钉住手动入队前置门的读面形状：与认领 SQL
// 的属主谓词同判据（active 且未软删），停用即回 false，重新启用恢复。
// 判据只管属主：账号自身的状态由入口层与 AccountEnabledTasks 拦。
func TestAccountOwnerActiveGate(t *testing.T) {
	e := newEnv(t)
	school := e.createSchool("owner-gate")
	owner := e.createUser("owner-gate-a@example.com")
	account := e.createAccount(school.ID, owner.ID, "13800031101")
	e.activateAccount(account.ID)
	at := time.Date(2026, 10, 29, 7, 0, 0, 0, time.UTC)

	ok, err := e.sched.AccountOwnerActive(e.ctx, account.ID)
	mustNotError(t, err, "owner active before disable")
	if !ok {
		t.Fatalf("活跃属主 = false, want true")
	}

	if err := e.users.SetStatus(e.ctx, owner.ID, coreauth.StatusDisabled, at); err != nil {
		t.Fatalf("disable owner: %v", err)
	}
	ok, err = e.sched.AccountOwnerActive(e.ctx, account.ID)
	mustNotError(t, err, "owner active after disable")
	if ok {
		t.Fatalf("停用属主 = true, want false")
	}

	if err := e.users.SetStatus(e.ctx, owner.ID, coreauth.StatusActive, at.Add(time.Minute)); err != nil {
		t.Fatalf("re-enable owner: %v", err)
	}
	ok, err = e.sched.AccountOwnerActive(e.ctx, account.ID)
	mustNotError(t, err, "owner active after re-enable")
	if !ok {
		t.Fatalf("重新启用后 = false, want true")
	}

	// 不存在的账号没有属主可判：回 false 而不是报错，让入队门按「不放行」处理。
	ok, err = e.sched.AccountOwnerActive(e.ctx, "00000000-0000-0000-0000-000000000000")
	mustNotError(t, err, "owner active for unknown account")
	if ok {
		t.Fatalf("未知账号 = true, want false")
	}
}
