package notify_test

// 一轮内的并发判据：按收件人分组，组内串行、组间并行。
//
// 并发上限 8 组在途；同一收件人的多条行不重叠、顺序等于认领顺序；
// 千行假投递的墙钟低于串行估时的四分之一；webhook 当日额度在并发下
// 仍是精确上限（额度判定与发送整段串行）；观测每行恰一次。

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	appnotify "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/notify"
	coremail "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/mail"
	corenotify "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/notify"
)

// probeSender 记录发送顺序与在途峰值（全局与按收件人），可让首条发送停住：
// 并行投同一收件人时会乱序、按收件人的峰值会 >1；delay 制造可度量的墙钟差。
type probeSender struct {
	mu         sync.Mutex
	delay      time.Duration
	holdFirst  map[string]time.Duration
	starts     map[string]int
	inflight   map[string]int
	peak       map[string]int
	global     int
	globalPeak int
	order      []string
}

func newProbeSender() *probeSender {
	return &probeSender{
		holdFirst: map[string]time.Duration{},
		starts:    map[string]int{},
		inflight:  map[string]int{},
		peak:      map[string]int{},
	}
}

func (s *probeSender) Send(_ context.Context, msg coremail.Message) error {
	s.mu.Lock()
	s.starts[msg.To]++
	first := s.starts[msg.To] == 1
	hold := s.holdFirst[msg.To]
	s.inflight[msg.To]++
	s.global++
	if s.inflight[msg.To] > s.peak[msg.To] {
		s.peak[msg.To] = s.inflight[msg.To]
	}
	if s.global > s.globalPeak {
		s.globalPeak = s.global
	}
	delay := s.delay
	s.mu.Unlock()

	if first && hold > 0 {
		time.Sleep(hold)
	}
	if delay > 0 {
		time.Sleep(delay)
	}

	s.mu.Lock()
	s.order = append(s.order, msg.To+"\x00"+msg.Subject)
	s.inflight[msg.To]--
	s.global--
	s.mu.Unlock()
	return nil
}

func (s *probeSender) calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.order)
}

// orderFor 返回某收件地址的发送完成顺序（主题列表）。
func (s *probeSender) orderFor(to string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, item := range s.order {
		if subject, ok := strings.CutPrefix(item, to+"\x00"); ok {
			out = append(out, subject)
		}
	}
	return out
}

func (s *probeSender) peakFor(to string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peak[to]
}

func (s *probeSender) peakGlobal() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.globalPeak
}

// keyedSender 按收件地址返回预设错误，并发下只加计数。
type keyedSender struct {
	mu   sync.Mutex
	fail map[string]error
	n    int
}

func (s *keyedSender) Send(_ context.Context, msg coremail.Message) error {
	s.mu.Lock()
	s.n++
	s.mu.Unlock()
	return s.fail[msg.To]
}

func (s *keyedSender) calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.n
}

// seedRow 造一条到期账本行（收件地址已在 store.emails 登记）。
func seedRow(t *testing.T, store *fakeStore, clk *manualClock, userID, title, body string,
	channel corenotify.Channel) {
	t.Helper()
	ctx := context.Background()
	past := clk.Now().Add(-time.Minute)
	note, err := store.Insert(ctx, corenotify.NotificationInsert{
		UserID: userID, Category: corenotify.CategoryReviewPending,
		DedupeKey: "seed/" + userID + "/" + title, Title: title, Body: body,
		CreatedAt: clk.Now(),
	})
	if err != nil {
		t.Fatalf("Insert: %v", err)
	}
	if _, err := store.InsertPending(ctx, corenotify.DeliveryInsert{
		NotificationID: note.ID, UserID: userID, Channel: channel, NextRetryAt: &past,
	}); err != nil {
		t.Fatalf("InsertPending: %v", err)
	}
}

// seedUserRows 为一个收件人登记地址并造 n 条到期邮件行。
func seedUserRows(t *testing.T, store *fakeStore, clk *manualClock, userID string, n int) {
	t.Helper()
	store.emails[userID] = userID + "@example.com"
	for i := 0; i < n; i++ {
		seedRow(t, store, clk, userID, fmt.Sprintf("row-%02d", i), "body", corenotify.ChannelEmail)
	}
}

