package timepref_test

import (
	"context"
	"errors"
	"testing"
	"time"

	appaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/audit"
	apptimepref "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/timepref"
	coreaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/audit"
	coreauth "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/auth"
	coreclock "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	coreerrs "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/errs"
	coreschedule "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/schedule"
)

// fakeStore 在内存里保存一条偏好，形状与 pg 实现一致。
type fakeStore struct {
	pref  coreschedule.TimePref
	found bool
	puts  []*int
}

func (f *fakeStore) Get(context.Context, string) (coreschedule.TimePref, error) {
	if !f.found {
		return coreschedule.TimePref{}, coreerrs.ErrNotFound
	}
	return f.pref, nil
}

func (f *fakeStore) PutWithin(_ context.Context, userID string, offset *int, now time.Time, cooldown time.Duration) (bool, error) {
	// 与 pg 的条件 UPSERT 同语义：已有记录且未过冷却则零写。
	if f.found && cooldown > 0 && now.Sub(f.pref.UpdatedAt) < cooldown {
		return false, nil
	}
	f.pref = coreschedule.TimePref{UserID: userID, OffsetMin: offset, UpdatedAt: now}
	f.found = true
	f.puts = append(f.puts, offset)
	return true, nil
}

// fakeAudit 记录审计行并感知事务边界。
type fakeAudit struct {
	entries []coreaudit.Entry
	err     error
	inTx    []bool
	txDepth int
}

func (f *fakeAudit) Append(_ context.Context, in coreaudit.Entry) (coreaudit.Row, error) {
	f.entries = append(f.entries, in)
	f.inTx = append(f.inTx, f.txDepth > 0)
	if f.err != nil {
		return coreaudit.Row{}, f.err
	}
	return coreaudit.Row{}, nil
}

func (f *fakeAudit) Verify(context.Context, int64, int64) (coreaudit.Report, error) {
	return coreaudit.Report{}, nil
}

// fakeTx 直接运行 fn，并让 fakeAudit 感知事务；fn 出错时回滚内存存储。
type fakeTx struct {
	audit *fakeAudit
	store *fakeStore
}

func (f *fakeTx) InTx(_ context.Context, fn func(context.Context) error) error {
	f.audit.txDepth++
	defer func() { f.audit.txDepth-- }()
	pref, found, puts := f.store.pref, f.store.found, len(f.store.puts)
	if err := fn(context.Background()); err != nil {
		f.store.pref, f.store.found, f.store.puts = pref, found, f.store.puts[:puts]
		return err
	}
	return nil
}

// actorFor 是与目标同源的审计主体。
func actorFor(id string) appaudit.Actor {
	return appaudit.Actor{UserID: id, Role: coreauth.RoleUser, Label: "u***@example.com"}
}

