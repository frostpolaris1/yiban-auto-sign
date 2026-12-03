package assembly

// 通知投递装配：管理员事件、用户失败邮件与每日摘要。
//
// # 功能
// buildNotify 加载业务时区并构造投递 dispatcher；
// startNotifyDeliveries 启动重试循环；buildDigestCron 启动每日摘要。
//
// # 归属
// 组合根的通知域。SMTP 与 webhook 端口来自基础设施阶段，
// 账本与收件人判定在 app/notify 内。
//
// # 口径
// 循环用独立 context：Build 的超时 context 返回即取消。
// 关闭先停循环，再关池。

import (
	"context"
	"fmt"
	"time"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/pg"
	appnotify "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/notify"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
)

// buildNotify 构造通知投递面，并缓存业务时区给其他域复用。
func (s *buildState) buildNotify() error {
	cfg, logger, clk, db := s.cfg, s.logger, s.clk, s.db
	mailer, webhookSender, mx := s.mailer, s.webhookSender, s.mx
	// 通知投递：三个管理员事件与用户本人失败邮件。SMTP 与忘记口令
	// 共用同一端口，也共用 YIBAN_RESET_MAIL_ENABLE 开关；未配置时
	// 通知账本行落 skipped(smtp_not_configured)，不静默丢弃。
	// webhook 端口独立开关（YIBAN_WEBHOOK_ENABLE），未配置时账本行
	// 落 skipped(webhook_not_configured)。同题节流与日额度参数来自
	// 同一组环境键；额度单源在账本本身。业务日时区与摘要同源。
	// 投递端口先于账号服务构造：ReviewAlerts 在 account 构造时注入。
	// 摘要端口是同一仓储的可选面：每日摘要与事件投递共用同一
	// dispatcher 与邮件账本，但收件人与去重键各自判定。
	loc, err := clock.LoadLocation(cfg.Timezone)
	if err != nil {
		return fmt.Errorf("assembly: load timezone %q: %w", cfg.Timezone, err)
	}
	digestRepo := pg.NewNotificationDigestRepo(db)
	s.loc = loc
	notificationDispatcher, err := appnotify.NewDispatcher(appnotify.DispatcherDeps{
		Notes:           pg.NewNotificationRepo(db),
		Ledger:          pg.NewNotificationDeliveryRepo(db),
		Audience:        pg.NewNotificationAudienceRepo(db),
		Mail:            mailer,
		Webhook:         webhookSender,
		WebhookCooldown: time.Duration(cfg.WebhookCooldownSec) * time.Second,
		// MailCooldown：邮件同题冷却对齐 webhook 窗口语义，
		// 值走既有配置面——YIBAN_WEBHOOK_COOLDOWN_SEC（默认 60）
		// 是全仓唯一的发送期冷却秒数事实源，不新开 env 键。
		MailCooldown:    time.Duration(cfg.WebhookCooldownSec) * time.Second,
		WebhookDailyMax: cfg.WebhookDailyMax,
		Location:        loc,
		Clock:           clk,
		Logger:          logger,
		DigestSource:    digestRepo,
		DigestAudience:  digestRepo,
		OfficialDomains: cfg.OfficialDomains,
		// /metrics 投递观测：渠道×结果计数与发送耗时直方图。
		Delivery: mx.Delivery(),
	})
	if err != nil {
		return fmt.Errorf("assembly: notification dispatcher: %w", err)
	}
	s.notificationDispatcher = notificationDispatcher
	return nil
}

// startNotifyDeliveries 启动投递重试循环：启动即跑一轮，之后每轮间隔由用例定。
func (s *buildState) startNotifyDeliveries() {
	// 独立 context：Build 的超时 context 在返回时取消，会把循环一起停掉。
	stopNotifyDeliveries := appnotify.Start(context.Background(), s.notificationDispatcher, s.logger)
	s.pushClose(stopNotifyDeliveries)
}

// buildDigestCron 启动每日签到失败摘要：业务日 09:00 发上一日，启动补发一次。
func (s *buildState) buildDigestCron() error {
	digestCron, err := appnotify.NewDigestCron(s.notificationDispatcher, s.clk, s.loc, s.logger)
	if err != nil {
		return fmt.Errorf("assembly: digest cron: %w", err)
	}
	if err := digestCron.Start(); err != nil {
		return fmt.Errorf("assembly: start digest cron: %w", err)
	}
	s.pushClose(func() {
		ctx, cancel := context.WithTimeout(context.Background(), shutdownBudget)
		_ = digestCron.Stop(ctx)
		cancel()
	})
	return nil
}
