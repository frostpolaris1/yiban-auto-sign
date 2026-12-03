package notify_test

// 投递并发判据：同一行同时只归一个投递者，同一收件人的行保序。
//
// 账本的 claimed_until 租约 + SKIP LOCKED 负责跨实例排他；本文件的用例
// 把账本端口的认领换成「每轮都拿到全部到期行」，只留进程内认领挡双投：
// 两轮 SendDue 重叠时同一行恰投一次、恰记一次尝试。
// 认领只活一轮：投递失败、读错误返回后都必须归还，重试轮仍能投同一行。
// 轮内并发按收件人分组：同一收件人的行不重叠、顺序等于认领顺序，
// 组间并行把千行投递的墙钟压到串行估时的四分之一以下；
// webhook 额度与观测计数在并发下仍是精确值。

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	appnotify "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/notify"
	coremail "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/mail"
	corenotify "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/notify"
)

// errAudienceRead 是收件人复核的瞬时读错误（不是「收件人失效」的结论）。
var errAudienceRead = errors.New("audience read failed")

// leaseIgnoringLedger 让每次认领都返回全部到期行：账本端口不排他，
// 用来证明双投是由进程内认领挡住的，而不是被账本的租约顺手挡住。
type leaseIgnoringLedger struct {
	appnotify.DeliveryLedger
	store *fakeStore
}

func (l leaseIgnoringLedger) ClaimDueForSend(ctx context.Context, now time.Time,
	limit int, _ time.Duration) ([]corenotify.DueDelivery, error) {
	return l.store.ListDueForSend(ctx, now, limit)
}

// gatedAudience 在第一次收件人复核时停住，测试借此让两轮 SendDue 重叠：
// 第一轮已持有该行、尚未落终态，第二轮在这一点上认领同一行。
type gatedAudience struct {
	*fakeAudience
	entered chan struct{}
	gate    chan struct{}
	once    sync.Once
}

func (a *gatedAudience) RecipientActive(ctx context.Context, userID string) (bool, error) {
	a.once.Do(func() { close(a.entered) })
	<-a.gate
	return a.fakeAudience.RecipientActive(ctx, userID)
}

// 两轮 SendDue 同时认领到同一行：只有一轮投递，账本只记一次尝试。
func TestSendDueConcurrentRoundsDeliverRowOnce(t *testing.T) {
	store := newFakeStore()
	clk := newManualClock()
	store.emails["master-1"] = "master-1@example.com"
	sender := &fakeSender{}
	setup := newDelivery(t, store, reviewAudience(), sender, clk, nil)
	dispatchReview(t, setup, store)

	audience := &gatedAudience{
		fakeAudience: reviewAudience(),
		entered:      make(chan struct{}),
		gate:         make(chan struct{}),
	}
	shared := leaseIgnoringLedger{DeliveryLedger: store, store: store}
	// 两轮重叠取同一个 Dispatcher：进程内认领表是它的字段，
	// 跨实例的排他仍由账本租约负责（pg e2e 另钉）。
	dispatcher, err := appnotify.NewDispatcher(appnotify.DispatcherDeps{
		Notes: store, Ledger: shared, Audience: audience, Mail: sender, Clock: clk,
	})
	if err != nil {
		t.Fatalf("NewDispatcher: %v", err)
	}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		errs[0] = dispatcher.SendDue(context.Background())
	}()
	<-audience.entered // 第一轮已认领该行并停在发送前
	secondDone := make(chan struct{})
	go func() {
		defer wg.Done()
		errs[1] = dispatcher.SendDue(context.Background())
		close(secondDone)
	}()
	select {
	case <-secondDone:
	case <-time.After(time.Second):
		// 只是活性兜底，不是断言：认领失效时第二轮也会停在复核上，
		// 这里放行以免挂死。正常实现下第二轮在认领表处微秒级返回，
		// 走不到这个分支；断言的判据始终是下面的端口调用数。
	}
	close(audience.gate)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("第 %d 轮 SendDue: %v", i+1, err)
		}
	}
	if got := sender.calls(); got != 1 {
		t.Fatalf("端口调用 = %d, want 1（同一行不得双投）", got)
	}
	rows := store.deliveryList()
	if len(rows) != 1 || rows[0].Status != corenotify.DeliveryStatusSent || rows[0].Attempts != 1 {
		t.Fatalf("账本 = %+v, want 单行 sent/attempts=1", rows)
	}
}

// 失败后认领必须归还：重试轮仍能投同一行（否则该行在本进程内永久不可投）。
func TestSendDueReleasesRowClaimAfterFailure(t *testing.T) {
	store := newFakeStore()
	clk := newManualClock()
	store.emails["master-1"] = "master-1@example.com"
	sender := &fakeSender{results: []error{
		&coremail.DeliveryError{Kind: coremail.KindConnect, Retryable: true},
	}}
	dispatcher := newDelivery(t, store, reviewAudience(), sender, clk, nil)
	dispatchReview(t, dispatcher, store)

	if err := dispatcher.SendDue(context.Background()); err != nil {
		t.Fatalf("SendDue: %v", err)
	}
	if got := sender.calls(); got != 1 {
		t.Fatalf("首轮 calls=%d, want 1", got)
	}
	clk.Advance(time.Minute)
	if err := dispatcher.SendDue(context.Background()); err != nil {
		t.Fatalf("SendDue 2: %v", err)
	}
	if got := sender.calls(); got != 2 {
		t.Fatalf("重试轮 calls=%d, want 2（认领未归还）", got)
	}
	if rows := store.deliveryList(); rows[0].Status != corenotify.DeliveryStatusSent {
		t.Fatalf("重试后状态 = %s, want sent", rows[0].Status)
	}
}

// 发送前读错误返回后认领同样归还：下一轮能重新投同一行。
func TestSendDueReleasesRowClaimAfterReadError(t *testing.T) {
	store := newFakeStore()
	clk := newManualClock()
	audience := reviewAudience()
	store.emails["master-1"] = "master-1@example.com"
	sender := &fakeSender{}
	dispatcher := newDelivery(t, store, audience, sender, clk, nil)
	dispatchReview(t, dispatcher, store)

	audience.activeErr = map[string]error{"master-1": errAudienceRead}
	if err := dispatcher.SendDue(context.Background()); err == nil {
		t.Fatalf("读错误应上抛")
	}
	if got := sender.calls(); got != 0 {
		t.Fatalf("读错误仍发送: calls=%d", got)
	}
	delete(audience.activeErr, "master-1")
	if err := dispatcher.SendDue(context.Background()); err != nil {
		t.Fatalf("第二轮 SendDue: %v", err)
	}
	if got := sender.calls(); got != 1 {
		t.Fatalf("第二轮 calls=%d, want 1（读错误后认领未归还）", got)
	}
}
