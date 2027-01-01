package worker_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	appworker "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/worker"
	coreclock "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	corestatus "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/status"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/signing/contract"
)

// 业务时钟固定（Fixed），签到延时走 synctest 合成时间；1200 任务每批 4 个共 300 批，
// 批间 299 个 2s 间隙，故 want = 299*间隙 + 300*批耗时。
type batchLatencySigner struct {
	delays map[string]time.Duration
	mu     sync.Mutex
	signs  map[string]int
}

func (s *batchLatencySigner) DiscoverTargets(context.Context, contract.DiscoverRequest) ([]contract.Target, error) {
	return []contract.Target{{ID: "pos-1", Title: "校门"}}, nil
}

func (s *batchLatencySigner) Sign(_ context.Context, req contract.SignRequest) (contract.Result, error) {
	time.Sleep(s.delays[req.Account.ID])
	s.mu.Lock()
	s.signs[req.Account.ID]++
	s.mu.Unlock()
	return contract.Result{Outcome: contract.OutcomeSuccess}, nil
}

func finishedCount(st *fakeStore) int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.finished)
}

func TestBatchLatency(t *testing.T) {
	const total = 1200
	cases := []struct {
		name  string
		delay func(task int) time.Duration
		want  time.Duration
	}{
		{"uniform 3s", func(int) time.Duration { return 3 * time.Second }, 1498 * time.Second},
		{"one 9s and three 1s per batch", func(task int) time.Duration {
			if task%4 == 1 {
				return 9 * time.Second
			}
			return time.Second
		}, 3298 * time.Second},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				st := newStore()
				delays := make(map[string]time.Duration, total)
				for i := 1; i <= total; i++ {
					task := baseTask()
					task.ID, task.AccountID = fmt.Sprintf("task-%04d", i), fmt.Sprintf("acct-%04d", i)
					st.tasks = append(st.tasks, task)
					delays[task.AccountID] = tc.delay(i)
				}
				st.windows["st-1|2026-10-29"] = openWindow()
				signer := &batchLatencySigner{delays: delays, signs: make(map[string]int, total)}
				svc, err := appworker.NewService(appworker.Deps{
					Store: st, Creds: fakeCreds{}, Signer: signer, Egress: fakeEgress{},
					Limiter: fakeLimiter{allow: true}, Clock: coreclock.Fixed{T: testNow()},
					Location: loc, Paused: neverPaused,
				})
				if err != nil {
					t.Fatalf("NewService: %v", err)
				}
				loop := appworker.NewLoop(svc, svc, coreclock.Fixed{T: testNow()}, nil, 2*time.Second, 4)
				start := coreclock.System{}.Now()
				if err := loop.Start(); err != nil {
					t.Fatalf("Start: %v", err)
				}
				time.Sleep(tc.want - time.Nanosecond)
				synctest.Wait()
				pre := finishedCount(st)
				time.Sleep(time.Nanosecond)
				synctest.Wait()
				final := finishedCount(st)
				elapsed := coreclock.System{}.Now().Sub(start)
				residual, err := loop.Stop(context.Background())
				if err != nil {
					t.Fatalf("Stop: %v", err)
				}
				if residual != 0 || loop.Err() != nil {
					t.Fatalf("Stop residual = %d, Err = %v, want 0/nil", residual, loop.Err())
				}
				if elapsed != tc.want {
					t.Fatalf("elapsed = %v, want %v", elapsed, tc.want)
				}
				if pre >= total || final != total {
					t.Fatalf("finished before/at want = %d/%d, want <%d and %d", pre, final, total, total)
				}
				st.mu.Lock()
				for _, row := range st.tasks {
					if row.State != string(corestatus.TaskSuccess) || row.Result != string(contract.OutcomeSuccess) {
						t.Fatalf("task %s = %s/%s, want success", row.ID, row.State, row.Result)
					}
				}
				st.mu.Unlock()
				signer.mu.Lock()
				defer signer.mu.Unlock()
				for account := range signer.delays {
					if signer.signs[account] != 1 {
						t.Fatalf("account %s sign calls = %d, want 1", account, signer.signs[account])
					}
				}
			})
		})
	}
}
