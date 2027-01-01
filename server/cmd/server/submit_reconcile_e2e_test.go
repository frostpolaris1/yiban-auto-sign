package main

// 未确认提交标记跨租约回收的真库 e2e（T2）。
//
// 场景：提交请求发出前已落库未确认标记 → 提供方一直不返回（进程/调用卡住）
// → 租约过期由 ReclaimExpired 回收 → 下次认领先发现核对：平台显示已签到 →
// 落 success 并清除标记，提交请求计数仍为 1。
// 同时覆盖 T1 的真库面：请求在飞时库里 submit_unconfirmed_at 非空。

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/config"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/pg"
	appaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/audit"
	appegress "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/egress"
	appworker "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/worker"
	coreaccount "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/account"
	coreauth "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/auth"
	corerate "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/rate"
	coreschedule "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/schedule"
	coreschool "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/school"
	corescope "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/scope"
	corestatus "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/status"
	coreuser "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/user"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/signing/contract"
)

type srClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *srClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *srClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

type srCreds struct{}

func (srCreds) Credential(context.Context, string) (contract.Credential, error) {
	return contract.Credential{Phone: "13800000000", Password: "x", DeviceCode: "d", PhoneModel: "m"}, nil
}

func (srCreds) KID() string { return "" }

type srSigner struct {
	mu          sync.Mutex
	discoverErr error
	signStarted chan struct{}
	signRelease chan struct{}
	signCalls   int
	signResult  contract.Result
	signErr     error
}

func (s *srSigner) DiscoverTargets(context.Context, contract.DiscoverRequest) ([]contract.Target, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.discoverErr != nil {
		return nil, s.discoverErr
	}
	return []contract.Target{{ID: "pos-1", Title: "校门"}}, nil
}

func (s *srSigner) Sign(context.Context, contract.SignRequest) (contract.Result, error) {
	s.mu.Lock()
	s.signCalls++
	started, release := s.signStarted, s.signRelease
	result, err := s.signResult, s.signErr
	s.mu.Unlock()
	if started != nil {
		select {
		case started <- struct{}{}:
		default:
		}
	}
	if release != nil {
		<-release
	}
	return result, err
}

func (s *srSigner) setDiscoverErr(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.discoverErr = err
}

func (s *srSigner) calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.signCalls
}

