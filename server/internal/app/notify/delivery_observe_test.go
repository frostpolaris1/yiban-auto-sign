package notify_test

// 投递观测端口判据：每次发送尝试按渠道×结果记一笔，跳过与终态同源，
// 耗时取自真实发送区间；未装端口时投递行为不变。
//
// 端口在 DispatcherDeps.Delivery，实现是 adapters/metrics 的收集器。
// 重试的每次失败各记一笔（观测的是发送行为，不是账本终态）。

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	appnotify "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/notify"
	coremail "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/mail"
	corenotify "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/notify"
)

// recordingDelivery 攒观测输出：渠道、结果词与耗时一一对应。
// 并发轮次会同时观测，写入与快照都过锁；断言口径不变。
type recordingDelivery struct {
	mu       sync.Mutex
	channels []string
	results  []string
	durs     []time.Duration
}

func (r *recordingDelivery) ObserveDelivery(channel, result string, dur time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.channels = append(r.channels, channel)
	r.results = append(r.results, result)
	r.durs = append(r.durs, dur)
}

// snapshot 返回结果词与耗时的副本，供并发用例在轮次结束后读。
func (r *recordingDelivery) snapshot() ([]string, []time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.results...), append([]time.Duration(nil), r.durs...)
}

// advancingSender 在发送期间推进时钟：让观测耗时不等于零，钉住计时接线。
type advancingSender struct {
	inner *fakeSender
	clk   *manualClock
	dur   time.Duration
}

func (s *advancingSender) Send(ctx context.Context, msg coremail.Message) error {
	s.clk.Advance(s.dur)
	return s.inner.Send(ctx, msg)
}

// newObservingDispatcher 构造带投递观测端口的服务（邮件渠道）。
func newObservingDispatcher(t *testing.T, store *fakeStore, audience *fakeAudience,
	mail coremail.Sender, clk *manualClock, rec *recordingDelivery) *appnotify.Dispatcher {
	t.Helper()
	dispatcher, err := appnotify.NewDispatcher(appnotify.DispatcherDeps{
		Notes: store, Ledger: store, Audience: audience,
		Mail: mail, Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Delivery: rec,
	})
	if err != nil {
		t.Fatalf("NewDispatcher: %v", err)
	}
	return dispatcher
}

func emailAudience() *fakeAudience {
	return &fakeAudience{
		subscribers: []corenotify.Subscriber{overriding("master-1", "master-1@example.com",
			map[corenotify.Pair]bool{
				{Category: corenotify.CategoryReviewPending, Channel: corenotify.ChannelEmail}:   true,
				{Category: corenotify.CategoryReviewPending, Channel: corenotify.ChannelWebhook}: false,
			})},
		phones: map[string]string{"acct-1": "13800000001"},
	}
}

func reviewEvent() corenotify.Event {
	return corenotify.Event{
		Category: corenotify.CategoryReviewPending, SchoolID: "school-1",
		AccountID: "acct-1", DedupeKey: "review_pending/acct-1/observe-1",
	}
}

// 成功投递：记 sent 一笔，耗时覆盖真实发送区间。
func TestDeliveryObserverRecordsSent(t *testing.T) {
	store := newFakeStore()
	clk := newManualClock()
	store.emails["master-1"] = "master-1@example.com"
	inner := &fakeSender{}
	mail := &advancingSender{inner: inner, clk: clk, dur: 2 * time.Second}
	var rec recordingDelivery
	dispatcher := newObservingDispatcher(t, store, emailAudience(), mail, clk, &rec)

	if err := dispatcher.Dispatch(context.Background(), reviewEvent()); err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	if err := dispatcher.SendDue(context.Background()); err != nil {
		t.Fatalf("SendDue: %v", err)
	}
	if len(rec.results) != 1 || rec.results[0] != corenotify.DeliveryStatusSent {
		t.Fatalf("观测结果 = %v, want [sent]", rec.results)
	}
	if len(rec.channels) != 1 || rec.channels[0] != string(corenotify.ChannelEmail) {
		t.Fatalf("观测渠道 = %v, want [email]", rec.channels)
	}
	if len(rec.durs) != 1 || rec.durs[0] != 2*time.Second {
		t.Fatalf("观测耗时 = %v, want [2s]", rec.durs)
	}
}

