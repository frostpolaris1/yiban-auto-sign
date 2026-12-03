package schedule_test

// 多出口容量口径（批 7）。
//
// 每个出口是独立 GCRA 桶：N 个「已绑定且启用」出口（可用出口）的合计
// 吞吐是 N×每出口速率。
// 判据落在 buildRows（Preview 与 Build 的唯一构建函数）上：
// 容量/缺口/建议与容量截断都必须按合计值算；仍按单出口算时，
// 本可执行的账号会被落 skipped(capacity_released)。

import (
	"context"
	"errors"
	"strings"
	"testing"

	appschedule "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/schedule"
)

// newServiceWithEgressCount 注入可用出口计数端口。
func newServiceWithEgressCount(t *testing.T, w *fakeWindowStore, p *fakePlanStore,
	a fakeAccounts, d *fakeDiscover, count func(context.Context) (int, error)) *appschedule.Service {
	t.Helper()
	tx := &fakeTx{}
	svc, err := appschedule.NewService(appschedule.Deps{
		Windows: w, Plans: p, Accounts: a, Discover: d, Tx: tx,
		Audit:       &fakeAuditRepo{tx: tx},
		EgressCount: count,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	return svc
}

// fixedCount 是固定出口数的计数替身。
func fixedCount(n int) func(context.Context) (int, error) {
	return func(context.Context) (int, error) { return n, nil }
}

// 5 分钟窗口、6 通道 × 3s 的平均耗时：通道吞吐 2/s。
// rate=1、util=1 时单出口容量 300；双出口 600。
// 500 个账号在单出口下缺口 200（200 行被截），双出口下完整落库。
func TestCapacityCountsEnabledEgresses(t *testing.T) {
	w := &fakeWindowStore{task: enabledTask()}
	d := &fakeDiscover{window: platformWindow(6, 30, 6, 35)}
	in := baseInput()
	in.Util = 1.0
	accounts := notifyAccounts(500)

	// 单出口（端口未接）：容量 300，缺口 200。
	single := newServiceWithEgressCount(t, w, &fakePlanStore{}, accounts, d, nil)
	p, err := single.Preview(context.Background(), in)
	if err != nil {
		t.Fatalf("single Preview: %v", err)
	}
	if p.Capacity != 300 || p.Shortfall != 200 {
		t.Fatalf("单出口 capacity/shortfall = %d/%d, want 300/200", p.Capacity, p.Shortfall)
	}

	// 双出口：合计速率 2/s，容量 600，无缺口。
	dual := newServiceWithEgressCount(t, w, &fakePlanStore{}, accounts, d, fixedCount(2))
	p, err = dual.Preview(context.Background(), in)
	if err != nil {
		t.Fatalf("dual Preview: %v", err)
	}
	if p.Capacity != 600 || p.Shortfall != 0 {
		t.Fatalf("双出口 capacity/shortfall = %d/%d, want 600/0", p.Capacity, p.Shortfall)
	}
}

// 容量截断必须按合计值：双出口下 500 行全部落库；
// 把出口数降回 1 重建时，超出的 200 行落 capacity_released。
// 只测 Preview 数字不够——截断发生在 Build。
func TestBuildKeepsRowsWithinMultiEgressCapacity(t *testing.T) {
	in := baseInput()
	in.Util = 1.0
	accounts := notifyAccounts(500)
	d := &fakeDiscover{window: platformWindow(6, 30, 6, 35)}
	store := &fakePlanStore{}

	dual := newServiceWithEgressCount(t,
		&fakeWindowStore{task: enabledTask()}, store, accounts, d, fixedCount(2))
	if _, err := dual.Build(context.Background(), in); err != nil {
		t.Fatalf("dual Build: %v", err)
	}
	if got := len(store.pending); got != 500 {
		t.Fatalf("双出口 pending = %d, want 500（容量够时不得截行）", got)
	}
	if got := skippedCount(store); got != 0 {
		t.Fatalf("双出口 capacity_released = %d, want 0", got)
	}

	// 出口缩回 1：容量 300，重建把超出的 200 行落 capacity_released。
	single := newServiceWithEgressCount(t,
		&fakeWindowStore{task: enabledTask()}, store, accounts, d, fixedCount(1))
	if _, err := single.Build(context.Background(), in); err != nil {
		t.Fatalf("single Build: %v", err)
	}
	if got := len(store.pending); got != 300 {
		t.Fatalf("单出口 pending = %d, want 300", got)
	}
	if got := skippedCount(store); got != 200 {
		t.Fatalf("单出口 capacity_released = %d, want 200", got)
	}
}

// 每 5 分钟片槽数同样按合计吞吐重算：
// 10 分钟窗口、双出口、rate=1 → 每片 600 槽（6 通道×3s 的吞吐恰好 2/s）。
// 900 行应为 600+300，而不是按单出口的静态槽数全部挤进片内取模。
func TestSlotsPerSliceScalesWithEgresses(t *testing.T) {
	w := &fakeWindowStore{task: enabledTask()}
	d := &fakeDiscover{window: platformWindow(6, 30, 6, 40)}
	in := baseInput()
	in.Util = 1.0
	in.SlotsPerSlice = 10 // 装配静态值（单出口口径）
	svc := newServiceWithEgressCount(t, w, &fakePlanStore{}, notifyAccounts(900), d, fixedCount(2))

	p, err := svc.Preview(context.Background(), in)
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if p.Shortfall != 0 {
		t.Fatalf("shortfall = %d, want 0", p.Shortfall)
	}
	if got := p.Histogram[0]; got != 600 {
		t.Fatalf("首片行数 = %d, want 600（双出口片容量）", got)
	}
	if got := p.Histogram[1]; got != 300 {
		t.Fatalf("次片行数 = %d, want 300", got)
	}
	if len(p.Histogram) != 2 {
		t.Fatalf("占用片数 = %d, want 2：%v", len(p.Histogram), p.Histogram)
	}
}

// 计数为 0 或未接端口都按 1：出口表为空时计划口径与既有完全一致，
// 不先于执行面的「无出口可分配」改变容量。
func TestEgressCountZeroFallsBackToSingle(t *testing.T) {
	in := baseInput()
	in.Util = 1.0
	d := &fakeDiscover{window: platformWindow(6, 30, 6, 35)}
	// 窗口 5 分钟、通道吞吐 2/s、rate 1、util 1 → 300。
	const want = 300
	for name, count := range map[string]func(context.Context) (int, error){
		"nil":      nil,
		"zero":     fixedCount(0),
		"negative": fixedCount(-3),
	} {
		svc := newServiceWithEgressCount(t,
			&fakeWindowStore{task: enabledTask()}, &fakePlanStore{}, notifyAccounts(10), d, count)
		p, err := svc.Preview(context.Background(), in)
		if err != nil {
			t.Fatalf("%s Preview: %v", name, err)
		}
		if p.Capacity != want {
			t.Fatalf("%s capacity = %d, want %d（按单出口）", name, p.Capacity, want)
		}
	}
}

// 计数失败必须上抛：静默按单出口算会把本可执行的行截掉。
func TestEgressCountErrorFailsPreviewAndBuild(t *testing.T) {
	boom := errors.New("egress table read failed")
	count := func(context.Context) (int, error) { return 0, boom }
	in := baseInput()
	d := &fakeDiscover{window: platformWindow(6, 30, 6, 35)}

	svc := newServiceWithEgressCount(t,
		&fakeWindowStore{task: enabledTask()}, &fakePlanStore{}, notifyAccounts(10), d, count)
	if _, err := svc.Preview(context.Background(), in); err == nil ||
		!errors.Is(err, boom) || !strings.Contains(err.Error(), "count usable egresses") {
		t.Fatalf("Preview err = %v, want wrapped %v", err, boom)
	}
	if _, err := svc.Build(context.Background(), in); err == nil || !errors.Is(err, boom) {
		t.Fatalf("Build err = %v, want %v", err, boom)
	}
}

// skippedCount 返回假仓储里落 capacity_released 的行数。
func skippedCount(p *fakePlanStore) int {
	n := 0
	for _, result := range p.skipped {
		if result == "capacity_released" {
			n++
		}
	}
	return n
}
