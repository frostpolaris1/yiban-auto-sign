package worker_test

import (
	"context"
	"errors"
	"testing"
	"time"

	corestatus "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/status"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/signing/contract"
)

// TestStaleResponse 钉住「提交结果丢失后，过期发现仍显示可签」不得触发二次提交。
func TestStaleResponse(t *testing.T) {
	ctx := context.Background()
	st := newStore(baseTask())
	st.windows["st-1|2026-10-29"] = openWindow()
	signer := defaultSigner()
	signer.submitErr = errors.Join(contract.ErrSubmitUnconfirmed, context.DeadlineExceeded)
	effects := 0
	signer.onSign = func() { effects++ }
	clk := &stepClock{t: testNow()}
	svc := newServiceWithClock(t, st, signer, fakeLimiter{allow: true}, clk)

	if _, err := svc.Step(ctx, 10); err != nil {
		t.Fatalf("首轮 Step: %v", err)
	}
	row := st.tasks[0]
	if row.State != string(corestatus.TaskPending) || row.Result != "wait_submit_confirm" ||
		row.Attempts != 1 || !row.RunAt.After(clk.Now()) || signer.signs != 1 || effects != 1 {
		t.Fatalf("首轮 row = %+v signs=%d effects=%d, want pending/wait_submit_confirm/attempts=1/1 effect", row, signer.signs, effects)
	}

	due := row.RunAt
	clk.t = due
	// 服务重建：同一 store，发现面仍返回可签点位（过期发现），提交错误已清除。
	signer.submitErr = nil
	recreated := newServiceWithClock(t, st, signer, fakeLimiter{allow: true}, clk)
	if _, err := recreated.Step(ctx, 10); err != nil {
		t.Fatalf("到期 Step: %v", err)
	}
	row = st.tasks[0]
	if signer.signs != 1 || effects != 1 {
		t.Fatalf("过期发现触发了二次提交: signs=%d effects=%d, want 1/1", signer.signs, effects)
	}
	if _, done := st.finished["t1"]; done {
		t.Fatalf("过期发现不得落终局: finished=%v result=%s", st.finished["t1"], st.results["t1"])
	}
	if row.State != string(corestatus.TaskPending) || !row.RunAt.After(clk.Now()) {
		t.Fatalf("到期后 row = %+v, want pending 且稍后重试", row)
	}

	nextDue := row.RunAt
	clk.t = nextDue
	signer.discoverErr = &contract.OutcomeError{Outcome: contract.OutcomeAlreadyDone}
	if _, err := recreated.Step(ctx, 10); err != nil {
		t.Fatalf("再次到期 Step: %v", err)
	}
	if got := st.finished["t1"]; got != corestatus.TaskSuccess {
		t.Fatalf("already_done 后终局 = %q, want %q", got, corestatus.TaskSuccess)
	}
	if got := st.results["t1"]; got != string(contract.OutcomeAlreadyDone) {
		t.Fatalf("already_done 后结果 = %q, want %q", got, contract.OutcomeAlreadyDone)
	}
	if signer.signs != 1 || effects != 1 {
		t.Fatalf("终局后 signs=%d effects=%d, want 1/1", signer.signs, effects)
	}
}

