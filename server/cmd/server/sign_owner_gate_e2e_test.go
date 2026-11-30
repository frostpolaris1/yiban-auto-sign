package main

// 停用属主的手动签到入口门（真库、真 HTTP、真 cookie）。
//
// # 功能
// 钉住 worker.Request 的属主前置门在入口层的两种形状：停用用户名下账号
// 单条入队 409(conflict)、批量整批 200 且该项 per-item conflict（不拖垮
// 同批活跃属主的账号）；两种拒绝都不落 sign_tasks 新行。重新启用后同一
// 账号立刻恢复入队——门随属主状态走，不是把账号永久打黑。
//
// # 归属
// cmd/server 的 e2e。复用 w2cEnv 的 schema 隔离与 HTTP 客户端，
// p4_e2e_test.go 的建号/激活/开窗 helpers，p4_batch_sign_e2e_test.go 的
// p4BatchDo 批量 helper。属主状态改由 pg.UserRepo.SetStatus 直接落库。
//
// # 口径
// 缺 DSN 时整包跳过并打可见横幅，跳过不是绿。手机号取 138 合成号段；
// 窗口由 PutWindow 预置，不发平台请求。成功项只入队（202），不驱动执行。

import (
	"net/http"
	"testing"
	"time"

	coreauth "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/auth"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	coreschedule "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/schedule"
	corestatus "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/status"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/signing/contract"
)

func TestSignDisabledOwnerGate(t *testing.T) {
	e := w2cNewEnv(t)
	now := clock.System{}.Now()
	day := clock.BusinessDay(now, p4Location(t))
	master := e.user("owner-gate-master@example.com", coreauth.RoleMaster)
	masterIssued := e.login(master)

	school := e.school("owner-gate")
	task := e.schoolTask(school.ID, "晨签")
	if _, err := e.sched.PutWindow(e.ctx, coreschedule.WindowRecord{
		SchoolTaskID: task, Day: day,
		Start: now.Add(-10 * time.Minute), End: now.Add(10 * time.Minute),
		Source: string(contract.WindowPlatform),
	}, 0); err != nil {
		t.Fatalf("put window: %v", err)
	}

	// 属主是普通用户，账号本身 active：被拦的只能是属主状态。
	owner := e.user("owner-gate-user@example.com", coreauth.RoleUser)
	gated := e.account(school.ID, owner.ID, "13800009711")
	e.activateAccount(gated)
	control := e.account(school.ID, master.ID, "13800009712")
	e.activateAccount(control)

	rows := func(accountID string) int64 {
		return e.scalarInt("SELECT count(*) FROM sign_tasks WHERE account_id = $1::uuid", accountID)
	}

	// 基线：活跃属主的账号可以入队，证明门不是常闭。
	rec := e.do("POST", "/api/accounts/"+gated+"/sign", nil, masterIssued)
	w2cWantStatus(t, rec, http.StatusAccepted)
	if got := rows(gated); got != 1 {
		t.Fatalf("停用前入队行数 = %d, want 1", got)
	}

	if err := e.users.SetStatus(e.ctx, owner.ID, coreauth.StatusDisabled, now); err != nil {
		t.Fatalf("disable owner: %v", err)
	}

	// 单条：409 + conflict，且不落新行（既有那一行是停用前入队的）。
	rec = e.do("POST", "/api/accounts/"+gated+"/sign", nil, masterIssued)
	w2cWantStatus(t, rec, http.StatusConflict)
	if code := e.errorCode(rec); code != "conflict" {
		t.Fatalf("停用属主单条 code = %q, want conflict: %s", code, rec.Body.String())
	}
	if got := rows(gated); got != 1 {
		t.Fatalf("停用后单条落库行数 = %d, want 1（只剩停用前那行）", got)
	}

	// 批量：整批 200，停用属主项 per-item conflict 且无 task_id，
	// 同批活跃属主账号照常 ok——拒绝不扩散。
	code, items, body := p4BatchDo(t, e, masterIssued, []string{gated, control})
	if code != http.StatusOK {
		t.Fatalf("停用属主批量 status = %d, want 200: %s", code, body)
	}
	if len(items) != 2 {
		t.Fatalf("items = %d, want 2: %s", len(items), body)
	}
	if items[0].Code == nil || *items[0].Code != "conflict" || items[0].TaskID != nil {
		t.Fatalf("items[0] = %s, want error conflict without task_id", p4BatchItemShape(items[0]))
	}
	if items[1].Status != "ok" || items[1].TaskID == nil || *items[1].TaskID == "" {
		t.Fatalf("items[1] = %s, want ok with task_id（活跃属主不受影响）", p4BatchItemShape(items[1]))
	}
	if got := rows(gated); got != 1 {
		t.Fatalf("批量拒绝后落库行数 = %d, want 1", got)
	}
	if got := rows(control); got != 1 {
		t.Fatalf("对照账号落库行数 = %d, want 1", got)
	}
	if state := p4BatchTaskState(t, e, *items[1].TaskID); state != string(corestatus.TaskPending) {
		t.Fatalf("对照账号任务状态 = %q, want pending", state)
	}

	// 恢复：重新启用后同一账号立刻回到可入队面（幂等复用既有行）。
	if err := e.users.SetStatus(e.ctx, owner.ID, coreauth.StatusActive, now.Add(time.Minute)); err != nil {
		t.Fatalf("re-enable owner: %v", err)
	}
	rec = e.do("POST", "/api/accounts/"+gated+"/sign", nil, masterIssued)
	w2cWantStatus(t, rec, http.StatusAccepted)
	if got := rows(gated); got != 1 {
		t.Fatalf("恢复后落库行数 = %d, want 1（EnsureTask 幂等）", got)
	}
}
