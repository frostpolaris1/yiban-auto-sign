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
// 自动执行走同一个 ClaimDue（app/worker.Service.Step），故本用例
// 同时覆盖 worker 认领路径；手动签到由会话解析拦停用用户，不经过这里。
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
