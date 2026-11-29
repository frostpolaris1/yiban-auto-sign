package assembly

// 基础设施装配：审计、设置、凭据、邮件与 webhook 出口。
//
// # 功能
// buildRepos 按依赖顺序构造审计仓储、设置仓储与覆盖链解析器、
// 凭据加密器、mail 六键解析器，以及 SMTP 与 webhook 两个外呼出口。
//
// # 归属
// 组合根的基础设施域，仅 Build 调用；业务域只见端口，不见解析链。
//
// # 口径
// 凭据钥独立于 pepper：轮换 pepper 不连带凭据不可解密。
// SMTP 与 webhook 关闭时留显性启动警告，不静默丢弃。

import (
	"context"
	"fmt"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/config"
	mailadapter "github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/mail"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/pg"
	webhookadapter "github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/webhook"
	appaccount "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/account"
	appsettings "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/settings"
	coreaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/audit"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/logfield"
	coremail "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/mail"
	corewebhook "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/webhook"
)

// buildRepos 构造数据库之上的基础设施；失败即整次装配失败。
func (s *buildState) buildRepos() error {
	cfg, logger, clk, db := s.cfg, s.logger, s.clk, s.db
	auditKey, err := coreaudit.DeriveKey(cfg.HashPepper)
	if err != nil {
		return err
	}
	audits, err := pg.NewAuditRepo(db, auditKey)
	if err != nil {
		return fmt.Errorf("assembly: audit repo: %w", err)
	}
	s.audits = audits
	// settings 行同时服务注册开关、自动审批开关与设置页写入，
	// 以及 sett2 的调度三键覆盖链（DB>env）。
	settingsRepo := pg.NewSettingsRepo(db)
	s.settingsRepo = settingsRepo
	// 覆盖链解析器：整型域取自嵌入名册 domain（唯一源），缺域即启动失败。
	// 名册在这里提前解析一次，resolver 域与设置页名册共用同一份条目。
	registryEntries, err := config.Registry()
	if err != nil {
		return fmt.Errorf("assembly: configuration registry: %w", err)
	}
	settingsResolver, err := buildSettingsResolver(settingsRepo, registryEntries, logger)
	if err != nil {
		return err
	}
	s.settingsResolver = settingsResolver
	// 凭据钥独立于 pepper：轮换 pepper 只让摘要与审计链失效，
	// 不能连带让凭据永久不可解密。mail.pass 复用同一把钥加密落库。
	cipher, err := appaccount.NewCipher(cfg.CredentialKey)
	if err != nil {
		return fmt.Errorf("assembly: credential cipher: %w", err)
	}
	s.cipher = cipher
	// mail 六键的覆盖链解析器：GET 回显与每次 SMTP 外呼共用同一实例，
	// 坏行 Warn 一次的口径只有一份。env 兜底值来自 config.Load 的定型值。
	mailResolver := appsettings.NewMailResolver(settingsRepo, cipher,
		mailEnvFromConfig(cfg, config.Env{}), logger)
	s.mailResolver = mailResolver
	// 设置面：订阅、公告、名册、测试邮件与审计列表。
	// 名册缺失只让 GET /api/admin/settings 回 501：其余端点不依赖它。
	// 邮件端口先于设置面构造：测试邮件与忘记口令共用同一实现。
	// 关闭时留显性启动警告；打开但配置不全由 config.Load 拒绝。
	// 只看 YIBAN_RESET_MAIL_ENABLE：YIBAN_MAIL_ENABLE 属旧通知线，Go 侧不读。
	// 日志只记 host/port/tls_mode：用户名与口令是敏感值，不得出现。
	var mailer coremail.Sender
	if cfg.ResetMailEnabled {
		sender, err := mailadapter.NewSMTP(mailadapter.Config{
			// 每发送解析：设置页写回的下一次外呼即生效，无需重启。
			// 信任根/超时/时基仍取静态配置，不随解析变化。
			Resolve: func(ctx context.Context) (mailadapter.Settings, error) {
				_, mailCfg, err := mailResolver.Resolve(ctx)
				if err != nil {
					return mailadapter.Settings{}, err
				}
				return mailadapter.Settings{
					Host:     mailCfg.Host,
					Port:     mailCfg.Port,
					Username: mailCfg.User,
					Password: mailCfg.Pass,
					From:     mailCfg.From,
					TLSMode:  mailCfg.TLSMode,
				}, nil
			},
			TLSConfig: cfg.MailTLSConfig,
			Clock:     clk,
		})
		if err != nil {
			return fmt.Errorf("assembly: mail sender: %w", err)
		}
		mailer = sender
		logger.Info("mail: SMTP delivery enabled",
			logfield.KeyHost, cfg.MailHost, logfield.KeyPort, cfg.MailPort, logfield.KeyTLSMode, cfg.MailTLSMode)
	} else {
		// 通知邮件与忘记口令、测试邮件共用同一 SMTP 端口与同一开关；
		// 关掉时通知账本行落 skipped(smtp_not_configured)，不静默丢弃。
		logger.Warn("mail: SMTP delivery is disabled; password reset links, test mail and notification mail are not delivered",
			logfield.KeyReason, "YIBAN_RESET_MAIL_ENABLE is false")
	}
	s.mailer = mailer
	// webhook 推送出口先于设置面构造：测试推送与通知投递共用同一实现。
	// 开关关闭或密钥为空都按未配置：通知账本行落
	// skipped(webhook_not_configured)，测试推送回 409。
	// 日志只记出口类型：Secret 是 SendKey 或完整 URL，不得出现。
	var webhookSender corewebhook.Sender
	if cfg.WebhookEnable && cfg.WebhookSecret != "" {
		sender, err := webhookadapter.New(webhookadapter.Config{
			Type:   cfg.WebhookType,
			Secret: cfg.WebhookSecret,
		})
		if err != nil {
			return fmt.Errorf("assembly: webhook sender: %w", err)
		}
		webhookSender = sender
		logger.Info("webhook: push delivery enabled",
			logfield.KeyReason, cfg.WebhookType)
	} else {
		logger.Warn("webhook: push delivery is disabled; webhook deliveries are not sent",
			logfield.KeyReason, "YIBAN_WEBHOOK_ENABLE is false or YIBAN_WEBHOOK_SECRET is empty")
	}
	s.webhookSender = webhookSender
	// 测试推送与测试邮件同值 60s：独立实例不占邮件冷却额度。
	webhookTestThrottle, err := buildWebhookTestThrottle()
	if err != nil {
		return err
	}
	s.webhookTestThrottle = webhookTestThrottle
	return nil
}