func TestSubmitUnconfirmedSurvivesLeaseRecoveryAndReconciles(t *testing.T) {
	base, _ := config.Env{}.Lookup(authDSNEnv)
	base = strings.TrimSpace(base)
	if base == "" {
		t.Skip("SKIP: " + authDSNEnv + " is not set. Submit-reconcile e2e did NOT run.")
	}
	ctx := context.Background()
	schema := "srtest_" + randomHex(8)

	admin, err := pg.Open(ctx, pg.Options{DSN: base, MaxConns: 1, StatementTimeout: 30 * time.Second})
	if err != nil {
		t.Fatalf("open admin: %v", err)
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		admin.Close()
		t.Fatalf("create schema: %v", err)
	}
	dsn := withSearchPath(base, schema)
	db, err := pg.Open(ctx, pg.Options{DSN: dsn, MaxConns: 4, StatementTimeout: 10 * time.Second})
	if err != nil {
		dropSRTestSchema(t, admin, schema)
		admin.Close()
		t.Fatalf("open schema db: %v", err)
	}
	t.Cleanup(func() {
		db.Close()
		dropSRTestSchema(t, admin, schema)
		admin.Close()
	})
	if _, err := pg.Migrate(ctx, dsn); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	now := time.Date(2026, 10, 29, 10, 0, 0, 0, time.UTC)
	clk := &srClock{t: now}
	users := pg.NewUserRepo(db)
	var owner, reviewer coreuser.Record
	if err := db.InTx(ctx, func(ctx context.Context) error {
		var txErr error
		owner, txErr = users.Create(ctx, coreuser.New{
			Email: "sr-owner@example.com", PasswordHash: "argon2id$test", Role: coreauth.RoleUser,
		}, 10000)
		if txErr != nil {
			return txErr
		}
		reviewer, txErr = users.Create(ctx, coreuser.New{
			Email: "sr-reviewer@example.com", PasswordHash: "argon2id$test", Role: coreauth.RoleMaster,
		}, 10000)
		return txErr
	}); err != nil {
		t.Fatalf("create users: %v", err)
	}
	schools := pg.NewSchoolRepo(db)
	school, err := schools.Create(ctx, coreschool.New{Code: "srschool", Name: "SR School"})
	if err != nil {
		t.Fatalf("create school: %v", err)
	}
	accts := pg.NewAccountRepo(db)
	var acct coreaccount.Record
	if err := db.InTx(ctx, func(ctx context.Context) error {
		var txErr error
		acct, txErr = accts.Create(ctx, coreaccount.New{
			SchoolID: school.ID, OwnerUserID: owner.ID, Phone: "13800072001",
		}, 10000)
		return txErr
	}); err != nil {
		t.Fatalf("create account: %v", err)
	}
	if _, err := accts.Review(ctx, corescope.Master(), acct.ID, true, "", reviewer.ID, now); err != nil {
		t.Fatalf("activate account: %v", err)
	}
	if _, err := db.Exec(ctx, "INSERT INTO egresses (identity) VALUES ($1)", "https://egress-sr-e2e"); err != nil {
		t.Fatalf("seed egress: %v", err)
	}
	audits, err := pg.NewAuditRepo(db, []byte("sr-e2e-audit-key-0123456789abcdef0"))
	if err != nil {
		t.Fatalf("audit repo: %v", err)
	}
	sched := pg.NewScheduleRepoWithAudit(db, audits)
	taskID, err := sched.CreateSchoolTask(ctx, school.ID, "晨签")
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	day := now.Format("2006-01-02")
	if _, err := sched.PutWindow(ctx, coreschedule.WindowRecord{
		SchoolTaskID: taskID, Day: day,
		Start: now.Add(-10 * time.Minute), End: now.Add(50 * time.Minute),
		Source: "platform",
	}, 0); err != nil {
		t.Fatalf("put window: %v", err)
	}

	egressSvc, err := appegress.NewService(appegress.Deps{
		Store: pg.NewEgressRepo(db), Clock: clk,
	})
	if err != nil {
		t.Fatalf("egress service: %v", err)
	}
	signer := &srSigner{
		signStarted: make(chan struct{}, 1),
		signRelease: make(chan struct{}),
		signErr:     errors.Join(contract.ErrSubmitUnconfirmed, context.DeadlineExceeded),
	}
	workerSvc, err := appworker.NewService(appworker.Deps{
		Store: sched, Creds: srCreds{}, Signer: signer, Egress: egressSvc,
		Limiter: corerate.NewLimiter(corerate.DefaultRate, 6),
		Clock:   clk, Location: time.UTC,
		Paused:                  func(context.Context) (bool, error) { return false, nil },
		SubmitReconcileCooldown: 60 * time.Second,
	})
	if err != nil {
		t.Fatalf("worker service: %v", err)
	}
	if _, err := workerSvc.Request(ctx, acct.ID, appaudit.Actor{UserID: owner.ID}); err != nil {
		t.Fatalf("enqueue task: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		_, stepErr := workerSvc.Step(ctx, 1)
		done <- stepErr
	}()
	select {
	case <-signer.signStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("Sign was not reached")
	}

	// 请求在飞时库里已有未确认标记（等于本次提交前时刻）。
	inflight, err := db.QueryString(ctx,
		"SELECT coalesce((submit_unconfirmed_at = $2::timestamptz)::int, 0) FROM sign_tasks WHERE account_id = $1::uuid",
		acct.ID, now)
	if err != nil {
		t.Fatalf("read in-flight marker: %v", err)
	}
	if inflight != "1" {
		t.Fatal("提交请求在飞时 submit_unconfirmed_at 为空或不是提交前时刻（请求前未落库）")
	}

	// 租约过期：回收把行放回 pending，标记保留。
	clk.Set(now.Add(3 * time.Minute))
	reclaimed, err := sched.ReclaimExpired(ctx, clk.Now(), 10)
	if err != nil || reclaimed != 1 {
		t.Fatalf("ReclaimExpired = (%d, %v), want (1, nil)", reclaimed, err)
	}
	afterReclaim, err := db.QueryString(ctx,
		"SELECT coalesce((submit_unconfirmed_at = $2::timestamptz)::int, 0) FROM sign_tasks WHERE account_id = $1::uuid",
		acct.ID, now)
	if err != nil {
		t.Fatalf("read marker after reclaim: %v", err)
	}
	if afterReclaim != "1" {
		t.Fatal("回收后 submit_unconfirmed_at 丢失或改写，want 原样保留")
	}

	// 放行旧持有者：结算被 claim_seq 栅栏拒绝，不改行。
	close(signer.signRelease)
	select {
	case stepErr := <-done:
		if stepErr == nil {
			t.Fatal("旧持有者在行已被回收后结算应报冲突，got nil")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("旧持有者 Step 未返回")
	}

	// 下次认领：平台显示已签到 → 对账成功并清除标记，不再提交。
	signer.setDiscoverErr(&contract.OutcomeError{Outcome: contract.OutcomeAlreadyDone})
	if _, err := workerSvc.Step(ctx, 1); err != nil {
		t.Fatalf("reconcile Step: %v", err)
	}
	final, err := db.QueryString(ctx, `
		SELECT state::text || '|' || result || '|' || (submit_unconfirmed_at IS NULL)::int
		  FROM sign_tasks WHERE account_id = $1::uuid`, acct.ID)
	if err != nil {
		t.Fatalf("read final row: %v", err)
	}
	want := string(corestatus.TaskSuccess) + "|" + string(contract.OutcomeAlreadyDone) + "|1"
	if final != want {
		t.Fatalf("对账后 state|result|marker_is_null = %q, want %q", final, want)
	}
	if got := signer.calls(); got != 1 {
		t.Fatalf("提交请求计数 = %d, want 1", got)
	}
}

func dropSRTestSchema(t *testing.T, admin *pg.DB, schema string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := admin.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE"); err != nil {
		t.Logf("drop schema %s: %v", schema, err)
	}
}
