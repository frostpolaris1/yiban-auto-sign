package worker_test

// 结算观测端口判据：settleOutcome 的每一次记账、不经 settleOutcome 的
// 直达终态路径（凭据失败、宿主自产 photo_missing），以及「未装端口
// 行为不变」的负向用例。
//
// 端口在 Deps.Settle，实现是 adapters/metrics 的 prometheus 收集器；
// 本文件只验证 worker 侧接线——记账发生在分档之前，重排类结论也被记录。

import (
	"context"
	"testing"
	"time"

	appworker "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/worker"
	coreclock "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	coreerrs "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/errs"
	corestatus "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/status"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/signing/contract"
)

// recordingSettle 把端口输出攒成序列：结论词与耗时一一对应。
type recordingSettle struct {
	outcomes []string
	durs     []time.Duration
}

func (r *recordingSettle) ObserveSettle(outcome string, dur time.Duration) {
	r.outcomes = append(r.outcomes, outcome)
	r.durs = append(r.durs, dur)
}

// newObservingService 装一个可变时钟＋结算观测端口：一次 Step 驱动一条任务。
func newObservingService(t *testing.T, st *fakeStore, signer *fakeSigner,
	clk coreclock.Clock, rec *recordingSettle) *appworker.Service {
	t.Helper()
	svc, err := appworker.NewService(appworker.Deps{
		Store: st, Creds: fakeCreds{}, Signer: signer, Egress: fakeEgress{},
		Limiter: fakeLimiter{allow: true, wait: time.Minute},
		Settle:  rec,
		Clock:   clk, Location: loc, Paused: neverPaused,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	return svc
}

// 结算一次记一笔：结论词与提供方给出的完全一致。
func TestStepSettleObservesOutcomeOnce(t *testing.T) {
	st := newStore(baseTask())
	st.windows["st-1|2026-10-29"] = openWindow()
	var rec recordingSettle
	svc := newObservingService(t, st, defaultSigner(),
		&stepClock{t: testNow()}, &rec)

	if _, err := svc.Step(context.Background(), 10); err != nil {
		t.Fatalf("Step: %v", err)
	}
	if len(rec.outcomes) != 1 || rec.outcomes[0] != string(contract.OutcomeSuccess) {
		t.Fatalf("观测序列 = %v, want [%v]", rec.outcomes, contract.OutcomeSuccess)
	}
}

// 计数随结论词变化：success 与 no_target 各记各的，互不串台。
func TestStepSettleOutcomeCountsFollowResults(t *testing.T) {
	cases := []struct {
		name string
		want string
	}{
		{`success`, string(contract.OutcomeSuccess)},
		{"no_target", string(contract.OutcomeNoTarget)},
		{"challenge", string(contract.OutcomeChallenge)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := newStore(baseTask())
			st.windows["st-1|2026-10-29"] = openWindow()
			signer := defaultSigner()
			switch tc.want {
			case string(contract.OutcomeNoTarget):
				signer.outcome = contract.OutcomeNoTarget
			case string(contract.OutcomeChallenge):
				signer.outcome = contract.OutcomeChallenge
			}
			var rec recordingSettle
			svc := newObservingService(t, st, signer, &stepClock{t: testNow()}, &rec)
			if _, err := svc.Step(context.Background(), 10); err != nil {
				t.Fatalf("Step: %v", err)
			}
			if len(rec.outcomes) != 1 || rec.outcomes[0] != tc.want {
				t.Fatalf("观测 = %v, want [%s]", rec.outcomes, tc.want)
			}
		})
	}
}

// 耗时取自真实尝试时长：Sign 期间推进时钟，记账必须体现这段间隔。
func TestStepSettleObservesAttemptDuration(t *testing.T) {
	st := newStore(baseTask())
	st.windows["st-1|2026-10-29"] = openWindow()
	clk := &stepClock{t: testNow()}
	signer := defaultSigner()
	signer.onSign = func() { clk.t = clk.t.Add(3 * time.Second) }
	var rec recordingSettle
	svc := newObservingService(t, st, signer, clk, &rec)

	if _, err := svc.Step(context.Background(), 10); err != nil {
		t.Fatalf("Step: %v", err)
	}
	if len(rec.durs) != 1 || rec.durs[0] < 3*time.Second {
		t.Fatalf("观测耗时 = %v, want ≥3s", rec.durs)
	}
}

// 凭据读取即失败（不经 settleOutcome 的直达终态）：同词记账、dur=0，
// 与账本 failed/credential_bad 行一一对应。
func TestStepObservesCredentialReadFailure(t *testing.T) {
	st := newStore(baseTask())
	st.windows["st-1|2026-10-29"] = openWindow()
	var rec recordingSettle
	svc, err := appworker.NewService(appworker.Deps{
		Store:   st,
		Creds:   fakeCreds{err: coreerrs.New(coreerrs.CodeNotFound, "account gone")},
		Signer:  defaultSigner(),
		Egress:  fakeEgress{},
		Limiter: fakeLimiter{allow: true, wait: time.Minute},
		Settle:  &rec,
		Clock:   &stepClock{t: testNow()}, Location: loc, Paused: neverPaused,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if _, err := svc.Step(context.Background(), 10); err != nil {
		t.Fatalf("Step: %v", err)
	}
	if len(rec.outcomes) != 1 || rec.outcomes[0] != string(contract.OutcomeCredentialBad) ||
		rec.durs[0] != 0 {
		t.Fatalf("观测 = %v/%v, want [credential_bad]/[0s]", rec.outcomes, rec.durs)
	}
	if st.finished["t1"] != corestatus.TaskFailed {
		t.Fatalf("账本终态 = %v, want failed", st.finished["t1"])
	}
}

// 宿主自产 photo_missing（库空，不经 settleOutcome）：同词记账一档，
// 提供方结论与宿主结论不再分家。
func TestStepObservesHostPhotoMissing(t *testing.T) {
	st := newStore(baseTask())
	st.windows["st-1|2026-10-29"] = openWindow()
	signer := defaultSigner()
	target := fencedTarget()
	target.RequiresPhoto = true
	signer.targets = []contract.Target{target}
	var rec recordingSettle
	svc := newObservingService(t, st, signer, &stepClock{t: testNow()}, &rec)
	if _, err := svc.Step(context.Background(), 10); err != nil {
		t.Fatalf("Step: %v", err)
	}
	if len(rec.outcomes) != 1 || rec.outcomes[0] != string(contract.OutcomePhotoMissing) {
		t.Fatalf("观测 = %v, want [photo_missing]", rec.outcomes)
	}
	if st.finished["t1"] != corestatus.TaskSkipped || st.results["t1"] != string(contract.OutcomePhotoMissing) {
		t.Fatalf("账本终态 = %v/%q, want skipped/photo_missing", st.finished["t1"], st.results["t1"])
	}
}

// 未装端口行为不变：同一成功路径，不传 Settle 照样落 success。
func TestStepWithoutSettlePortUnchanged(t *testing.T) {
	st := newStore(baseTask())
	st.windows["st-1|2026-10-29"] = openWindow()
	svc := newService(t, st, defaultSigner(), fakeLimiter{allow: true})
	if _, err := svc.Step(context.Background(), 10); err != nil {
		t.Fatalf("Step: %v", err)
	}
	if len(st.results) != 1 || st.results["t1"] != string(contract.OutcomeSuccess) {
		t.Fatalf("无端口时结算被改变: results=%v", st.results)
	}
}