// 失败按每次尝试记账：重试前的失败也是投递结果，账本仍走重排。
func TestDeliveryObserverRecordsFailedPerAttempt(t *testing.T) {
	store := newFakeStore()
	clk := newManualClock()
	store.emails["master-1"] = "master-1@example.com"
	mail := &fakeSender{results: []error{
		&coremail.DeliveryError{Kind: coremail.KindConnect, Retryable: true},
		&coremail.DeliveryError{Kind: coremail.KindAuth, Retryable: false},
	}}
	var rec recordingDelivery
	dispatcher := newObservingDispatcher(t, store, emailAudience(), mail, clk, &rec)

	if err := dispatcher.Dispatch(context.Background(), reviewEvent()); err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	if err := dispatcher.SendDue(context.Background()); err != nil {
		t.Fatalf("SendDue: %v", err)
	}
	// 第一次失败的重排队在 +1min：推进时钟让第二轮认领到同一行。
	clk.Advance(time.Minute)
	if err := dispatcher.SendDue(context.Background()); err != nil {
		t.Fatalf("SendDue 2: %v", err)
	}
	if len(rec.results) != 2 {
		t.Fatalf("观测笔数 = %d, want 2（每次尝试一笔）", len(rec.results))
	}
	for _, got := range rec.results {
		if got != corenotify.DeliveryStatusFailed {
			t.Fatalf("观测结果 = %v, want failed", rec.results)
		}
	}
	// 不可重试错误直接落终态 failed：指标与账本口径一致。
	if rows := store.deliveryList(); len(rows) != 1 || rows[0].Status != corenotify.DeliveryStatusFailed {
		t.Fatalf("账本 = %+v, want failed 终态", rows)
	}
}

// 端口缺席的跳过路径也走观测：mail 未配置 → skipped，账本同为 skipped。
func TestDeliveryObserverSkipsWithLedger(t *testing.T) {
	store := newFakeStore()
	clk := newManualClock()
	store.emails["master-1"] = "master-1@example.com"
	var rec recordingDelivery
	// Mail 为 nil：到期行落 skipped(smtp_not_configured)。
	dispatcher, err := appnotify.NewDispatcher(appnotify.DispatcherDeps{
		Notes: store, Ledger: store, Audience: emailAudience(),
		Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Delivery: &rec,
	})
	if err != nil {
		t.Fatalf("NewDispatcher: %v", err)
	}
	if err := dispatcher.Dispatch(context.Background(), reviewEvent()); err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	if err := dispatcher.SendDue(context.Background()); err != nil {
		t.Fatalf("SendDue: %v", err)
	}
	if len(rec.results) != 1 || rec.results[0] != corenotify.DeliveryStatusSkipped {
		t.Fatalf("观测结果 = %v, want [skipped]", rec.results)
	}
	if len(rec.durs) != 1 || rec.durs[0] != 0 {
		t.Fatalf("跳过不应产生时延样本: %v", rec.durs)
	}
	if rows := store.deliveryList(); len(rows) != 1 || rows[0].Status != corenotify.DeliveryStatusSkipped {
		t.Fatalf("账本 = %+v, want skipped", rows)
	}
}

// 重复事件不重复计数：第二次 Dispatch 命中唯一键拿回既有 skipped 行，
// MarkSkipped 的 WHERE status='pending' 是空操作，指标不得再 +1。
func TestDeliveryObserverNoDoubleCountOnDuplicate(t *testing.T) {
	store := newFakeStore()
	clk := newManualClock()
	store.emails["master-1"] = "master-1@example.com"
	var rec recordingDelivery
	// Mail 为 nil：每次入账都走 pending→skipped 的直达路径。
	dispatcher, err := appnotify.NewDispatcher(appnotify.DispatcherDeps{
		Notes: store, Ledger: store, Audience: emailAudience(),
		Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Delivery: &rec,
	})
	if err != nil {
		t.Fatalf("NewDispatcher: %v", err)
	}
	if err := dispatcher.Dispatch(context.Background(), reviewEvent()); err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	if len(rec.results) != 1 || rec.results[0] != corenotify.DeliveryStatusSkipped {
		t.Fatalf("首次观测 = %v, want [skipped]", rec.results)
	}
	// 重放同一事件：账本行已 skipped，重复的 markSkipped 是空操作。
	if err := dispatcher.Dispatch(context.Background(), reviewEvent()); err != nil {
		t.Fatalf("Dispatch 2: %v", err)
	}
	if len(rec.results) != 1 {
		t.Fatalf("重复事件重复计数: %v, want 仍为 1 笔", rec.results)
	}
	if rows := store.deliveryList(); len(rows) != 1 || rows[0].Status != corenotify.DeliveryStatusSkipped {
		t.Fatalf("账本 = %+v, want 单行 skipped", rows)
	}
}