// 同一收件人的多条行保序：组内串行，顺序等于认领顺序，在途峰值恒为 1。
// 首条按收件人停住 25ms：若同收件人的行并行投，后行会先完成。
func TestSendDueKeepsPerRecipientOrder(t *testing.T) {
	store := newFakeStore()
	clk := newManualClock()
	sender := newProbeSender()
	sender.holdFirst["owner@example.com"] = 25 * time.Millisecond
	dispatcher, err := appnotify.NewDispatcher(appnotify.DispatcherDeps{
		Notes: store, Ledger: store, Audience: &fakeAudience{},
		Mail: sender, MailCooldown: time.Minute, Clock: clk,
	})
	if err != nil {
		t.Fatalf("NewDispatcher: %v", err)
	}

	seedUserRows(t, store, clk, "owner", 12)
	for i := 0; i < 4; i++ {
		seedUserRows(t, store, clk, fmt.Sprintf("peer-%d", i), 1)
	}

	if err := dispatcher.SendDue(context.Background()); err != nil {
		t.Fatalf("SendDue: %v", err)
	}
	if got := sender.calls(); got != 16 {
		t.Fatalf("端口调用 = %d, want 16", got)
	}
	got := sender.orderFor("owner@example.com")
	if len(got) != 12 {
		t.Fatalf("同一收件人发送 %d 条, want 12", len(got))
	}
	for i, subject := range got {
		if want := "【易班签到】row-" + fmt.Sprintf("%02d", i); subject != want {
			t.Fatalf("第 %d 条 = %q, want %q（同收件人必须保序）", i, subject, want)
		}
	}
	if peak := sender.peakFor("owner@example.com"); peak != 1 {
		t.Fatalf("同收件人在途峰值 = %d, want 1（组内串行）", peak)
	}
}

// 千行假投递：并发 8 的墙钟必须低于阈值，且在途数有界（≤8）且确实并行（>1）。
//
// 墙钟阈值按余量设定，不按贴边的并发期望卡：并发期望约 250ms
// （1000×2ms÷8），阈值取 1s = 期望的 4 倍余量，同时是串行基线 2s 的一半。
// 负载抖动（CI 并行跑包时实测 537.6ms）留出余量；串行实现
// （SetLimit=1 实测 2.30-2.34s）仍判红，判别力保留。
func TestSendDueConcurrentWallClock(t *testing.T) {
	const rows = 1000
	const perSend = 2 * time.Millisecond
	const wallLimit = 1000 * time.Millisecond
	store := newFakeStore()
	clk := newManualClock()
	sender := newProbeSender()
	sender.delay = perSend
	dispatcher, err := appnotify.NewDispatcher(appnotify.DispatcherDeps{
		Notes: store, Ledger: store, Audience: &fakeAudience{},
		Mail: sender, Clock: clk,
	})
	if err != nil {
		t.Fatalf("NewDispatcher: %v", err)
	}
	for i := 0; i < rows; i++ {
		seedUserRows(t, store, clk, fmt.Sprintf("bulk-%04d", i), 1)
	}

	start := time.Now()
	// 每轮只认领 deliveryBatch 行，按调用次数推满全部行。
	for round := 0; round < 40 && sender.calls() < rows; round++ {
		if err := dispatcher.SendDue(context.Background()); err != nil {
			t.Fatalf("SendDue: %v", err)
		}
	}
	elapsed := time.Since(start)

	if got := sender.calls(); got != rows {
		t.Fatalf("端口调用 = %d, want %d", got, rows)
	}
	if elapsed >= wallLimit {
		t.Fatalf("墙钟 %s 未低于阈值 %s（串行基线 %s）",
			elapsed, wallLimit, time.Duration(rows)*perSend)
	}
	if peak := sender.peakGlobal(); peak > 8 {
		t.Fatalf("全局在途峰值 = %d, want ≤8（有界并发）", peak)
	} else if peak < 2 {
		t.Fatalf("全局在途峰值 = %d, want >1（并发未生效）", peak)
	}
}

