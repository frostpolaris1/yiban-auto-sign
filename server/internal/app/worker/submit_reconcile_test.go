package worker_test

// 未确认提交的持久化与对账（T1、T3–T7）。
//
// 口径：
//   - 提交类请求发出前先以 claim_seq 栅栏落 submit_unconfirmed_at；
//   - 带标记的行认领后先发现核对：已签 → 成功并清除；未签且冷却已过 →
//     只重发一次；未到冷却 → wait_submit_confirm 不重发；发现失败 →
//     在 unknown 预算内重试；
//   - 终态带标记时 result=submit_unconfirmed 且标记保留；
//   - 手动重开保留标记，认领后仍走对账。

import (
	"context"
	"errors"
	"testing"
	"time"

	appaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/audit"
	appworker "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/worker"
	coreclock "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	coreschedule "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/schedule"
	corestatus "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/status"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/signing/contract"
)

// newReconcileService 构造带对账冷却的执行循环。
func newReconcileService(t *testing.T, st *fakeStore, signer *fakeSigner, clk coreclock.Clock, cooldown time.Duration) *appworker.Service {
	t.Helper()
	svc, err := appworker.NewService(appworker.Deps{
		Store: st, Creds: fakeCreds{}, Signer: signer, Egress: fakeEgress{},
		Limiter: fakeLimiter{allow: true}, Clock: clk, Location: loc,
		Paused:                  neverPaused,
		SubmitReconcileCooldown: cooldown,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	return svc
}

// newReconcileServiceWithLimiter 构造带自定义限速器与冷却的执行循环。
func newReconcileServiceWithLimiter(t *testing.T, st *fakeStore, signer *fakeSigner, limiter fakeLimiter, clk coreclock.Clock, cooldown time.Duration) *appworker.Service {
	t.Helper()
	svc, err := appworker.NewService(appworker.Deps{
		Store: st, Creds: fakeCreds{}, Signer: signer, Egress: fakeEgress{},
		Limiter: limiter, Clock: clk, Location: loc,
		Paused:                  neverPaused,
		SubmitReconcileCooldown: cooldown,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	return svc
}

func markedTask(at time.Time) coreschedule.TaskRow {
	task := baseTask()
	mark := at
	task.SubmitUnconfirmedAt = &mark
	return task
}

// T1：提交请求发出时，库里已经有本次提交的未确认记录。
func TestSubmitMarkerWrittenBeforeSign(t *testing.T) {
	st := newStore(baseTask())
	st.windows["st-1|2026-10-29"] = openWindow()
	signer := defaultSigner()
	var seen *time.Time
	signer.onSign = func() { seen = st.submitMarker("t1") }
	clk := &stepClock{t: testNow()}
	svc := newReconcileService(t, st, signer, clk, 60*time.Second)

	if _, err := svc.Step(context.Background(), 10); err != nil {
		t.Fatalf("Step: %v", err)
	}
	if seen == nil {
		t.Fatal("提交请求发出时 submit_unconfirmed_at 为空：请求前未落库")
	}
	if !seen.Equal(testNow()) {
		t.Fatalf("提交请求发出时 submit_unconfirmed_at = %v, want %v", *seen, testNow())
	}
	if st.tasks[0].State != string(corestatus.TaskSuccess) {
		t.Fatalf("state = %s, want success", st.tasks[0].State)
	}
	if got := st.submitMarker("t1"); got != nil {
		t.Fatalf("确认成功后标记仍存在 = %v, want nil", got)
	}
}

// I1 拒绝路径：标记写库失败时不发出提交请求，按瞬时失败重试。
func TestSubmitMarkerWriteFailureSendsNoRequest(t *testing.T) {
	st := newStore(baseTask())
	st.windows["st-1|2026-10-29"] = openWindow()
	st.markErr = errors.New("database unavailable")
	signer := defaultSigner()
	clk := &stepClock{t: testNow()}
	svc := newReconcileService(t, st, signer, clk, 60*time.Second)

	if _, err := svc.Step(context.Background(), 10); err != nil {
		t.Fatalf("Step: %v", err)
	}
	if signer.signs != 0 {
		t.Fatalf("标记写失败仍发起提交: signs=%d", signer.signs)
	}
	row := st.tasks[0]
	if row.State != string(corestatus.TaskPending) || row.Result != string(contract.OutcomeTransient) {
		t.Fatalf("row = %+v, want pending/transient", row)
	}
	if row.Attempts != 1 {
		t.Fatalf("attempts = %d, want 1（按一次瞬时失败重试）", row.Attempts)
	}
}

// T3：未签且冷却已过 → 恰好重发一次；平台回已签到 → 成功并清除标记。
func TestReconcileResendsOnceAfterCooldownThenClearsOnSigned(t *testing.T) {
	st := newStore(baseTask())
	st.windows["st-1|2026-10-29"] = openWindow()
	signer := defaultSigner()
	signer.submitErr = errors.Join(contract.ErrSubmitUnconfirmed, context.DeadlineExceeded)
	clk := &stepClock{t: testNow()}
	svc := newReconcileService(t, st, signer, clk, 60*time.Second)

	if _, err := svc.Step(context.Background(), 10); err != nil {
		t.Fatalf("首轮 Step: %v", err)
	}
	row := st.tasks[0]
	if row.State != string(corestatus.TaskPending) || row.Result != "wait_submit_confirm" ||
		st.submitMarker("t1") == nil || signer.signs != 1 {
		t.Fatalf("首轮 row = %+v marker=%v signs=%d, want pending/wait_submit_confirm/marker/signs=1",
			row, st.submitMarker("t1"), signer.signs)
	}

	// 冷却已过：下一轮认领走对账重发，平台回已签到。
	signer.submitErr = nil
	signer.outcome = contract.OutcomeAlreadyDone
	due := row.RunAt
	if floor := testNow().Add(60 * time.Second); due.Before(floor) {
		due = floor
	}
	clk.t = due
	if _, err := svc.Step(context.Background(), 10); err != nil {
		t.Fatalf("对账 Step: %v", err)
	}
	row = st.tasks[0]
	if row.State != string(corestatus.TaskSuccess) || st.results["t1"] != string(contract.OutcomeAlreadyDone) {
		t.Fatalf("对账后 = %s/%q, want success/already_done", row.State, st.results["t1"])
	}
	if got := st.submitMarker("t1"); got != nil {
		t.Fatalf("已签到后标记 = %v, want nil（确认后清除）", got)
	}
	if signer.signs != 2 {
		t.Fatalf("提交次数 = %d, want 2（首送 + 冷却后恰好重发一次）", signer.signs)
	}
}

// T4：未签 + 未到冷却 → wait_submit_confirm，不重发，落点在冷却结束时刻。
func TestReconcileWaitsUntilCooldownEnds(t *testing.T) {
	markAt := testNow().Add(-10 * time.Second)
	st := newStore(markedTask(markAt))
	st.windows["st-1|2026-10-29"] = openWindow()
	signer := defaultSigner()
	clk := &stepClock{t: testNow()}
	svc := newReconcileService(t, st, signer, clk, 60*time.Second)

	if _, err := svc.Step(context.Background(), 10); err != nil {
		t.Fatalf("Step: %v", err)
	}
	row := st.tasks[0]
	if row.State != string(corestatus.TaskPending) || row.Result != "wait_submit_confirm" {
		t.Fatalf("row = %+v, want pending/wait_submit_confirm", row)
	}
	if signer.signs != 0 {
		t.Fatalf("冷却未到仍重发: signs=%d", signer.signs)
	}
	if row.Attempts != 0 {
		t.Fatalf("attempts = %d, want 0（冷却等待不计尝试）", row.Attempts)
	}
	wantRunAt := markAt.Add(60 * time.Second)
	if !row.RunAt.Equal(wantRunAt) {
		t.Fatalf("run_at = %v, want 冷却结束 %v", row.RunAt, wantRunAt)
	}
	if got := st.submitMarker("t1"); got == nil || !got.Equal(markAt) {
		t.Fatalf("marker = %v, want %v（等待期间保留且不改写）", got, markAt)
	}
}

// T5：发现持续失败至 unknown 预算耗尽 → failed + result=submit_unconfirmed，标记仍在。
func TestReconcileDiscoveryFailureExhaustsBudget(t *testing.T) {
	markAt := testNow().Add(-2 * time.Minute)
	st := newStore(markedTask(markAt))
	st.windows["st-1|2026-10-29"] = openWindow()
	signer := defaultSigner()
	signer.discoverErr = context.DeadlineExceeded
	clk := &stepClock{t: testNow()}
	svc := newReconcileService(t, st, signer, clk, 60*time.Second)

	for i := 0; i < 5; i++ {
		row := st.tasks[0]
		if row.State != string(corestatus.TaskPending) {
			break
		}
		clk.t = row.RunAt
		if _, err := svc.Step(context.Background(), 10); err != nil {
			t.Fatalf("第 %d 轮 Step: %v", i+1, err)
		}
	}
	row := st.tasks[0]
	if row.State != string(corestatus.TaskFailed) || st.results["t1"] != "submit_unconfirmed" {
		t.Fatalf("耗尽后 = %s/%q, want failed/submit_unconfirmed", row.State, st.results["t1"])
	}
	if got := st.submitMarker("t1"); got == nil || !got.Equal(markAt) {
		t.Fatalf("耗尽后 marker = %v, want 保留 %v", got, markAt)
	}
	if signer.signs != 0 {
		t.Fatalf("发现失败期间不得提交: signs=%d", signer.signs)
	}
	if row.Attempts != 3 {
		t.Fatalf("attempts = %d, want 3（unknown 预算耗尽）", row.Attempts)
	}
}

// T6：blocked/challenge 终态 + 标记存在 → result=submit_unconfirmed，标记保留。
func TestReconcileTerminalOutcomeKeepsMarkerAndResultWord(t *testing.T) {
	cases := []struct {
		name      string
		outcome   contract.Outcome
		wantState corestatus.TaskState
	}{
		{"blocked", contract.OutcomeBlocked, corestatus.TaskFailed},
		{"challenge", contract.OutcomeChallenge, corestatus.TaskSkipped},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			markAt := testNow().Add(-2 * time.Minute)
			st := newStore(markedTask(markAt))
			st.windows["st-1|2026-10-29"] = openWindow()
			signer := defaultSigner()
			signer.discoverErr = &contract.OutcomeError{Outcome: tc.outcome, Message: "risk page"}
			clk := &stepClock{t: testNow()}
			svc := newReconcileService(t, st, signer, clk, 60*time.Second)

			if _, err := svc.Step(context.Background(), 10); err != nil {
				t.Fatalf("Step: %v", err)
			}
			if got := st.finished["t1"]; got != tc.wantState {
				t.Fatalf("state = %q, want %q", got, tc.wantState)
			}
			if got := st.results["t1"]; got != "submit_unconfirmed" {
				t.Fatalf("result = %q, want submit_unconfirmed", got)
			}
			if got := st.submitMarker("t1"); got == nil || !got.Equal(markAt) {
				t.Fatalf("marker = %v, want 保留 %v", got, markAt)
			}
			if signer.signs != 0 {
				t.Fatalf("终态结论不得触发提交: signs=%d", signer.signs)
			}
		})
	}
}

// T7：手动重试带标记的失败行 → Request 入队并清 result；认领后走对账，
// 冷却未到不提交。
func TestRequestRearmMarkedRowReconcilesBeforeSubmitting(t *testing.T) {
	markAt := testNow().Add(-10 * time.Second)
	task := markedTask(markAt)
	task.State = string(corestatus.TaskFailed)
	task.Result = "submit_unconfirmed"
	task.Attempts = 1
	st := newStore(task)
	st.enabledTasks = []string{"st-1"}
	st.windows["st-1|2026-10-29"] = openWindow()
	signer := defaultSigner()
	clk := &stepClock{t: testNow()}
	svc := newReconcileService(t, st, signer, clk, 60*time.Second)

	id, err := svc.Request(context.Background(), "acct-1", appaudit.Actor{UserID: "u1"})
	if err != nil || id == "" {
		t.Fatalf("Request = (%q,%v), want queued row", id, err)
	}
	if st.tasks[0].State != string(corestatus.TaskPending) || st.tasks[0].Result != "" {
		t.Fatalf("Rearm 后 row = %+v, want pending/result 清空", st.tasks[0])
	}
	if got := st.submitMarker("t1"); got == nil || !got.Equal(markAt) {
		t.Fatalf("Rearm 后 marker = %v, want 保留 %v", got, markAt)
	}

	if _, err := svc.Step(context.Background(), 10); err != nil {
		t.Fatalf("Step: %v", err)
	}
	row := st.tasks[0]
	if signer.signs != 0 {
		t.Fatalf("冷却未到仍提交: signs=%d（认领必须先对账）", signer.signs)
	}
	if row.State != string(corestatus.TaskPending) || row.Result != "wait_submit_confirm" {
		t.Fatalf("认领后 row = %+v, want pending/wait_submit_confirm", row)
	}
	if row.Attempts != 1 {
		t.Fatalf("attempts = %d, want 1（冷却等待不计尝试）", row.Attempts)
	}
}

// N3：对账重发事件只在标记落库成功后记录；标记写失败未发请求时不得留 resend 日志。
func TestReconcileResendLogOnlyAfterMarkerWritten(t *testing.T) {
	markAt := testNow().Add(-2 * time.Minute)
	st := newStore(markedTask(markAt))
	st.windows["st-1|2026-10-29"] = openWindow()
	st.markErr = errors.New("database unavailable")
	signer := defaultSigner()
	clk := &stepClock{t: testNow()}
	sink := &logSink{}
	svc, err := appworker.NewService(appworker.Deps{
		Store: st, Creds: fakeCreds{}, Signer: signer, Egress: fakeEgress{},
		Limiter: fakeLimiter{allow: true}, Clock: clk, Location: loc,
		Paused: neverPaused, Logger: newSinkLogger(sink),
		SubmitReconcileCooldown: 60 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if _, err := svc.Step(context.Background(), 10); err != nil {
		t.Fatalf("Step: %v", err)
	}
	if signer.signs != 0 {
		t.Fatalf("标记写失败仍发起提交: signs=%d", signer.signs)
	}
	for _, rec := range sink.records(t) {
		if rec["event"] == eventReconcileResendName() {
			t.Fatalf("标记写失败却记录了 resend 事件: %v", rec)
		}
	}
	row := st.tasks[0]
	if row.State != string(corestatus.TaskPending) || row.Result != "wait_submit_confirm" {
		t.Fatalf("row = %+v, want pending/wait_submit_confirm（保留对账状态）", row)
	}
}

// eventReconcileResendName 取 worker 包的对账重发事件词；测试只认公开行为，
// 这里按日志契约的字面值核对。
func eventReconcileResendName() string { return "worker.submit_reconcile.resend" }
