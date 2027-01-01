package worker_test

import (
	"context"
	"testing"
	"time"

	corestatus "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/status"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/signing/contract"
)

func TestLostResponse(t *testing.T) {
	tests := []struct {
		name         string
		discoverErr  error
		wantFinished corestatus.TaskState
		wantResult   string
	}{
		{"already_done", &contract.OutcomeError{Outcome: contract.OutcomeAlreadyDone}, corestatus.TaskSuccess, string(contract.OutcomeAlreadyDone)},
		{"discovery_timeout", context.DeadlineExceeded, "", string(contract.OutcomeTransient)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			st := newStore(baseTask())
			st.windows["st-1|2026-10-29"] = openWindow()
			signer := defaultSigner()
			signer.submitErr = context.DeadlineExceeded
			clk := &stepClock{t: testNow()}
			svc := newServiceWithClock(t, st, signer, fakeLimiter{allow: true}, clk)

			if _, err := svc.Step(ctx, 10); err != nil {
				t.Fatalf("首轮 Step: %v", err)
			}
			row := st.tasks[0]
			if _, done := st.finished["t1"]; row.State != string(corestatus.TaskPending) ||
				row.Result != string(contract.OutcomeTransient) || row.Attempts != 1 ||
				!row.RunAt.After(clk.Now()) || done || signer.signs != 1 {
				t.Fatalf("首轮 row = %+v, finished=%v signs=%d", row, done, signer.signs)
			}
			due := row.RunAt

			clk.t = due.Add(-time.Nanosecond)
			n, err := svc.Step(ctx, 10)
			row = st.tasks[0]
			if err != nil || n != 0 || row.State != string(corestatus.TaskPending) || row.Attempts != 1 || signer.signs != 1 {
				t.Fatalf("到期前 Step = (%d,%v) row = %+v signs=%d", n, err, row, signer.signs)
			}

			clk.t = due
			signer.submitErr = nil
			signer.discoverErr = tc.discoverErr
			restarted := newServiceWithClock(t, st, signer, fakeLimiter{allow: true}, clk)
			if _, err := restarted.Step(ctx, 10); err != nil {
				t.Fatalf("到期 Step: %v", err)
			}
			if gotFinished, gotResult := st.finished["t1"], st.results["t1"]; gotFinished != tc.wantFinished || gotResult != tc.wantResult {
				t.Fatalf("终局 = (%q,%q), want (%q,%q)", gotFinished, gotResult, tc.wantFinished, tc.wantResult)
			}
			row = st.tasks[0]
			if row.Attempts != 2 || signer.signs != 1 || (tc.wantFinished == "" && !row.RunAt.After(clk.Now())) {
				t.Fatalf("到期后 row = %+v signs=%d, want attempts=2 / retry later / signs=1", row, signer.signs)
			}
		})
	}
}
