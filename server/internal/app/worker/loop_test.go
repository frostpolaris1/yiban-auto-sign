package worker

// Loop 的单元测试：停机三步的语义。
//
// # 功能
// 钉住停机判据：Stop 先停领取、等在飞结算、
// 返回残余 running 数；超时按 ctx 错误返回。
// 全部依赖注入替身，本文件**不**连数据库。
//
// # 口径
// 在飞 = 一次进行中的 Step 调用。Stop 返回只在在飞返回之后。

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	coreclock "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
)

// fakeStepper 是可阻塞的 Stepper 替身。
type fakeStepper struct {
	mu      sync.Mutex
	steps   int
	begun   chan struct{} // 首次 Step 进入时关闭
	release chan struct{} // 放行在飞
}

func (f *fakeStepper) Step(context.Context, int) (int, error) {
	f.mu.Lock()
	f.steps++
	n := f.steps
	f.mu.Unlock()
	if n == 1 && f.begun != nil {
		close(f.begun)
	}
	<-f.release
	return 1, nil
}

func (f *fakeStepper) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.steps
}

// fakeCounter 是 RunningCounter 替身。
type fakeCounter struct{ n int64 }

func (f *fakeCounter) CountRunning(context.Context) (int64, error) { return f.n, nil }

// newLoopForTest 是停机测试的构造助手：不记录 EngineState，
// 时刻取系统墙钟的当时值（本组测试不判时刻，只判停机顺序）。
func newLoopForTest(svc Stepper, counter RunningCounter, interval time.Duration, limit int) *Loop {
	return NewLoop(svc, counter, coreclock.System{}, nil, interval, limit)
}