func newAuditedService(t *testing.T, store *fakeStore, now time.Time, allow bool, cooldown time.Duration) (*apptimepref.Service, *fakeAudit, *fakeTx) {
	t.Helper()
	audits := &fakeAudit{}
	tx := &fakeTx{audit: audits, store: store}
	svc, err := apptimepref.NewService(apptimepref.Deps{
		Store: store, Clock: coreclock.Fixed{T: now},
		Allow:    func(context.Context) (bool, error) { return allow, nil },
		Cooldown: cooldown, Audit: audits, Tx: tx,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	return svc, audits, tx
}

func newService(t *testing.T, store *fakeStore, now time.Time, allow bool, cooldown time.Duration) *apptimepref.Service {
	t.Helper()
	svc, _, _ := newAuditedService(t, store, now, allow, cooldown)
	return svc
}

func ptr(v int) *int { return &v }

// 无记录时读返回空值，且 allowed 如实反映部署开关。
func TestGetWithoutRecord(t *testing.T) {
	now := time.Date(2026, 10, 29, 6, 0, 0, 0, time.UTC)
	for _, allow := range []bool{true, false} {
		svc := newService(t, &fakeStore{}, now, allow, 30*time.Second)
		view, err := svc.Get(context.Background(), "u1")
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if view.OffsetMin != nil || view.Allowed != allow {
			t.Fatalf("view = %+v, allow=%v", view, allow)
		}
	}
}

// 关闭开关时写入被拒绝；读仍返回已存值。
func TestDisabledRefusesWrite(t *testing.T) {
	now := time.Date(2026, 10, 29, 6, 0, 0, 0, time.UTC)
	store := &fakeStore{}
	svc := newService(t, store, now, false, 0)
	if _, err := svc.Set(context.Background(), "u1", ptr(30), actorFor("u1")); err == nil {
		t.Fatal("关闭开关应拒绝写入")
	} else if code := coreerrs.From(err).Code; code != coreerrs.CodeForbidden {
		t.Fatalf("错误码 = %q, want forbidden", code)
	}
	if len(store.puts) != 0 {
		t.Fatal("拒绝写入后不得落库")
	}
}

// 偏移必须是 0..1439 之间的 5 的倍数。
func TestOffsetValidation(t *testing.T) {
	now := time.Date(2026, 10, 29, 6, 0, 0, 0, time.UTC)
	cases := []int{-5, 1, 7, 1440, 1500}
	for _, off := range cases {
		svc := newService(t, &fakeStore{}, now, true, 0)
		_, err := svc.Set(context.Background(), "u1", ptr(off), actorFor("u1"))
		if err == nil {
			t.Fatalf("偏移 %d 应被拒绝", off)
		}
		if code := coreerrs.From(err).Code; code != coreerrs.CodeValidation {
			t.Fatalf("偏移 %d 错误码 = %q", off, code)
		}
	}
	for _, off := range []int{0, 5, 1435} {
		store := &fakeStore{}
		svc := newService(t, store, now, true, 0)
		if _, err := svc.Set(context.Background(), "u1", ptr(off), actorFor("u1")); err != nil {
			t.Fatalf("偏移 %d 应放行: %v", off, err)
		}
	}
}

// 冷却期内拒绝切换；恰好满冷却放行；清除同样受冷却约束。
func TestCooldown(t *testing.T) {
	now := time.Date(2026, 10, 29, 6, 0, 0, 0, time.UTC)
	store := &fakeStore{found: true, pref: coreschedule.TimePref{
		UserID: "u1", OffsetMin: ptr(10), UpdatedAt: now.Add(-10 * time.Second),
	}}
	svc := newService(t, store, now, true, 30*time.Second)
	if _, err := svc.Set(context.Background(), "u1", ptr(20), actorFor("u1")); err == nil {
		t.Fatal("冷却期内应拒绝")
	} else if code := coreerrs.From(err).Code; code != coreerrs.CodeRateLimited {
		t.Fatalf("错误码 = %q, want rate_limited", code)
	}
	if _, err := svc.Set(context.Background(), "u1", nil, actorFor("u1")); err == nil {
		t.Fatal("冷却期内清除也应拒绝")
	}

	// 恰好等于冷却间隔：放行。
	store.pref.UpdatedAt = now.Add(-30 * time.Second)
	view, err := svc.Set(context.Background(), "u1", ptr(20), actorFor("u1"))
	if err != nil {
		t.Fatalf("满冷却应放行: %v", err)
	}
	if view.OffsetMin == nil || *view.OffsetMin != 20 {
		t.Fatalf("view = %+v", view)
	}
}

// 首次写入没有冷却：新用户可立即设置。
func TestFirstWriteNoCooldown(t *testing.T) {
	now := time.Date(2026, 10, 29, 6, 0, 0, 0, time.UTC)
	store := &fakeStore{}
	svc := newService(t, store, now, true, time.Hour)
	if _, err := svc.Set(context.Background(), "u1", ptr(60), actorFor("u1")); err != nil {
		t.Fatalf("首次写入应放行: %v", err)
	}
}

// 清除写 NULL，并返回空偏移。
func TestClear(t *testing.T) {
	now := time.Date(2026, 10, 29, 6, 0, 0, 0, time.UTC)
	store := &fakeStore{}
	svc := newService(t, store, now, true, 0)
	if _, err := svc.Set(context.Background(), "u1", ptr(60), actorFor("u1")); err != nil {
		t.Fatalf("set: %v", err)
	}
	view, err := svc.Set(context.Background(), "u1", nil, actorFor("u1"))
	if err != nil {
		t.Fatalf("clear: %v", err)
	}
	if view.OffsetMin != nil || store.pref.OffsetMin != nil {
		t.Fatalf("清除后仍非空: view=%+v store=%+v", view, store.pref)
	}
}

// 写入与清除各恰一条 user.time_pref 审计：操作者、目标与 offset_min 同链。
func TestSetWritesTimePrefAudit(t *testing.T) {
	now := time.Date(2026, 10, 29, 6, 0, 0, 0, time.UTC)
	store := &fakeStore{}
	svc, audits, _ := newAuditedService(t, store, now, true, 0)
	if _, err := svc.Set(context.Background(), "u1", ptr(30), actorFor("u1")); err != nil {
		t.Fatalf("set: %v", err)
	}
	if _, err := svc.Set(context.Background(), "u1", nil, actorFor("u1")); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if len(audits.entries) != 2 {
		t.Fatalf("audit rows = %d, want 2", len(audits.entries))
	}
	setEntry := audits.entries[0]
	if setEntry.Action != coreaudit.ActionUserTimePref || setEntry.TargetType != "user" ||
		setEntry.TargetID != "u1" || setEntry.ActorUserID != "u1" {
		t.Fatalf("set entry = %+v", setEntry)
	}
	if setEntry.Detail["field"] != "offset_min" || setEntry.Detail["offset_min"] != 30 {
		t.Fatalf("set detail = %+v", setEntry.Detail)
	}
	clearEntry := audits.entries[1]
	if value, ok := clearEntry.Detail["offset_min"]; !ok || value != nil {
		t.Fatalf("clear detail = %+v, want offset_min null", clearEntry.Detail)
	}
	for i, inTx := range audits.inTx {
		if !inTx {
			t.Fatalf("audit row %d must run inside the write transaction", i)
		}
	}
}

// 跨用户 actor 拒绝；审计失败整体回滚；冷却拒绝不产审计。
func TestSetRejectsAndRollsBack(t *testing.T) {
	now := time.Date(2026, 10, 29, 6, 0, 0, 0, time.UTC)
	store := &fakeStore{}
	svc, audits, _ := newAuditedService(t, store, now, true, 0)
	if _, err := svc.Set(context.Background(), "u1", ptr(30), actorFor("u2")); err == nil ||
		coreerrs.From(err).Code != coreerrs.CodeForbidden {
		t.Fatalf("cross-user actor err = %v, want forbidden", err)
	}
	if len(store.puts) != 0 || len(audits.entries) != 0 {
		t.Fatalf("拒绝写入有副作用: puts=%d audit=%d", len(store.puts), len(audits.entries))
	}
	audits.err = errors.New("audit down")
	if _, err := svc.Set(context.Background(), "u1", ptr(30), actorFor("u1")); err == nil {
		t.Fatal("audit failure must fail the write")
	}
	if store.found || len(store.puts) != 0 {
		t.Fatalf("audit failure was not rolled back: found=%v puts=%d", store.found, len(store.puts))
	}
	audits.err = nil
	audits.entries = nil
	// 冷却窗口内的拒绝也不得写审计。
	store.found = true
	store.pref = coreschedule.TimePref{UserID: "u1", OffsetMin: ptr(10), UpdatedAt: now.Add(-time.Second)}
	svcCool := newService(t, store, now, true, time.Minute)
	if _, err := svcCool.Set(context.Background(), "u1", ptr(20), actorFor("u1")); err == nil {
		t.Fatal("cooldown must reject")
	}
}

// 3b 复审 F1：展示窗必须与计划 fallback 同源——注入的窗口对
// 接管 Window 与槽位；端口故障原样上抛（口径同 Allow）。
// 未注入（nil）=常量对的回归由 TestViewWindowAndSlots 钉住。
func TestViewUsesWindowPort(t *testing.T) {
	now := time.Date(2026, 10, 29, 6, 0, 0, 0, time.UTC)
	store := &fakeStore{}
	audits := &fakeAudit{}
	svc, err := apptimepref.NewService(apptimepref.Deps{
		Store: store, Clock: coreclock.Fixed{T: now},
		Allow:    func(context.Context) (bool, error) { return true, nil },
		Window:   func(context.Context) (int, int, error) { return 405, 465, nil }, // 06:45~07:45
		Cooldown: 30 * time.Second, Audit: audits, Tx: &fakeTx{audit: audits, store: store},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	view, err := svc.Get(context.Background(), "u1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if view.Window.Start != "06:45" || view.Window.End != "07:45" {
		t.Fatalf("window = %+v, want 注入的 06:45~07:45", view.Window)
	}
	if len(view.Slots) != 12 || view.Slots[11].Label != "07:40" {
		t.Fatalf("slots = %d 条，末槽 %+v, want 12 条末槽 07:40", len(view.Slots), view.Slots[len(view.Slots)-1])
	}
	storeDown := &fakeStore{}
	auditsDown := &fakeAudit{}
	svcDown, err := apptimepref.NewService(apptimepref.Deps{
		Store: storeDown, Clock: coreclock.Fixed{T: now},
		Allow: func(context.Context) (bool, error) { return true, nil },
		Window: func(context.Context) (int, int, error) {
			return 0, 0, errors.New("settings down")
		},
		Cooldown: 30 * time.Second, Audit: auditsDown, Tx: &fakeTx{audit: auditsDown, store: storeDown},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if _, err := svcDown.Get(context.Background(), "u1"); err == nil {
		t.Fatal("窗口端口故障必须上抛（故障不是常量窗口）")
	}
}

// 读面窗口与槽位：默认窗口 06:30~07:50，5 分钟粒度共 16 槽。
func TestViewWindowAndSlots(t *testing.T) {
	now := time.Date(2026, 10, 29, 6, 0, 0, 0, time.UTC)
	svc := newService(t, &fakeStore{}, now, true, 30*time.Second)
	view, err := svc.Get(context.Background(), "u1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if view.Window.Start != "06:30" || view.Window.End != "07:50" {
		t.Fatalf("window = %+v", view.Window)
	}
	if len(view.Slots) != 16 {
		t.Fatalf("slots = %d, want 16", len(view.Slots))
	}
	if view.Slots[0].OffsetMin != 0 || view.Slots[0].Label != "06:30" {
		t.Fatalf("首槽 = %+v", view.Slots[0])
	}
	if view.Slots[15].OffsetMin != 75 || view.Slots[15].Label != "07:45" {
		t.Fatalf("末槽 = %+v", view.Slots[15])
	}
	for _, slot := range view.Slots {
		if slot.Disabled || slot.Reason != "" {
			t.Fatalf("开启态槽位不可用: %+v", slot)
		}
	}
}

// 部署开关关闭时槽位仍列出，但全部 disabled 且带原因。
func TestViewSlotsDisabledWhenGateOff(t *testing.T) {
	now := time.Date(2026, 10, 29, 6, 0, 0, 0, time.UTC)
	svc := newService(t, &fakeStore{}, now, false, 30*time.Second)
	view, err := svc.Get(context.Background(), "u1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(view.Slots) != 16 {
		t.Fatalf("slots = %d, want 16", len(view.Slots))
	}
	for _, slot := range view.Slots {
		if !slot.Disabled || slot.Reason == "" {
			t.Fatalf("关闭态槽位应 disabled 且有原因: %+v", slot)
		}
	}
}

// Set 的返回值与 Get 同形：窗口与槽位不因写入而消失。
func TestSetKeepsWindowAndSlots(t *testing.T) {
	now := time.Date(2026, 10, 29, 6, 0, 0, 0, time.UTC)
	svc := newService(t, &fakeStore{}, now, true, 0)
	view, err := svc.Set(context.Background(), "u1", ptr(10), actorFor("u1"))
	if err != nil {
		t.Fatalf("Set: %v", err)
	}
	if view.OffsetMin == nil || *view.OffsetMin != 10 {
		t.Fatalf("offset = %v", view.OffsetMin)
	}
	if view.Window.Start != "06:30" || len(view.Slots) != 16 {
		t.Fatalf("Set 未返回窗口/槽位: %+v", view)
	}
}
