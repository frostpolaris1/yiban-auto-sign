package notify_test

// 通知邮件页脚的门。
//
// # 功能
// 钉住投递文案的对外承诺面：
//   - 邮件正文尾部带官方站点行与免费声明行（与重置邮件同源）；
//   - 域名表为空时免费声明行仍在——缺配置不得静默删掉防诈提示；
//   - webhook 载荷不带页脚：推送通道不是邮件模板，改动会破既有消费方。
//
// # 口径
// 断言用户可见文本，不钉内部拼接顺序。夹具全部沿用本包既有替身。

import (
	"context"
	"strings"
	"testing"

	appnotify "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/notify"
	coremail "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/mail"
	corenotify "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/notify"
)

// newFooterDispatcher 构造带域名表（或空表）的投递服务。
func newFooterDispatcher(t *testing.T, store *fakeStore, audience *fakeAudience,
	mail coremail.Sender, hook *fakeWebhookSender, clk *manualClock, domains []string) *appnotify.Dispatcher {
	t.Helper()
	dispatcher, err := appnotify.NewDispatcher(appnotify.DispatcherDeps{
		Notes: store, Ledger: store, Audience: audience,
		Mail: mail, Webhook: hook, Clock: clk, OfficialDomains: domains,
	})
	if err != nil {
		t.Fatalf("NewDispatcher: %v", err)
	}
	return dispatcher
}

func emailAndWebhookAudience() *fakeAudience {
	return &fakeAudience{
		subscribers: []corenotify.Subscriber{
			overriding("master-1", "master-1@example.com", map[corenotify.Pair]bool{
				{Category: corenotify.CategoryCredentialInvalid, Channel: corenotify.ChannelEmail}:   true,
				{Category: corenotify.CategoryCredentialInvalid, Channel: corenotify.ChannelWebhook}: true,
			}),
		},
		phones: map[string]string{"acct-1": "13800000001"},
	}
}

func TestDeliveryMailCarriesServiceFooter(t *testing.T) {
	store := newFakeStore()
	clk := newManualClock()
	sender := &fakeSender{}
	hook := &fakeWebhookSender{}
	store.emails["master-1"] = "master-1@example.com"
	dispatcher := newFooterDispatcher(t, store, emailAndWebhookAudience(), sender, hook, clk,
		[]string{"one.example.test", "two.example.test"})

	if err := dispatcher.Dispatch(context.Background(), credentialEvent("acct-1")); err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	if err := dispatcher.SendDue(context.Background()); err != nil {
		t.Fatalf("SendDue: %v", err)
	}
	messages := sender.messages()
	if len(messages) != 1 {
		t.Fatalf("邮件 = %d, want 1", len(messages))
	}
	footer := coremail.ServiceFooter([]string{"one.example.test", "two.example.test"})
	text := messages[0].Text
	if !strings.Contains(text, "官方站点：one.example.test、two.example.test") {
		t.Fatalf("邮件正文缺官方站点行：\n%s", text)
	}
	if !strings.Contains(text, "本服务永久免费，不会索要密码") {
		t.Fatalf("邮件正文缺免费声明行：\n%s", text)
	}
	if !strings.HasSuffix(text, footer+"\n") {
		t.Fatalf("页脚必须是正文收尾：\n%s", text)
	}
	// webhook 载荷不带页脚——只钉邮件面，推送文本保持原形状。
	pushes := hook.received()
	if len(pushes) != 1 {
		t.Fatalf("webhook 推送 = %d, want 1", len(pushes))
	}
	if strings.Contains(pushes[0].Content, "本服务永久免费") ||
		strings.Contains(pushes[0].Content, "官方站点：") {
		t.Fatalf("webhook 载荷不应带邮件页脚：%q", pushes[0].Content)
	}
}

func TestDeliveryFooterKeepsFreeLineWithoutDomains(t *testing.T) {
	store := newFakeStore()
	clk := newManualClock()
	sender := &fakeSender{}
	store.emails["master-1"] = "master-1@example.com"
	dispatcher := newFooterDispatcher(t, store, emailAndWebhookAudience(), sender, &fakeWebhookSender{}, clk, nil)

	if err := dispatcher.Dispatch(context.Background(), credentialEvent("acct-1")); err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	if err := dispatcher.SendDue(context.Background()); err != nil {
		t.Fatalf("SendDue: %v", err)
	}
	messages := sender.messages()
	if len(messages) != 1 {
		t.Fatalf("邮件 = %d, want 1", len(messages))
	}
	text := messages[0].Text
	if !strings.Contains(text, "本服务永久免费，不会索要密码") {
		t.Fatalf("空域名表时免费声明行必须仍在：\n%s", text)
	}
	if strings.Contains(text, "官方站点：") {
		t.Fatalf("空域名表不得输出官方站点行：\n%s", text)
	}
}
