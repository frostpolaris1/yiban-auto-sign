package assembly

// workerDeps 与 appworker.Deps 的两道镜像判据。
//
// 1. 字段镜像：Depst 新增字段时，workerDeps 必须有同名同类型的字段。
// 2. 搬运镜像：buildWorkerDeps 必须把每个字段原样带进 Deps。
// 只做第 1 条不够——删掉一行赋值时字段仍在，编译通过且无人会红；
// 漏传可选端口是静默降级（选图缺失 → photo_missing 跳过，通知缺失 → 事件不发）。
// Limiter 由 buildWorkerDeps 派生（或由 limiter 共享实例传入），故两处都豁免。

import (
	"context"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/config"
	appworker "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/worker"
	corerate "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/rate"
)

// 派生缺省：配置 0 时按 0.8×租约（线上默认生效）；显式值原样返回。
func TestWorkerAttemptBudgetDerivesFromLease(t *testing.T) {
	cases := []struct {
		name   string
		budget time.Duration
		lease  time.Duration
		want   time.Duration
	}{
		{"derived", 0, 120 * time.Second, 96 * time.Second},
		{"explicit", 70 * time.Second, 120 * time.Second, 70 * time.Second},
		{"derived-short-lease", 0, 30 * time.Second, 24 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := workerAttemptBudget(&config.Config{
				TaskLease: tc.lease, AttemptBudget: tc.budget,
			})
			if got != tc.want {
				t.Fatalf("workerAttemptBudget = %v, want %v", got, tc.want)
			}
			if got >= tc.lease {
				t.Fatalf("预算 %v 未小于租约 %v：回收器会在持有者还活着时回收", got, tc.lease)
			}
		})
	}
}

func TestWorkerDepsMirrorsDeps(t *testing.T) {
	depsT := reflect.TypeOf(appworker.Deps{})
	wdT := reflect.TypeOf(workerDeps{})
	mirrored := make(map[string]bool, wdT.NumField())

	for i := 0; i < depsT.NumField(); i++ {
		f := depsT.Field(i)
		if f.Name == "Limiter" {
			continue
		}
		want := strings.ToLower(f.Name[:1]) + f.Name[1:]
		got, ok := wdT.FieldByName(want)
		if !ok {
			t.Errorf("workerDeps 缺字段 %s（appworker.Deps.%s）", want, f.Name)
			continue
		}
		mirrored[f.Name] = true
		if got.Type != f.Type {
			t.Errorf("workerDeps.%s 类型 = %v, want %v", want, got.Type, f.Type)
		}
	}
	for i := 0; i < wdT.NumField(); i++ {
		name := wdT.Field(i).Name
		// limiter 是共享限速器的可选注入位：Deps.Limiter 由 buildWorkerDeps
		// 从它派生（为空时按配置新建），故不参与字段镜像。
		if name == "limiter" {
			continue
		}
		exported := strings.ToUpper(name[:1]) + name[1:]
		if !mirrored[exported] {
			t.Errorf("workerDeps.%s 在 appworker.Deps 里没有对应字段", name)
		}
	}
}

