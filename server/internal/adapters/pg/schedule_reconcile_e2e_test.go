package pg_test

// 对账标记跨租约回收的 e2e：pending 行上的 wait_submit_confirm 必须原样保留，
// 尝试计数不被回收重置，旧持有者的结算被 claim_seq 栅栏拒绝。
// 依赖真实 PostgreSQL；标记与序号都由库侧读写。

import (
	"errors"
	"testing"
	"time"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/pg"
	corestatus "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/status"
)

func TestReconcileMarkerSurvivesLeaseRecovery(t *testing.T) {
	e := newEnv(t)
	rowID, due := seedClaimable(t, e, "reconcile-marker")

	// 首次认领：拿到行与租约到期时刻。
	now := due.Add(time.Minute)
	first, err := e.sched.ClaimDue(e.ctx, now, "2026-10-29", 10)
	if err != nil {
		t.Fatalf("claim first: %v", err)
	}
	if len(first) != 1 || first[0].ID != rowID {
		t.Fatalf("first claim = %+v, want seeded row %s", first, rowID)
	}

	// 提交结果未确认：退避重排并写入对账标记，计一次尝试。
	retryAt := now.Add(time.Minute)
	if err := e.sched.RequeueRetry(e.ctx, rowID, retryAt, "wait_submit_confirm", first[0].ClaimSeq); err != nil {
		t.Fatalf("requeue retry: %v", err)
	}

	// 再次认领：旧持有者续跑，标记与尝试数保持，claim_seq 前进。
	second, err := e.sched.ClaimDue(e.ctx, retryAt, "2026-10-29", 10)
	if err != nil {
		t.Fatalf("claim second: %v", err)
	}
	if len(second) != 1 || second[0].ID != rowID {
		t.Fatalf("second claim = %+v, want seeded row %s", second, rowID)
	}
	if second[0].Attempts != 1 {
		t.Fatalf("attempts after retry = %d, want 1", second[0].Attempts)
	}
	if second[0].Result != "wait_submit_confirm" {
		t.Fatalf("result after retry = %q, want wait_submit_confirm", second[0].Result)
	}
	if second[0].ClaimSeq != first[0].ClaimSeq+1 {
		t.Fatalf("claim_seq = %d -> %d, want +1", first[0].ClaimSeq, second[0].ClaimSeq)
	}

	// 租约过期后回收（缺省零冷却）：落点取回收时刻。
	futureNow := second[0].LeaseExpiresAt.Add(time.Second)
	reclaimer := pg.NewScheduleRepoWithAudit(e.db, e.audits)
	reclaimed, err := reclaimer.ReclaimExpired(e.ctx, futureNow, 10)
	if err != nil {
		t.Fatalf("reclaim: %v", err)
	}
	if reclaimed != 1 {
		t.Fatalf("reclaimed = %d, want 1", reclaimed)
	}

	// 回收后再认领：对账标记原样保留，尝试数仍为 1，序号继续前进。
	third, err := e.sched.ClaimDue(e.ctx, futureNow, "2026-10-29", 10)
	if err != nil {
		t.Fatalf("claim third: %v", err)
	}
	if len(third) != 1 || third[0].ID != rowID {
		t.Fatalf("third claim = %+v, want seeded row %s", third, rowID)
	}
	if third[0].Attempts != 1 {
		t.Fatalf("attempts after reclaim = %d, want 1", third[0].Attempts)
	}
	if third[0].Result != "wait_submit_confirm" {
		t.Fatalf("result after reclaim = %q, want wait_submit_confirm", third[0].Result)
	}
	if third[0].ClaimSeq != second[0].ClaimSeq+1 {
		t.Fatalf("claim_seq = %d -> %d, want +1", second[0].ClaimSeq, third[0].ClaimSeq)
	}

	// 被回收的旧持有者用旧序号结算：必须冲突且不改行。
	err = e.sched.Finish(e.ctx, second[0].AccountID, second[0].SchoolTaskID, second[0].Day,
		corestatus.TaskSuccess, "stale_owner", second[0].ClaimSeq, futureNow)
	if !errors.Is(err, pg.ErrScheduleConflict) {
		t.Fatalf("stale finish = %v, want ErrScheduleConflict", err)
	}
	if got := e.taskState(rowID); got != string(corestatus.TaskRunning) {
		t.Fatalf("state after stale finish = %q, want running", got)
	}
	if got := e.scalarString("SELECT result FROM sign_tasks WHERE id = $1::uuid", rowID); got != "wait_submit_confirm" {
		t.Fatalf("result after stale finish = %q, want wait_submit_confirm", got)
	}
	if got := e.scalarInt("SELECT attempts FROM sign_tasks WHERE id = $1::uuid", rowID); got != 1 {
		t.Fatalf("attempts after stale finish = %d, want 1", got)
	}
}