// TestStaleResponseBudgetExhausted 钉住：过期发现持续可签也不得重签，
// 未知结果按现有预算耗尽后落 failed(unknown)。
func TestStaleResponseBudgetExhausted(t *testing.T) {
	ctx := context.Background()
	st := newStore(baseTask())
	st.windows["st-1|2026-10-29"] = openWindow()
	signer := defaultSigner()
	signer.submitErr = errors.Join(contract.ErrSubmitUnconfirmed, context.DeadlineExceeded)
	effects := 0
	signer.onSign = func() { effects++ }
	clk := &stepClock{t: testNow()}

	svc := newServiceWithClock(t, st, signer, fakeLimiter{allow: true}, clk)
	if _, err := svc.Step(ctx, 10); err != nil {
		t.Fatalf("首轮 Step: %v", err)
	}
	row := st.tasks[0]
	if row.State != string(corestatus.TaskPending) || row.Result != "wait_submit_confirm" {
		t.Fatalf("首轮 row = %+v, want pending/wait_submit_confirm", row)
	}

	signer.submitErr = nil
	for i := 0; i < 4 && row.State == string(corestatus.TaskPending); i++ {
		clk.t = row.RunAt
		recreated := newServiceWithClock(t, st, signer, fakeLimiter{allow: true}, clk)
		if _, err := recreated.Step(ctx, 10); err != nil {
			t.Fatalf("第 %d 次到期 Step: %v", i+1, err)
		}
		row = st.tasks[0]
	}
	if row.State != string(corestatus.TaskFailed) {
		t.Fatalf("预算耗尽后状态 = %s, want failed", row.State)
	}
	if got := st.results["t1"]; got != string(contract.OutcomeUnknown) {
		t.Fatalf("预算耗尽后 result = %q, want %q", got, contract.OutcomeUnknown)
	}
	if signer.signs != 1 || effects != 1 {
		t.Fatalf("过期发现触发了二次提交: signs=%d effects=%d, want 1/1", signer.signs, effects)
	}
}

// TestStaleResponseReconcileWaitPreservesMarker 钉住：对账等待中的行在限速与
// 发现超时下保留待确认标记且不重签；最后一次尝试的过期发现落 failed(unknown)。
func TestStaleResponseReconcileWaitPreservesMarker(t *testing.T) {
	ctx := context.Background()
	task := baseTask()
	task.Result = "wait_submit_confirm"
	task.Attempts = 1
	st := newStore(task)
	st.windows["st-1|2026-10-29"] = openWindow()
	signer := defaultSigner()
	clk := &stepClock{t: testNow()}

	// 限速未放行：等待重排保留待确认标记，不计尝试、不发提交。
	denied := newServiceWithClock(t, st, signer, fakeLimiter{allow: false, wait: time.Minute}, clk)
	if _, err := denied.Step(ctx, 10); err != nil {
		t.Fatalf("限速 Step: %v", err)
	}
	row := st.tasks[0]
	if row.State != string(corestatus.TaskPending) || row.Result != "wait_submit_confirm" ||
		row.Attempts != 1 || !row.RunAt.After(clk.Now()) || signer.signs != 0 {
		t.Fatalf("限速后 row = %+v signs=%d, want pending/wait_submit_confirm/attempts=1/无 Sign", row, signer.signs)
	}

	// 限速放行后发现超时：不得降级成 transient，保留标记并按 unknown 计一次。
	clk.t = row.RunAt
	signer.discoverErr = context.DeadlineExceeded
	allowed := newServiceWithClock(t, st, signer, fakeLimiter{allow: true}, clk)
	if _, err := allowed.Step(ctx, 10); err != nil {
		t.Fatalf("发现超时 Step: %v", err)
	}
	row = st.tasks[0]
	if row.State != string(corestatus.TaskPending) || row.Result != "wait_submit_confirm" ||
		row.Attempts != 2 || !row.RunAt.After(clk.Now()) || signer.signs != 0 {
		t.Fatalf("发现超时后 row = %+v signs=%d, want pending/wait_submit_confirm/attempts=2/无 Sign", row, signer.signs)
	}

	// 最后一次尝试：过期发现仍显示可签，也只能落 failed(unknown)，不得重签。
	clk.t = row.RunAt
	signer.discoverErr = nil
	last := newServiceWithClock(t, st, signer, fakeLimiter{allow: true}, clk)
	if _, err := last.Step(ctx, 10); err != nil {
		t.Fatalf("末次到期 Step: %v", err)
	}
	row = st.tasks[0]
	if row.State != string(corestatus.TaskFailed) || row.Result != string(contract.OutcomeUnknown) ||
		row.Attempts != 3 || signer.signs != 0 {
		t.Fatalf("末次到期 row = %+v signs=%d, want failed/unknown/attempts=3/无额外 Sign", row, signer.signs)
	}
}
