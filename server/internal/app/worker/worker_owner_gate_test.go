package worker_test

// 手动入队的属主前置门：停用用户名下账号不再产生新行。
// 认领 SQL（pg.ScheduleRepo.ClaimDue）已按同一属主谓词过滤，入队若放行
// 只会留下一条永不执行的 pending 行。本文件钉住入队面的两条结论。

import (
	"context"
	"errors"
	"testing"

	appaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/audit"
	appworker "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/worker"
	coreerrs "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/errs"
)

// TestRequestRejectsInactiveOwner 钉住属主停用的结论与副作用为零：
// 返回 conflict 类错误，且不解析任务、不建行。
//
// 把门条件写成 !ownerActive || err != nil（故障读成放行）时本用例红；
// 把门挪到 resolveTask 之后时 dayTasksCalls 断言红。
func TestRequestRejectsInactiveOwner(t *testing.T) {
	ctx := context.Background()
	actor := appaudit.Actor{UserID: "u1"}
	inactive := false
	st := newStore()
	st.ownerActive = &inactive
	st.enabledTasks = []string{"st-1"}
	st.windows["st-1|2026-10-29"] = openWindow()
	svc := newService(t, st, defaultSigner(), fakeLimiter{allow: true})

	_, err := svc.Request(ctx, "acct-1", actor)
	if !errors.Is(err, appworker.ErrOwnerInactive) {
		t.Fatalf("Request err = %v, want ErrOwnerInactive", err)
	}
	if got := coreerrs.From(err).Code; got != coreerrs.CodeConflict {
		t.Fatalf("错误码 = %q, want conflict（入口层据此回 409）", got)
	}
	if st.ensureCalls != 0 || len(st.tasks) != 0 {
		t.Fatalf("停用属主仍入队: ensure=%d rows=%d", st.ensureCalls, len(st.tasks))
	}
	if st.dayTasksCalls != 0 || st.enabledTaskCalls != 0 {
		t.Fatalf("停用属主仍解析任务: day=%d enabled=%d", st.dayTasksCalls, st.enabledTaskCalls)
	}
}

// TestRequestOwnerQueryErrorPropagates 钉住失败关闭：属主查询故障必须
// 原样上抛，不得读成「属主活跃」放行入队。
func TestRequestOwnerQueryErrorPropagates(t *testing.T) {
	ctx := context.Background()
	actor := appaudit.Actor{UserID: "u1"}
	sentinel := errors.New("schedule store unavailable")
	st := newStore()
	st.ownerActiveErr = sentinel
	st.enabledTasks = []string{"st-1"}
	st.windows["st-1|2026-10-29"] = openWindow()
	svc := newService(t, st, defaultSigner(), fakeLimiter{allow: true})

	_, err := svc.Request(ctx, "acct-1", actor)
	if !errors.Is(err, sentinel) {
		t.Fatalf("Request err = %v, want the store error", err)
	}
	if st.ensureCalls != 0 || len(st.tasks) != 0 {
		t.Fatalf("查询故障仍入队: ensure=%d rows=%d", st.ensureCalls, len(st.tasks))
	}
}