// 搬运镜像：每个字段用可比较的哨兵值传入，必须原样出现在 Deps 里。
func TestWorkerDepsPassesEveryFieldThrough(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	want := workerDeps{
		store:        &fakeStoreSentinel{},
		creds:        &fakeCredsSentinel{},
		signer:       &fakeSignerSentinel{},
		egress:       &fakeEgressSentinel{},
		clock:        fixedClock{},
		location:     loc,
		locations:    &fakeLocationsSentinel{},
		photos:       &fakePhotosSentinel{},
		notifier:     &fakeNotifierSentinel{},
		alerts:       &fakeAlertsSentinel{},
		picker:       &fakePickerSentinel{},
		logger:       logger,
		paused:       pauseGateSentinel,
		limiter:      corerate.NewLimiter(1, 1),
		settle:       &fakeSettleSentinel{},
		observeBatch: observeBatchSentinel,
		// 哨兵取非零：0 在端口语义里是"不设限"，用它测不出搬运。
		attemptBudget:           7 * time.Second,
		submitReconcileCooldown: 11 * time.Second,
	}
	got := buildWorkerDeps(&config.Config{}, want)

	if got.Store != want.store {
		t.Error("Store 未原样搬运")
	}
	if got.Creds != want.creds {
		t.Error("Creds 未原样搬运")
	}
	if got.Signer != want.signer {
		t.Error("Signer 未原样搬运")
	}
	if got.Egress != want.egress {
		t.Error("Egress 未原样搬运")
	}
	if got.Clock != want.clock {
		t.Error("Clock 未原样搬运")
	}
	if got.Location != want.location {
		t.Error("Location 未原样搬运")
	}
	if got.Locations != want.locations {
		t.Error("Locations 未原样搬运")
	}
	if got.Photos != want.photos {
		t.Error("Photos 未原样搬运")
	}
	if got.Notifier != want.notifier {
		t.Error("Notifier 未原样搬运")
	}
	if got.Alerts != want.alerts {
		t.Error("Alerts 未原样搬运")
	}
	if got.Picker != want.picker {
		t.Error("Picker 未原样搬运")
	}
	if got.Logger != want.logger {
		t.Error("Logger 未原样搬运")
	}
	if got.Paused == nil || reflect.ValueOf(got.Paused).Pointer() != reflect.ValueOf(pauseGateSentinel).Pointer() {
		t.Error("Paused 未原样搬运")
	}
	if got.Limiter == nil {
		t.Error("Limiter 未派生")
	}
	// 共享实例必须原样搬运：交互面与 worker 同闸同预算（批 abs R1 / F2）。
	if got.Limiter != want.limiter {
		t.Error("Limiter 未原样搬运共享实例")
	}
	if got.Settle != want.settle {
		t.Error("Settle 未原样搬运")
	}
	if got.ObserveBatch == nil || reflect.ValueOf(got.ObserveBatch).Pointer() != reflect.ValueOf(want.observeBatch).Pointer() {
		t.Error("ObserveBatch 未原样搬运")
	}
	// 覆盖率判据：want 必须为 workerDeps 的每个字段设哨兵，
	// 且每个哨兵必须原样出现在 Deps 里。新增字段漏进本判据即红——
	// 上面 10 条是手写枚举，只覆盖写明的那几个字段（OCR C2 四轮 P3）。
	// 用 IsZero 而不是 Interface()：workerDeps 字段未导出，取接口值会 panic。
	gotV, wantV := reflect.ValueOf(got), reflect.ValueOf(want)
	wt := reflect.TypeOf(want)
	for i := 0; i < wt.NumField(); i++ {
		name := wt.Field(i).Name
		if wantV.Field(i).IsZero() {
			t.Fatalf("want.%s 未设哨兵：workerDeps 新增字段必须纳入本判据", name)
		}
		gf := gotV.FieldByName(strings.ToUpper(name[:1]) + name[1:])
		if !gf.IsValid() || gf.IsZero() {
			t.Errorf("%s 未原样搬运", name)
		}
	}
}

// ---- 哨兵：只用于指针同一性比较，方法一律 panic ----

type fakeStoreSentinel struct{ appworker.Store }

type fakeCredsSentinel struct{ appworker.Credentials }

type fakeSignerSentinel struct{ appworker.Signer }

type fakeEgressSentinel struct{ appworker.Egress }

type fakeLocationsSentinel struct{ appworker.LocationSource }

type fakePhotosSentinel struct{ appworker.PhotoSource }

type fakeNotifierSentinel struct{ appworker.Notifier }

type fakeAlertsSentinel struct{ appworker.Alerts }

type fakePickerSentinel struct{ appworker.TaskPicker }

type fakeSettleSentinel struct{ appworker.SettleObserver }

// pauseGateSentinel 是暂停门的哨兵函数：指针同一性比较用。
func pauseGateSentinel(context.Context) (bool, error) { return false, nil }

// observeBatchSentinel 是批次观测的哨兵函数：指针同一性比较用。
func observeBatchSentinel(time.Duration, bool) {}

// fixedClock 是零值可比较的时钟哨兵。
type fixedClock struct{}

func (fixedClock) Now() time.Time { return time.Unix(0, 0) }
