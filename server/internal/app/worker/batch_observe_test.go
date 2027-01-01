package worker_test

// 批次观测回归：Deps.ObserveBatch 在非空认领后恰好记一笔，
// 耗时取注入时钟，满批标记按归一后的 limit 判定，暂停/空批/认领错误不记。

import (
	"context"
	"errors"
	"testing"
	"time"

	appworker "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/worker"
	coreclock "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	coreschedule "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/schedule"
)

type batchRecord struct {
	durs []time.Duration
	full []bool
}

func (r *batchRecord) observe(dur time.Duration, full bool) {
	r.durs = append(r.durs, dur)
	r.full = append(r.full, full)
}

func newBatchObservingService(t *testing.T, st *fakeStore, signer *fakeSigner, clk coreclock.Clock,
	paused func(context.Context) (bool, error), observe func(time.Duration, bool)) *appworker.Service {
	t.Helper()
	svc, err := appworker.NewService(appworker.Deps{
		Store: st, Creds: fakeCreds{}, Signer: signer, Egress: fakeEgress{},
		Limiter:      fakeLimiter{allow: true, wait: time.Minute},
		ObserveBatch: observe,
		Clock:        clk, Location: loc, Paused: paused,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	return svc
}

// 注入时钟在 Step 入口取起点，结算返回时取终点；Sign 期间推进 3s 即观测 3s。
func TestStepBatchObservesInjectedClockDuration(t *testing.T) {
	st := newStore(baseTask())
	st.windows["st-1|2026-10-29"] = openWindow()
	clk := &stepClock{t: testNow()}
	signer := defaultSigner()
	signer.onSign = func() { clk.t = clk.t.Add(3 * time.Second) }
	var rec batchRecord
	svc := newBatchObservingService(t, st, signer, clk, neverPaused, rec.observe)

	n, err := svc.Step(context.Background(), 10)
	if err != nil || n != 1 {
		t.Fatalf("Step = (%d,%v), want (1,nil)", n, err)
	}
	if len(rec.durs) != 1 || rec.durs[0] != 3*time.Second {
		t.Fatalf("批次观测耗时 = %v, want [3s]", rec.durs)
	}
	if len(rec.full) != 1 || rec.full[0] {
		t.Fatalf("批次观测满批标记 = %v, want [false]", rec.full)
	}
}

// 满批判据是归一后的 len(tasks)==limit：limit<1 先归一为 1。
func TestStepBatchObservesFillByNormalizedLimit(t *testing.T) {
	cases := []struct {
		name      string
		tasks     int
		limit     int
		wantFull  bool
		wantClaim int
	}{
		{"满批", 2, 2, true, 2},
		{"未满批", 2, 3, false, 2},
		{"limit 归一后满批", 1, 0, true, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rows := make([]coreschedule.TaskRow, tc.tasks)
			for i := range rows {
				rows[i] = baseTask()
				rows[i].ID = rows[i].ID + "-" + string(rune('a'+i))
				rows[i].AccountID = "acct-" + string(rune('a'+i))
			}
			st := newStore(rows...)
			st.windows["st-1|2026-10-29"] = openWindow()
			var rec batchRecord
			svc := newBatchObservingService(t, st, defaultSigner(),
				coreclock.Fixed{T: testNow()}, neverPaused, rec.observe)

			n, err := svc.Step(context.Background(), tc.limit)
			if err != nil || n != tc.wantClaim {
				t.Fatalf("Step = (%d,%v), want (%d,nil)", n, err, tc.wantClaim)
			}
			if len(rec.full) != 1 || rec.full[0] != tc.wantFull {
				t.Fatalf("批次观测满批标记 = %v, want [%v]", rec.full, tc.wantFull)
			}
		})
	}
}

// 空批与暂停轮不产生观测。
func TestStepBatchNoObservationWhenEmptyOrPaused(t *testing.T) {
	t.Run("空批", func(t *testing.T) {
		st := newStore()
		var rec batchRecord
		svc := newBatchObservingService(t, st, defaultSigner(),
			coreclock.Fixed{T: testNow()}, neverPaused, rec.observe)
		if _, err := svc.Step(context.Background(), 5); err != nil {
			t.Fatalf("Step: %v", err)
		}
		if len(rec.durs) != 0 {
			t.Fatalf("空批不应观测, got %v", rec.durs)
		}
	})
	t.Run("暂停", func(t *testing.T) {
		st := newStore(baseTask())
		st.windows["st-1|2026-10-29"] = openWindow()
		var rec batchRecord
		paused := func(context.Context) (bool, error) { return true, nil }
		svc := newBatchObservingService(t, st, defaultSigner(),
			coreclock.Fixed{T: testNow()}, paused, rec.observe)
		if _, err := svc.Step(context.Background(), 1); err != nil {
			t.Fatalf("Step: %v", err)
		}
		if len(rec.durs) != 0 {
			t.Fatalf("暂停轮不应观测, got %v", rec.durs)
		}
	})
}

// 错误返回同样要观测：执行面基础设施失败与结算失败各一笔。
func TestStepBatchObservesOnErrorReturn(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*fakeStore)
	}{
		{"执行面基础设施失败", func(st *fakeStore) {
			st.windowErrFor["st-1"] = errors.New("db down")
		}},
		{"结算失败", func(st *fakeStore) {
			st.finishErr = errors.New("db down on finish")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := newStore(baseTask())
			st.windows["st-1|2026-10-29"] = openWindow()
			tc.setup(st)
			var rec batchRecord
			svc := newBatchObservingService(t, st, defaultSigner(),
				coreclock.Fixed{T: testNow()}, neverPaused, rec.observe)

			if _, err := svc.Step(context.Background(), 1); err == nil {
				t.Fatal("Step 应返回错误")
			}
			if len(rec.durs) != 1 || len(rec.full) != 1 || !rec.full[0] {
				t.Fatalf("错误返回观测 = durs:%v full:%v, want 一笔满批", rec.durs, rec.full)
			}
		})
	}
}
