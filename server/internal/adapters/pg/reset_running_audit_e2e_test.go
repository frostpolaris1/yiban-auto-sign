package pg_test

// 启动回收的审计（T10）：ResetRunning 回收行时在同一事务里追加一条
// 汇总审计（task.startup_reclaim），detail 记回收行数与当时冷却秒数。

import (
	"testing"
	"time"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/pg"
	corestatus "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/status"
)

func TestResetRunningAppendsSummaryAudit(t *testing.T) {
	e := newEnv(t)
	rowID, due := seedClaimable(t, e, "reset-audit")
	now := due.Add(time.Minute)
	if _, err := e.sched.ClaimDue(e.ctx, now, "2026-10-29", 10); err != nil {
		t.Fatalf("claim: %v", err)
	}
	if _, err := e.db.Exec(e.ctx,
		"UPDATE sign_tasks SET lease_expires_at = $2 WHERE id = $1::uuid",
		rowID, now.Add(-time.Minute)); err != nil {
		t.Fatalf("expire lease: %v", err)
	}
	const grace = 45 * time.Second
	repo := pg.NewScheduleRepoWithAudit(e.db, e.audits).WithReclaimGrace(grace)
	if n, err := repo.ResetRunning(e.ctx, now); err != nil || n != 1 {
		t.Fatalf("ResetRunning = (%d, %v), want (1, nil)", n, err)
	}
	if got := e.scalarInt(
		"SELECT count(*) FROM audit_logs WHERE action = 'task.startup_reclaim'"); got != 1 {
		t.Fatalf("task.startup_reclaim 审计 = %d, want 1", got)
	}
	if got := e.scalarInt(
		"SELECT (detail::jsonb->>'count')::int FROM audit_logs WHERE action = 'task.startup_reclaim'"); got != 1 {
		t.Fatalf("审计 count = %d, want 1", got)
	}
	if got := e.scalarInt(
		"SELECT (detail::jsonb->>'grace_sec')::int FROM audit_logs WHERE action = 'task.startup_reclaim'"); got != 45 {
		t.Fatalf("审计 grace_sec = %d, want 45", got)
	}
	if got := e.scalarString(
		"SELECT actor_label FROM audit_logs WHERE action = 'task.startup_reclaim'"); got != "engine" {
		t.Fatalf("审计 actor_label = %q, want engine", got)
	}
}

func TestResetRunningRequiresAuditForReclaimedRows(t *testing.T) {
	e := newEnv(t)
	rowID, due := seedClaimable(t, e, "reset-no-audit")
	now := due.Add(time.Minute)
	if _, err := e.sched.ClaimDue(e.ctx, now, "2026-10-29", 10); err != nil {
		t.Fatalf("claim: %v", err)
	}
	if _, err := e.db.Exec(e.ctx,
		"UPDATE sign_tasks SET lease_expires_at = $2 WHERE id = $1::uuid",
		rowID, now.Add(-time.Minute)); err != nil {
		t.Fatalf("expire lease: %v", err)
	}
	repo := pg.NewScheduleRepo(e.db)
	if _, err := repo.ResetRunning(e.ctx, now); err == nil {
		t.Fatal("无审计仓储时回收有行必须失败（fail-closed）")
	}
	if got := e.taskState(rowID); got != string(corestatus.TaskRunning) {
		t.Fatalf("失败后 state = %q, want still running（事务回滚）", got)
	}
}