// 收件人失效的 skipInactive 同样记账（b8 接线点），结果词同为 skipped。
func TestDeliveryObserverInactiveRecipient(t *testing.T) {
	store := newFakeStore()
	clk := newManualClock()
	store.emails["master-1"] = "master-1@example.com"
	audience := emailAudience()
	audience.inactive = map[string]bool{"master-1": true}
	var rec recordingDelivery
	dispatcher := newObservingDispatcher(t, store, audience, &fakeSender{}, clk, &rec)
	if err := dispatcher.Dispatch(context.Background(), reviewEvent()); err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	if err := dispatcher.SendDue(context.Background()); err != nil {
		t.Fatalf("SendDue: %v", err)
	}
	if len(rec.results) != 1 || rec.results[0] != corenotify.DeliveryStatusSkipped {
		t.Fatalf("观测结果 = %v, want [skipped]", rec.results)
	}
}

// webhook 成功路径：渠道词记 webhook，结果词与邮件共用词表。
func TestDeliveryObserverWebhookChannel(t *testing.T) {
	store := newFakeStore()
	clk := newManualClock()
	var rec recordingDelivery
	hook := &fakeWebhookSender{}
	dispatcher, err := appnotify.NewDispatcher(appnotify.DispatcherDeps{
		Notes: store, Ledger: store,
		Audience: &fakeAudience{
			subscribers: []corenotify.Subscriber{overriding("master-1", "master-1@example.com",
				webhookOnly(corenotify.CategoryReviewPending))},
			phones: map[string]string{"acct-1": "13800000001"},
		},
		Webhook: hook, WebhookCooldown: time.Minute, WebhookDailyMax: 10,
		Location: time.UTC, Clock: clk,
		Logger:   slog.New(slog.NewTextHandler(new(bytes.Buffer), nil)),
		Delivery: &rec,
	})
	if err != nil {
		t.Fatalf("NewDispatcher: %v", err)
	}
	if err := dispatcher.Dispatch(context.Background(), reviewEvent()); err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	if err := dispatcher.SendDue(context.Background()); err != nil {
		t.Fatalf("SendDue: %v", err)
	}
	if len(rec.results) != 1 || rec.results[0] != corenotify.DeliveryStatusSent {
		t.Fatalf("观测结果 = %v, want [sent]", rec.results)
	}
	if len(rec.channels) != 1 || rec.channels[0] != string(corenotify.ChannelWebhook) {
		t.Fatalf("观测渠道 = %v, want [webhook]", rec.channels)
	}
}

// 负向：端口为 nil 时投递照常，不 panic（存量 suite 全走这条路，
// 这里补一条显式谓词钉住「观测缺席不是错误」）。
func TestDeliveryWithoutObserverUnchanged(t *testing.T) {
	store := newFakeStore()
	clk := newManualClock()
	store.emails["master-1"] = "master-1@example.com"
	mail := &fakeSender{}
	dispatcher := newDelivery(t, store, emailAudience(), mail, clk, nil)
	if err := dispatcher.Dispatch(context.Background(), reviewEvent()); err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	if err := dispatcher.SendDue(context.Background()); err != nil {
		t.Fatalf("SendDue: %v", err)
	}
	rows := store.deliveryList()
	if len(rows) != 1 || rows[0].Status != corenotify.DeliveryStatusSent {
		t.Fatalf("无端口投递结果 = %+v, want sent", rows)
	}
}