// 并发下的 webhook 当日额度仍是精确上限：判定与发送整段串行，
// 不会因为多行同时读到旧计数而超发。
func TestSendDueKeepsWebhookBudgetUnderConcurrency(t *testing.T) {
	const rows = 12
	const budget = 3
	store := newFakeStore()
	clk := newManualClock()
	store.clock = clk
	hook := &fakeWebhookSender{}
	dispatcher, err := appnotify.NewDispatcher(appnotify.DispatcherDeps{
		Notes: store, Ledger: store, Audience: &fakeAudience{},
		Webhook: hook, WebhookCooldown: time.Minute, WebhookDailyMax: budget,
		Location: time.UTC, Clock: clk,
	})
	if err != nil {
		t.Fatalf("NewDispatcher: %v", err)
	}
	for i := 0; i < rows; i++ {
		userID := fmt.Sprintf("hook-%02d", i)
		store.emails[userID] = userID + "@example.com"
		seedRow(t, store, clk, userID, fmt.Sprintf("告警-%02d", i),
			fmt.Sprintf("body-%02d", i), corenotify.ChannelWebhook)
	}

	if err := dispatcher.SendDue(context.Background()); err != nil {
		t.Fatalf("SendDue: %v", err)
	}
	if got := hook.calls(); got != budget {
		t.Fatalf("端口调用 = %d, want %d（额度精确上限）", got, budget)
	}
	sent, exhausted := 0, 0
	for _, row := range store.deliveryList() {
		switch {
		case row.Status == corenotify.DeliveryStatusSent:
			sent++
		case row.Status == corenotify.DeliveryStatusSkipped && row.SkipReason == "budget_exhausted":
			exhausted++
		default:
			t.Fatalf("账本行 = %+v, want sent 或 skipped(budget_exhausted)", row)
		}
	}
	if sent != budget || exhausted != rows-budget {
		t.Fatalf("sent=%d exhausted=%d, want %d/%d", sent, exhausted, budget, rows-budget)
	}
}

// 并发下观测每行恰一次：30 行分三档（sent/failed/skipped）各 10 行。
func TestSendDueObservesEachRowOnceUnderConcurrency(t *testing.T) {
	const perKind = 10
	store := newFakeStore()
	clk := newManualClock()
	sender := &keyedSender{fail: map[string]error{}}
	audience := &fakeAudience{inactive: map[string]bool{}}
	for i := 0; i < perKind; i++ {
		ok := fmt.Sprintf("u-sent-%02d", i)
		store.emails[ok] = ok + "@example.com"
		seedRow(t, store, clk, ok, fmt.Sprintf("t-sent-%02d", i), "body", corenotify.ChannelEmail)

		bad := fmt.Sprintf("u-fail-%02d", i)
		store.emails[bad] = bad + "@example.com"
		sender.fail[bad+"@example.com"] = &coremail.DeliveryError{
			Kind: coremail.KindConnect, Retryable: true,
		}
		seedRow(t, store, clk, bad, fmt.Sprintf("t-fail-%02d", i), "body", corenotify.ChannelEmail)

		gone := fmt.Sprintf("u-gone-%02d", i)
		store.emails[gone] = gone + "@example.com"
		audience.inactive[gone] = true
		seedRow(t, store, clk, gone, fmt.Sprintf("t-gone-%02d", i), "body", corenotify.ChannelEmail)
	}
	rec := &recordingDelivery{}
	dispatcher, err := appnotify.NewDispatcher(appnotify.DispatcherDeps{
		Notes: store, Ledger: store, Audience: audience,
		Mail: sender, Clock: clk, Delivery: rec,
	})
	if err != nil {
		t.Fatalf("NewDispatcher: %v", err)
	}

	if err := dispatcher.SendDue(context.Background()); err != nil {
		t.Fatalf("SendDue: %v", err)
	}
	results, _ := rec.snapshot()
	if len(results) != 3*perKind {
		t.Fatalf("观测笔数 = %d, want %d（每行恰一次）", len(results), 3*perKind)
	}
	counts := map[string]int{}
	for _, result := range results {
		counts[result]++
	}
	for result, want := range map[string]int{
		corenotify.DeliveryStatusSent:    perKind,
		corenotify.DeliveryStatusFailed:  perKind,
		corenotify.DeliveryStatusSkipped: perKind,
	} {
		if counts[result] != want {
			t.Fatalf("观测 %s = %d, want %d（全量 %v）", result, counts[result], want, counts)
		}
	}
	if got := sender.calls(); got != 2*perKind {
		t.Fatalf("端口调用 = %d, want %d（收件人失效的行不发起发送）", got, 2*perKind)
	}
}