func TestLoopStopWaitsForInFlight(t *testing.T) {
	begun := make(chan struct{})
	release := make(chan struct{})
	svc := &fakeStepper{begun: begun, release: release}
	loop := newLoopForTest(svc, &fakeCounter{}, 10*time.Millisecond, 1)
	_ = loop.Start()

	select {
	case <-begun:
	case <-time.After(2 * time.Second):
		t.Fatal("Step 未被启动")
	}

	type stopResult struct {
		remain int64
		err    error
	}
	resCh := make(chan stopResult, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() {
		n, err := loop.Stop(ctx)
		resCh <- stopResult{n, err}
	}()

	// 在飞未放行时 Stop 不得返回：这是「先停领取、再等在飞」的判据。
	select {
	case r := <-resCh:
		t.Fatalf("Stop 在在飞结算前返回: remain=%d err=%v", r.remain, r.err)
	case <-time.After(200 * time.Millisecond):
	}

	close(release)
	select {
	case r := <-resCh:
		if r.err != nil {
			t.Fatalf("Stop: %v", r.err)
		}
		if r.remain != 0 {
			t.Fatalf("remain = %d, want 0", r.remain)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("放行后 Stop 未返回")
	}
}

func TestLoopStopCancelsInFlightOnTimeout(t *testing.T) {
	// 预算到点：Stop 取消在飞并等它收尾，然后正常返回。
	// 调用方（assembly）随后关连接池——不先收尾，结算写不进去。
	st := &ctxStepper{begun: make(chan struct{}), ended: make(chan struct{})}
	loop := newLoopForTest(st, &fakeCounter{n: 1}, 10*time.Millisecond, 1)
	_ = loop.Start()

	select {
	case <-st.begun:
	case <-time.After(2 * time.Second):
		t.Fatal("Step 未被启动")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	remain, err := loop.Stop(ctx)
	if err != nil {
		t.Fatalf("Stop: %v（在飞收尾后应正常返回）", err)
	}
	if remain != 1 {
		t.Fatalf("remain = %d, want 1", remain)
	}
	if !st.wasCancelled() {
		t.Fatal("在飞 Step 的 ctx 未被取消：关池后结算会写不进去")
	}
	select {
	case <-st.ended:
	default:
		t.Fatal("Stop 在在飞收尾前返回")
	}
}

// TestLoopStopGivesUpWhenStepIgnoresCancel：在飞不理会取消时，Stop 等
// drainSettle 后按 ctx 错误返回，残余行交给租约回收。
func TestLoopStopGivesUpWhenStepIgnoresCancel(t *testing.T) {
	begun := make(chan struct{})
	release := make(chan struct{})
	defer close(release) // 测试结束后放行，避免 goroutine 泄漏
	svc := &fakeStepper{begun: begun, release: release}
	loop := newLoopForTest(svc, &fakeCounter{}, 10*time.Millisecond, 1)
	_ = loop.Start()

	select {
	case <-begun:
	case <-time.After(2 * time.Second):
		t.Fatal("Step 未被启动")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := coreclock.System{}.Now()
	remain, err := loop.Stop(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Stop err = %v, want DeadlineExceeded", err)
	}
	if remain != 0 {
		t.Fatalf("remain = %d, want 0 on timeout", remain)
	}
	if waited := time.Since(start); waited < drainSettle {
		t.Fatalf("Stop 只等了 %v：应给在飞 drainSettle 收尾机会", waited)
	}
}

// ctxStepper 的 Step 只在 ctx 取消后返回，用来判「预算到点后取消在飞」。
type ctxStepper struct {
	begun chan struct{}
	ended chan struct{}
	once  sync.Once

	mu        sync.Mutex
	started   bool
	cancelled bool
}

func (s *ctxStepper) Step(ctx context.Context, _ int) (int, error) {
	s.mu.Lock()
	first := !s.started
	s.started = true
	s.mu.Unlock()
	if first {
		close(s.begun)
	}
	<-ctx.Done()
	s.mu.Lock()
	s.cancelled = true
	s.mu.Unlock()
	s.once.Do(func() { close(s.ended) })
	return 0, ctx.Err()
}

func (s *ctxStepper) wasCancelled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cancelled
}

type recordingCounter struct {
	called, bounded bool
}

func (c *recordingCounter) CountRunning(ctx context.Context) (int64, error) {
	c.called = true
	_, c.bounded = ctx.Deadline()
	return 1, nil
}

func TestLoopStopBoundsCountRunningContext(t *testing.T) {
	release := make(chan struct{})
	close(release)
	counter := &recordingCounter{}
	loop := newLoopForTest(&fakeStepper{release: release}, counter, time.Second, 1)
	if err := loop.Start(); err != nil {
		t.Fatal(err)
	}
	if n, err := loop.Stop(context.Background()); err != nil || n != 1 || !counter.bounded {
		t.Fatalf("Stop = (%d, %v), bounded = %v", n, err, counter.bounded)
	}
}

func TestLoopStopWithoutStartIsImmediate(t *testing.T) {
	counter := &recordingCounter{}
	loop := newLoopForTest(&fakeStepper{}, counter, time.Second, 1)
	remain, err := loop.Stop(context.Background())
	if counter.called {
		t.Fatal("CountRunning called before Start")
	}
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if remain != 0 {
		t.Fatalf("remain = %d, want 0", remain)
	}
}

func TestLoopStopsClaimingAfterStop(t *testing.T) {
	// Step 恒立即完成（release 预先关闭）：不等在飞的场景已有
	// TestLoopStopWaitsForInFlight 钉住，这里只钉「Stop 返回后零新领取」。
	release := make(chan struct{})
	close(release)
	svc := &fakeStepper{release: release}
	loop := newLoopForTest(svc, &fakeCounter{}, 5*time.Millisecond, 1)
	_ = loop.Start()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := loop.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	n1 := svc.count()
	time.Sleep(30 * time.Millisecond) // 数倍于间隔：期间不该有任何新 Step
	if n2 := svc.count(); n2 != n1 {
		t.Fatalf("Stop 后仍有新领取：at-return=%d after-wait=%d", n1, n2)
	}
}

// TestLoopStartAfterStopFails 钉住 Stop 之后不能再 Start。
// Stop 会关闭 done 通道；未启动过的实例 Start 后 run() 的
// defer close(done) 会二次关闭，直接 panic。
func TestLoopStartAfterStopFails(t *testing.T) {
	loop := newLoopForTest(&fakeStepper{release: make(chan struct{})}, &fakeCounter{}, time.Second, 1)
	if _, err := loop.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := loop.Start(); err == nil {
		t.Fatal("Stop 之后 Start 必须返回错误，不得启动循环")
	}
}

// TestLoopRestartAfterStopFails 覆盖已启动实例的同一条边界。
func TestLoopRestartAfterStopFails(t *testing.T) {
	release := make(chan struct{})
	close(release)
	loop := newLoopForTest(&fakeStepper{release: release}, &fakeCounter{}, 5*time.Millisecond, 1)
	if err := loop.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := loop.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := loop.Start(); err == nil {
		t.Fatal("Stop 之后 Start 必须返回错误")
	}
}

// 停机与下一轮计时器可以同时就绪。放行首轮后不能再进入 Step。
func TestLoopStopPreventsNextStep(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for i := 0; i < 32; i++ {
		begun, release := make(chan struct{}), make(chan struct{})
		svc := &fakeStepper{begun: begun, release: release}
		loop := newLoopForTest(svc, &fakeCounter{}, time.Nanosecond, 1)
		if err := loop.Start(); err != nil {
			t.Fatal(err)
		}
		select {
		case <-begun:
		case <-ctx.Done():
			close(release)
			_, _ = loop.Stop(ctx)
			t.Fatal(ctx.Err())
		}
		go func() {
			select {
			case <-loop.stop:
			case <-ctx.Done():
			}
			close(release)
		}()
		if _, err := loop.Stop(ctx); err != nil {
			t.Fatal(err)
		}
		if got := svc.count(); got != 1 {
			t.Fatalf("iteration %d: Step called %d times, want 1", i, got)
		}
	}
}
