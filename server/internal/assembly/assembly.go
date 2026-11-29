// Package assembly 是 Go 服务端的组合根（composition root）。
//
// # 功能
// 装配配置、数据库、会话签发器、全部业务域与路由，并把结果作为
// Stack 交给调用方；Run 服务到 SIGINT 或 SIGTERM。
// cmd/server 与 cmd/cli 的 server 子命令都经由本包启动进程，
// 两条入口共享同一份装配代码，不复制。
// 本包**不**解析命令行参数、**不**打印用法。
// 唯一的进程退出是启动锁连接失效时的 fail-stop：
// 探活失败无法证明单实例，继续服务会与第二实例并存；
// 代价是放弃本次优雅结算，在飞任务由下次启动的 Recover 回收。
//
// # 归属取舍
// 候选一：internal/app/bootstrap——被否：canonical.tsv 的 boundary.app
// 禁止 app 层导入 adapters 与 entry，而组合根必须同时导入两者；
// 为它开洞等于削弱既有门。候选二：直接导出 cmd/server 的 Run——
// 不可达：package main 的标识符无法被其他包导入。故新设 internal/assembly：
// structure.tsv 登记为 internal 的子域；canonical.tsv 把 assembly 加进
// 四条 boundary 规则并新增「internal 下不得导入 assembly」，
// 保证它只被 cmd 引用，不成为新的横向依赖通道。
//
// # 复用
// Config、Stack、Build、NewServer、Run；
// WorkerNotifier、ScheduleNotifier（事件总线适配，测试复用同一形状）。
//
// # 口径
// 优雅关闭上限 10s。
// 无数据库时认证端点不可用，进程打印警告，健康检查仍可服务。
// 有数据库时启动即起执行循环（见 run）：认领到期任务并结算。
package assembly

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/config"
	mailadapter "github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/mail"
	appmetrics "github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/metrics"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/pg"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/session"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/storage"
	webhookadapter "github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/webhook"
	appaccount "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/account"
	appauth "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/auth"
	appcalendar "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/calendar"
	appdiagnostic "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/diagnostic"
	appegress "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/egress"
	appevents "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/events"
	applocation "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/location"
	appnotify "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/notify"
	appphotos "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/photos"
	appretention "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/retention"
	appschedule "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/schedule"
	appschool "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/school"
	appadmin "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/schooladmin"
	appsettings "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/settings"
	appstats "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/stats"
	apptimepref "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/timepref"
	appuser "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/user"
	appworker "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/worker"
	coreaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/audit"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/auth"
	corecapacity "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/capacity"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	coreimage "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/image"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/logfield"
	coremail "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/mail"
	coreplan "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/plan"
	coreschedule "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/schedule"
	corewebhook "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/webhook"
	accounthttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/account"
	adminhttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/admin"
	audithttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/audit"
	calendarhttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/calendar"
	eventshttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/events"
	locationhttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/location"
	notifyhttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/notify"
	photoshttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/photos"
	ratelimit "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/ratelimit"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/router"
	schedulehttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/schedule"
	schoolhttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/school"
	signinghttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/signing"
	systemhttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/system"
	userhttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/user"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/signing/providers/yiban"
)

// 配额上限不再有编译期常量（批 r4r）：两枚 DB-only 键
// quota.max_users / quota.max_accounts 经覆盖链解析，缺行=1（master 自用紧档），
// 0=不限。装配与 CLI 共用 appsettings.Resolver 这一条读链。

// 图片预处理上限：4000 万像素、单边 8192。
// 覆盖主流手机原图；超限在解码前拒绝，避免解压炸弹。
const (
	photoMaxPixels = 40_000_000
	photoMaxSidePx = 8192
)

// shutdownBudget 是优雅关闭的总预算：停执行循环与停 HTTP 并行，
// 各自在预算内收尾，超时不再等。
const shutdownBudget = 10 * time.Second

// Build 装配数据库、用例与路由。
//
// 有 DSN 时：迁移 → 连接池 → 仓储 → 认证与全部业务域用例。
// 无 DSN 时：内存会话；认证与业务域端点回 501，并打印警告。
// **不静默降级**：没有数据库就没有可用登录，警告写在启动日志里。
// Build 装配全部服务与真实签到提供方。
func Build(cfg *config.Config, logger *slog.Logger) (*Stack, error) {
	if cfg == nil {
		return nil, errors.New("assembly: nil config")
	}
	if logger == nil {
		logger = slog.Default()
	}
	clk := clock.System{}
	var (
		issuer      auth.SessionIssuer
		authSvc     *appauth.Service
		schools     *schoolhttp.Handler
		admins      *adminhttp.Handler
		accounts    *accounthttp.Handler
		users       *userhttp.Handler
		signing     *signinghttp.Handler
		planning    *schedulehttp.Handler
		taskLib     *schedulehttp.TasksHandler
		engineLib   *schedulehttp.EngineHandler
		photoLib    *photoshttp.Handler
		locLib      *locationhttp.Handler
		eventLib    *eventshttp.Handler
		calendarLib *calendarhttp.Handler
		notifyLib   *notifyhttp.Handler
		systemLib   *systemhttp.Handler
		auditLib    *audithttp.Handler
		settingsSvc *appsettings.Service
		db          *pg.DB
		workerSvc   *appworker.Service
		// authz 驱动 master 专属写操作与审计可见面：注册开关、审计列表、
		// 审计巡检都经它定 scope。无数据库时为 nil：注册开关回 501，
		// 审计列表与巡检回 500（fail-closed）。
		authz router.Authorizer
		// engineState 是执行循环的进程内时刻记录，DB 分支构造：
		// 循环（Run）写入，执行监控端点读取，两者共享同一实例。
		// 无数据库时保持 nil：没有循环就没有进程时刻。
		engineState *appworker.EngineState
		closeFn     = func() {}
		// humanOn 在 Build 顶层定型：人机验证端口与路由的 CSP 开关都用它。
		// 只认 log/on 是启用：Config 零值 Mode 是空串（结构体字面量的测试
		// 夹具就是这样建的），不能把空串当成未关闭而造出空密钥的验证器。
		humanOn = cfg.TurnstileMode == config.TurnstileModeLog || cfg.TurnstileMode == config.TurnstileModeOn
	)

	// 可信代理表同时服务登录来源判定；与限流开关解耦。
	trustedProxies, err := ratelimit.ParseTrustedProxies(cfg.TrustedProxies)
	if err != nil {
		return nil, fmt.Errorf("assembly: trusted proxies: %w", err)
	}
	// 限流面只依赖配置：提前构造，账号处理器与路由共用同一实例。
	guard, err := buildRateLimit(cfg)
	if err != nil {
		return nil, err
	}
	// 测试邮件冷却：每个管理员 60s 一封。复用入站限流器的令牌桶实现，
	// 但独立实例与键前缀：不占用登录/签到等账号限流额度。
	mailTestThrottle, err := buildMailTestThrottle()
	if err != nil {
		return nil, err
	}
	reportConfiguredCapacity(logger, cfg)

	// /metrics 埋点集先于两条装配路径：无数据库时端点仍在（计数族与
	// 直方图可见），只缺队列积压族——没有库就没有水位可读。
	mx := appmetrics.New(logger)

	if strings.TrimSpace(cfg.DatabaseURL) == "" {
		issuer = session.NewMemory(clk, cfg.HashPepper)
		logger.Warn("auth endpoints are disabled: YIBAN_DATABASE_URL is empty")
		logger.Warn("user, school, admin and account endpoints return 501: YIBAN_DATABASE_URL is empty")
	} else {
		// 单实例硬门先于一切 schema 写入：被拒实例不得先跑迁移。
		// 锁用裸 DSN 的独立长连持有，不占连接池；连接失效即 fail-stop。
		lockCtx, cancelLock := context.WithTimeout(context.Background(), startupOpenBudget)
		startupLock, err := acquireStartupLock(lockCtx, cfg.DatabaseURL)
		cancelLock()
		if err != nil {
			if errors.Is(err, pg.ErrStartupLockHeld) {
				logger.Error("another server instance is already running; refusing to start",
					logfield.KeyEvent, "assembly.startup_lock_held",
					logfield.KeyError, err.Error())
			}
			return nil, fmt.Errorf("assembly: startup lock: %w", err)
		}
		// 锁独立于连接池：迁移或建池失败时也必须释放，closeFn 先只挂锁。
		closeFn = func() { startupLock.Close() }
		watchStartupLock(startupLock, logger)

		migrateCtx, cancelMigrate := context.WithTimeout(context.Background(), startupMigrateBudget)
		defer cancelMigrate()

		if _, err := pg.Migrate(migrateCtx, cfg.DatabaseURL); err != nil {
			// 被取消的 CONCURRENTLY 可能留下 INVALID 索引，恢复步骤在 §7.1。
			closeFn()
			return nil, fmt.Errorf("assembly: migrate: %w "+
				"(a cancelled CONCURRENTLY build may leave INVALID indexes; "+
				"see deploy/README.md §7.1)", err)
		}
		cancelMigrate() // 迁移预算到此为止，建池与回收不复用它。
		openCtx, cancelOpen := context.WithTimeout(context.Background(), startupOpenBudget)
		defer cancelOpen()
		db, err = pg.Open(openCtx, pg.Options{DSN: cfg.DatabaseURL})
		if err != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: open database: %w", err)
		}
		closeFn = func() {
			startupLock.Close()
			db.Close()
		}

		auditKey, err := coreaudit.DeriveKey(cfg.HashPepper)
		if err != nil {
			closeFn()
			return nil, err
		}
		audits, err := pg.NewAuditRepo(db, auditKey)
		if err != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: audit repo: %w", err)
		}
		// settings 行同时服务注册开关、自动审批开关与设置页写入，
		// 以及 sett2 的调度三键覆盖链（DB>env）。
		settingsRepo := pg.NewSettingsRepo(db)
		// 覆盖链解析器：整型域取自嵌入名册 domain（唯一源），缺域即启动失败。
		// 名册在这里提前解析一次，resolver 域与设置页名册共用同一份条目。
		registryEntries, err := config.Registry()
		if err != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: configuration registry: %w", err)
		}
		settingsResolver, err := buildSettingsResolver(settingsRepo, registryEntries, logger)
		if err != nil {
			closeFn()
			return nil, err
		}
		// 凭据钥独立于 pepper：轮换 pepper 只让摘要与审计链失效，
		// 不能连带让凭据永久不可解密。mail.pass 复用同一把钥加密落库。
		cipher, err := appaccount.NewCipher(cfg.CredentialKey)
		if err != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: credential cipher: %w", err)
		}
		// mail 六键的覆盖链解析器：GET 回显与每次 SMTP 外呼共用同一实例，
		// 坏行 Warn 一次的口径只有一份。env 兜底值来自 config.Load 的定型值。
		mailResolver := appsettings.NewMailResolver(settingsRepo, cipher,
			mailEnvFromConfig(cfg, config.Env{}), logger)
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
				closeFn()
				return nil, fmt.Errorf("assembly: mail sender: %w", err)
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
				closeFn()
				return nil, fmt.Errorf("assembly: webhook sender: %w", err)
			}
			webhookSender = sender
			logger.Info("webhook: push delivery enabled",
				logfield.KeyReason, cfg.WebhookType)
		} else {
			logger.Warn("webhook: push delivery is disabled; webhook deliveries are not sent",
				logfield.KeyReason, "YIBAN_WEBHOOK_ENABLE is false or YIBAN_WEBHOOK_SECRET is empty")
		}
		// 测试推送与测试邮件同值 60s：独立实例不占邮件冷却额度。
		webhookTestThrottle, err := buildWebhookTestThrottle()
		if err != nil {
			closeFn()
			return nil, err
		}
		schoolRepo := pg.NewSchoolRepo(db)
		schoolSvc, err := appschool.NewService(appschool.Deps{
			Schools: schoolRepo,
			Audit:   audits,
			Tx:      db,
			Clock:   clk,
		})
		if err != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: school service: %w", err)
		}
		// adminSvc 同时是三个域的作用域解析器：
		// 入口层只认一个 Authorizer，故绑定校口径只有一份。
		// 审计可见面与引擎暂停写面都不自建第二套院校判据。
		adminSvc, err := appadmin.NewService(appadmin.Deps{
			Admins:  pg.NewAdminSchoolRepo(db),
			Users:   pg.NewUserRepo(db),
			Schools: schoolRepo,
			Audit:   audits,
			Tx:      db,
			Clock:   clk,
		})
		if err != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: admin service: %w", err)
		}
		authz = adminSvc
		notifyLib, systemLib, auditLib, settingsSvc, err = buildSettings(db, audits, clk, logger, mailer, mailTestThrottle,
			webhookSender, webhookTestThrottle, settingsRepo, settingsRepo, settingsResolver,
			scheduleEnvFromConfig(cfg, config.Env{}), mailResolver, cipher, cfg.AuditAnchorFile, authz)
		if err != nil {
			closeFn()
			return nil, err
		}
		sessionRepo := pg.NewSessionRepo(db)
		issuer, err = pg.NewSessionIssuer(sessionRepo, audits, cfg.HashPepper, clk)
		if err != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: session issuer: %w", err)
		}
		// 一个 KDF 闸服务全部用例：并发上限按进程计，不是按服务计。
		kdf := auth.NewBounded(cfg.KDFConcurrency)
		// 人机验证：off 档不造端口，注册行为与未引入时完全一致。
		// log 档造端口但不拦；on 档缺失或无效即拒绝注册。
		var human appauth.HumanVerifier
		humanSiteKey := ""
		if humanOn {
			verifier, siteKey, verr := newHumanVerifier(cfg)
			if verr != nil {
				closeFn()
				return nil, fmt.Errorf("assembly: turnstile verifier: %w", verr)
			}
			human = verifier
			humanSiteKey = siteKey
			logger.Info("auth: human verification enabled",
				logfield.KeyReason, cfg.TurnstileMode)
		}
		authSvc, err = appauth.NewService(appauth.Deps{
			Users:         pg.NewUserRepo(db),
			Sessions:      issuer,
			OtherSessions: sessionRepo,
			Resets:        pg.NewPasswordResetRepo(db),
			Registrations: settingsRepo,
			Audits:        audits,
			Tx:            db,
			Clock:         clk,
			Quota:         settingsResolver,
			KDF:           kdf,
			Mail:          mailer,
			MailBaseURL:   cfg.PublicBaseURL,
			Human:         human,
			HumanSiteKey:  humanSiteKey,
			HumanEnforce:  cfg.TurnstileMode == config.TurnstileModeOn,
			Logger:        logger,
		})
		if err != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: auth service: %w", err)
		}
		// SMTP 设置写面要求二次口令：系统设置处理器与账号/用户/管理员
		// 三个危险操作面共用同一个 authSvc 窄接口（只暴露 Reauthenticate）。
		if systemLib != nil {
			systemLib.WithReauth(authSvc)
		}
		// 关闭顺序：先等在途投递（有上界），再关池。
		closeAuth := closeFn
		closeFn = func() {
			ctx, cancel := context.WithTimeout(context.Background(), shutdownBudget)
			_ = authSvc.Close(ctx)
			cancel()
			closeAuth()
		}

		// 用户仓储先于账号服务构造：账号用例的属主活跃校验复用同一实例
		//（仓储无状态）。Sessions 是会话撤销原语：重置口令与软删后立即
		// 失效全部会话。OwnerAccounts 用同一份用户仓储：名下账号计数是
		// 它的一条只读 SQL。
		userRepo := pg.NewUserRepo(db)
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
			closeFn()
			return nil, fmt.Errorf("assembly: load timezone %q: %w", cfg.Timezone, err)
		}
		digestRepo := pg.NewNotificationDigestRepo(db)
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
			// /metrics 投递观测：渠道×结果计数与发送耗时直方图。
			Delivery: mx.Delivery(),
		})
		if err != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: notification dispatcher: %w", err)
		}
		// 一个 provider 同时服务"凭据校验"、"设备刷新"与"执行循环"：
		// 三者必须走同一六请求链实现，避免校验用一套、签到用另一套的漂移。
		provider := yiban.NewProvider(yiban.New(yiban.Config{Clock: clk}))
		// 出口分配与限速器先于交互面装配：worker 与交互面共用同一实例，
		// 交互端点因此与执行循环同闸同预算（批 abs R1 / F2）。
		egressSvc, err := appegress.NewService(appegress.Deps{
			Store: pg.NewEgressRepo(db), Clock: clk,
		})
		if err != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: egress service: %w", err)
		}
		egressLimiter := buildEgressGate(cfg)
		// 埋点装饰只包一层：worker 与交互面共用同一装饰实例，
		// 拒绝计数因此与放行判定同源（同闸同预算口径不变）。
		gatedLimiter := mx.WrapRate(egressLimiter)
		// 急停门只此一个闭包：worker Step 与交互面平台调用读同一口径。
		// 坏行 fail-closed（视为暂停），见 appsettings.Resolver.ResolveEnginePaused。
		pausedGate := func(ctx context.Context) (bool, error) {
			return settingsResolver.ResolveEnginePaused(ctx)
		}
		platformGate := newEgressGate(egressSvc, gatedLimiter, clk, pausedGate)
		if platformGate == nil {
			closeFn()
			return nil, errors.New("assembly: platform egress gate is not wired")
		}
		// 交互面 provider：detect/verify/person-name/device-refresh/
		// auto-approve/窗口发现都经它，先过急停与出口闸再发平台请求。
		// worker 仍收裸 provider：它有自己的 Step 门与限速，避免双重排队。
		gated := gatedProvider{inner: provider, gate: platformGate}
		accountSvc, err := appaccount.NewService(appaccount.Deps{
			Accounts:         pg.NewAccountRepo(db),
			Schools:          schoolRepo,
			Audit:            audits,
			Tx:               db,
			Clock:            clk,
			Cipher:           cipher,
			Owner:            userRepo,
			Device:           accountDeviceReader{provider: gated},
			Settings:         settingsRepo,
			Identity:         gated,
			SchoolProjection: schoolSvc,
			Quota:            settingsResolver,
			ReviewAlerts:     notificationDispatcher,
			Logger:           logger,
		})
		if err != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: account service: %w", err)
		}
		// 关闭顺序：先取消并等待在飞自动核验，再关池。
		closeAccount := closeFn
		closeFn = func() {
			ctx, cancel := context.WithTimeout(context.Background(), shutdownBudget)
			accountSvc.Shutdown(ctx)
			cancel()
			closeAccount()
		}
		userSvc, err := appuser.NewService(appuser.Deps{
			Users:         userRepo,
			Audit:         audits,
			Tx:            db,
			Clock:         clk,
			KDF:           kdf,
			Quota:         settingsResolver,
			Sessions:      issuer,
			OwnerAccounts: userRepo,
		})
		if err != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: user service: %w", err)
		}
		schools = schoolhttp.NewHandler(schoolSvc, adminSvc)
		admins = adminhttp.NewHandler(adminSvc, adminSvc).WithReauth(authSvc)
		// 二次口令用例注入三个危险操作面：改角色/删用户/重置口令/恢复/新建、
		// 凭据编辑/删号/自助删号/设备刷新/恢复、学校管理员绑定/解绑。
		// 用例是 authSvc 的窄接口，handler 只见 Reauthenticate。
		accounts = accounthttp.NewHandler(accountSvc, adminSvc, guard).WithReauth(authSvc)
		users = userhttp.NewHandler(userSvc, adminSvc).WithReauth(authSvc)
		// 姓名揭示审计与凭据读取是同一个账号用例实例：揭示行由它追加。
		// verifier 用交互面 gated provider：person-name 与 verify 同过急停/出口闸。
		signing = signinghttp.NewHandler(accountSvc, adminSvc, gated).WithRevealAudit(accountSvc)

		// 事件总线先于 worker 与计划装配：两者的发布端口引用同一实例。
		broker := appevents.NewBroker()
		// 执行循环：手动签到入队 + 进程启动时回收无租约或租约过期的 running 行。
		// 出口服务与限速器已在交互面之前装配，两者共用同一实例。
		// 图片库先于执行循环装配：worker 的选图端口引用同一实例。
		// loc 已在通知投递装配处加载（首个使用者），此处直接复用。
		blobs, err := storage.NewFS(cfg.PhotoDir)
		if err != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: photo storage: %w", err)
		}
		// 同一仓储服务图片库与学校默认图：默认图登记在 schools.default_photo_id。
		photoRepo := pg.NewPhotoRepo(db)
		photoSvc, err := appphotos.NewService(appphotos.Deps{
			Store: photoRepo, Blobs: blobs, Clock: clk,
			Audit: audits,
			Tx:    db,
			Options: appphotos.Options{
				MaxPixels: photoMaxPixels, MaxSidePx: photoMaxSidePx,
				// 随机裁切缺省关闭，配置显式开启后才裁。
				Crop: cfg.PhotoCrop,
				// 解码闸按进程计：图片入口只有这一个服务。
				Decode: coreimage.NewGate(coreimage.DecodeConcurrency),
			},
			Accounts:     accountSvc,
			SchoolPhotos: photoRepo,
		})
		if err != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: photo service: %w", err)
		}
		// 保留期清理的生产调用者：启动即一轮，之后每 24h 一轮。
		// 用独立 context：Build 的超时 context 在返回时取消，会把循环一起停掉。
		// 关闭路径先停循环再关池；Stack.Close 已包 sync.Once，重复调用安全。
		stopRetention, err := appphotos.StartRetention(context.Background(), photoSvc, logger)
		if err != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: retention loop: %w", err)
		}
		closeDB := closeFn
		closeFn = func() {
			stopRetention()
			closeDB()
		}
		// 过期数据清理：会话、重置令牌、90 天前的任务行。
		// 与图片保留期分开：一个是用户策略，一个是表大小。
		retentionSvc, err := appretention.NewService(appretention.Deps{
			Store:    pg.NewMaintenanceRepo(db),
			Clock:    clk,
			Location: loc,
			Logger:   logger,
		})
		if err != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: retention service: %w", err)
		}
		stopDataRetention := appretention.Start(context.Background(), retentionSvc, logger)
		beforeRetention := closeFn
		closeFn = func() {
			stopDataRetention()
			beforeRetention()
		}
		// 通知邮件的重试循环：启动即跑一轮，之后每 DeliveryInterval 一轮。
		// 独立 context：Build 的超时 context 在返回时取消，会把循环一起停掉。
		stopNotifyDeliveries := appnotify.Start(context.Background(), notificationDispatcher, logger)
		beforeNotify := closeFn
		closeFn = func() {
			stopNotifyDeliveries()
			beforeNotify()
		}
		locationSvc, err := applocation.NewService(applocation.Deps{
			Store:    pg.NewLocationRepo(db),
			Accounts: accountSvc,
			Audit:    audits,
			Tx:       db,
			Clock:    clk,
		})
		if err != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: location service: %w", err)
		}
		// 排期仓储同时是 worker 的 Store：凭据错结算要写账号状态与引擎审计，
		// 故注入审计仓储。缺它时结算报错（不静默跳过审计）。
		scheduleRepo := pg.NewScheduleRepoWithAudit(db, audits).
			WithLease(cfg.TaskLease).
			// 回收冷却：租约到期不等于持有者已死。落点=now+grace 让慢提交
			// 先写完终态，否则回收来的行下一 tick 就被第二个执行体领走。
			WithReclaimGrace(cfg.ReclaimGrace)
		// 队列积压族：scrape 时读一次 sign_tasks 计数，无后台刷新。
		// 业务日与到期判定都取装配时钟与时区，与 EngineSnapshot 同源。
		mx.RegisterQueue(func(ctx context.Context) (coreschedule.QueueCounts, error) {
			now := clk.Now()
			return scheduleRepo.QueueCounts(ctx, now.In(loc).Format("2006-01-02"), now)
		})
		workerSvc, err = appworker.NewService(buildWorkerDeps(cfg, workerDeps{
			store:    scheduleRepo,
			creds:    workerCredentials{svc: accountSvc, kid: cipher.KID()},
			signer:   provider,
			egress:   egressSvc,
			clock:    clk,
			location: loc,
			// P5-C 注入面：定位策略与选图。缺端口时对应面退回现行为。
			locations: locationSvc,
			photos:    photoSvc,
			// P6 注入面：任务事件发布。缺端口时不发事件。
			notifier: WorkerNotifier{Broker: broker, Clock: clk},
			// 0v8 B 注入面：结算后的通知投递。缺端口时不投递。
			alerts: notificationDispatcher,
			// 手动签到多候选任务随机选点。
			picker: appworker.NewRandomTaskPicker(),
			// 结论原因进日志（OCR M1）。
			logger: logger,
			// 3a 全局暂停门：每轮 Step 前查 settings 行 engine.paused 的
			// 覆盖链生效值（DB>缺行 false，坏行 fail-closed）。
			// 与交互面 gated provider 共用同一闭包。
			paused: pausedGate,
			// 与交互面共用同一限速器实例：同闸同预算（批 abs R1 / F2）。
			// 传入的是埋点装饰后的同一实例，拒绝计数与放行判定同源。
			limiter: gatedLimiter,
			// /metrics 结算观测：结论词×耗时。未装配时 worker 行为不变。
			settle: mx.Settle(),
			// 一次尝试的总截止：配置显式值优先，否则派生 0.8×租约。
			// 必须早于租约到期，否则回收器会在持有者还在提交时把它放回去。
			attemptBudget: workerAttemptBudget(cfg),
		}))
		if err != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: worker service: %w", err)
		}
		recoverCtx, cancelRecover := context.WithTimeout(context.Background(), startupRecoverBudget)
		defer cancelRecover()
		if n, recErr := workerSvc.Recover(recoverCtx); recErr != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: recover orphan tasks: %w", recErr)
		} else if n > 0 {
			logger.Info("worker: recovered orphan running rows", logfield.KeyCount, n)
		}
		signing.WithManual(workerSvc)
		// 手动签到的可见面判据：user 只能签自己的账号，
		// admin 只能签绑定学校的账号（跨校回 404）。
		signing.WithAccess(accountSvc)
		// 批量签到的账号键限流：与单条端点共用同一 Guard，
		// 逐项判定，命中项回 rate_limited 不拖垮整批。
		signing.WithAccountLimiter(guard)

		photoLib = photoshttp.NewHandler(photoSvc, adminSvc)
		locLib = locationhttp.NewHandler(locationSvc, adminSvc)

		prefRepo := pg.NewTimePrefRepo(db)
		// 标准窗口对的每请求解析（DB 覆盖行>core 常量；半对整对回退）。
		// **单一闭包**同时喂计划 fallback 与自选展示窗（3b 复审 F1：
		// 默认窗可写回后，两处必须同源，不得各持一份常量）。
		defaultWindowPair := func(ctx context.Context) (int, int, error) {
			return settingsResolver.ResolveSignWindow(ctx,
				coreschedule.DefaultSignWindowStartMinute, coreschedule.DefaultSignWindowEndMinute)
		}
		scheduleSvc, err := appschedule.NewService(appschedule.Deps{
			Windows:  scheduleRepo,
			Plans:    scheduleRepo,
			Accounts: scheduleRepo,
			Discover: scheduleDiscoverer{provider: gated, accounts: accountSvc, tasks: scheduleRepo, Logger: logger},
			Prefs:    prefRepo,
			// 用户自选读面的当日账号/任务解析：与计划仓储同源。
			Self: scheduleRepo,
			Tx:   db,
			// P2-3 注入面：人工窗口覆盖与审计链同事务。缺端口时写覆盖面
			// fail-closed 回内部错误（不得静默跳过审计）。
			Audit: audits,
			Clock: clk,
			// P6 注入面：计划事件发布。缺端口时不发事件。
			Notifier: ScheduleNotifier{Broker: broker, Clock: clk},
			// 0v8 B 注入面：容量缺口通知。缺端口时不投递。
			CapacityAlerts: notificationDispatcher,
			// 3b 注入面：fallback 窗口的全局默认值每请求解析
			//（DB 覆盖行>core 常量；半对整对回退）。缺端口时行为与常量一致。
			Defaults: defaultWindowPair,
			// 显式手动面写库前判急停：与 worker/交互面同一闭包。
			Paused: pausedGate,
			// 窗口发现失败的原因进日志（OCR M1）。
			Logger: logger,
		})
		if err != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: schedule service: %w", err)
		}
		prefSvc, err := apptimepref.NewService(apptimepref.Deps{
			Store: prefRepo, Clock: clk,
			Allow: func(ctx context.Context) (bool, error) {
				// sett2：自选开关每请求读 DB 覆盖行，行缺失回 env 值。
				return settingsResolver.ResolveBool(ctx, appsettings.KeyScheduleAllowTimePref, cfg.AllowTimePref)
			},
			// 3b F1：展示窗与计划 fallback 窗共用同一解析闭包（同源防漂移）。
			Window:   defaultWindowPair,
			Cooldown: cfg.TimePrefCooldown,
		})
		if err != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: time preference service: %w", err)
		}
		statsSvc, err := appstats.NewService(pg.NewStatsRepo(db))
		if err != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: stats service: %w", err)
		}
		// 每片槽数取一个 5 分钟片的原始吞吐（util=1）。
		// 与容量公式同源：容量只是把全窗吞吐再乘利用系数。
		slots := corecapacity.Capacity(coreplan.SlotSpan, cfg.Workers, cfg.AvgAttempt, cfg.EgressRate, 1.0)
		if slots < 1 {
			slots = 1
		}
		planning = schedulehttp.NewHandler(scheduleSvc, prefSvc, adminSvc, schedulehttp.Config{
			Location: loc, Clock: clk, Workers: cfg.Workers, Avg: cfg.AvgAttempt,
			Rate: cfg.EgressRate, Util: corecapacity.UtilDefault,
			// SignDist 不再持静态副本：每请求经 Overrides 读 DB（缺行=front）。
			SlotsPerSlice: slots, UsePrefs: cfg.AllowTimePref,
			EdgeFront: cfg.EdgeFront, EdgeBack: cfg.EdgeBack,
			// sett2/3c：可写回键每请求解析（DB 覆盖 env）；静态值仍是 env 兜底。
			Overrides: settingsOverrides{resolver: settingsResolver, cfg: cfg},
			Logger:    logger,
		}).WithStats(statsSvc)
		// 运行页任务检索：只读，与计划用例共用排期仓储。
		taskLib = schedulehttp.NewTasksHandler(
			appschedule.NewTaskQuery(scheduleRepo, clk, loc), adminSvc,
			schedulehttp.Config{Location: loc, Clock: clk})
		// 执行监控：快照用例与循环进程时刻同一实例（UX-5）。
		// 3a：快照带全局暂停态（settings 行 engine.paused），写面挂二次口令
		// （暂停与恢复都仅 master；写与审计同事务在用例层）。
		engineState = appworker.NewEngineState()
		engineLib = schedulehttp.NewEngineHandler(
			appschedule.NewEngineQuery(scheduleRepo, clk, loc), engineState, adminSvc).
			WithPauseGate(settingsSvc, authSvc)
		// 日切构建：启动补建 + 业务日 00:10 定时。参数与 HTTP 建计划同源。
		daily, err := appschedule.NewDailyCron(&appschedule.DailyBuilder{
			Service: scheduleSvc, Tasks: scheduleRepo, Clock: clk, Location: loc,
			// P0-3：日切铺行后刷新 sign_tasks 统计（失败只 Warn）。
			Analyzer: scheduleRepo,
			Params: appschedule.BuildParams{
				Workers: cfg.Workers, Avg: cfg.AvgAttempt, Rate: cfg.EgressRate,
				Util: corecapacity.UtilDefault, SlotsPerSlice: slots, SignDist: appschedule.SignDistFront,
				UsePrefs: cfg.AllowTimePref, EdgeFront: cfg.EdgeFront, EdgeBack: cfg.EdgeBack,
			},
			// sett2：日切构建每次重读覆盖行；当日已铺行不回改，改值次日生效。
			Overrides: func(ctx context.Context) (appschedule.BuildOverrides, error) {
				return buildScheduleOverrides(ctx, settingsResolver, cfg)
			},
			// 3b：周末门关闭时如实记一行（不铺行不留日志就没有任何痕迹）。
			Logger: logger,
		}, logger)
		if err != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: daily build cron: %w", err)
		}
		if err := daily.Start(); err != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: start daily build cron: %w", err)
		}
		prevClose := closeFn
		closeFn = func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			_ = daily.Stop(ctx)
			cancel()
			prevClose()
		}
		// 每日签到失败摘要：业务日 09:00 发上一日，启动补发一次。
		// 与日切构建互不共享状态；摘要只读 sign_tasks 的 failed 终态。
		digestCron, err := appnotify.NewDigestCron(notificationDispatcher, clk, loc, logger)
		if err != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: digest cron: %w", err)
		}
		if err := digestCron.Start(); err != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: start digest cron: %w", err)
		}
		prevDigestClose := closeFn
		closeFn = func() {
			ctx, cancel := context.WithTimeout(context.Background(), shutdownBudget)
			_ = digestCron.Stop(ctx)
			cancel()
			prevDigestClose()
		}
		diagSvc, err := appdiagnostic.NewService(appdiagnostic.Deps{
			Accounts: accountSvc,
			Store:    pg.NewDiagnosticRepo(db),
			Clock:    clk,
			Location: loc,
		})
		if err != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: diagnostic service: %w", err)
		}
		cookieName := auth.CookieName
		if cfg.InsecureCookies {
			cookieName = auth.InsecureCookieName
		}
		eventLib = eventshttp.NewHandler(broker, diagSvc, adminSvc, clk, nil).
			WithSessionResolver(issuer, cookieName)
		calendarSvc, err := appcalendar.NewService(appcalendar.Deps{
			Store:    pg.NewCalendarRepo(db),
			Clock:    clk,
			Location: loc,
		})
		if err != nil {
			closeFn()
			return nil, fmt.Errorf("assembly: sign calendar service: %w", err)
		}
		calendarLib = calendarhttp.NewHandler(calendarSvc, adminSvc)
	}

	engine, err := router.New(router.Options{
		Sessions:        issuer,
		Auth:            authSvc,
		Authorizer:      authz,
		Clock:           clk,
		Logger:          logger,
		InsecureCookies: cfg.InsecureCookies,
		Schools:         schools,
		Admins:          admins,
		Accounts:        accounts,
		Users:           users,
		Signing:         signing,
		Schedule:        planning,
		Tasks:           taskLib,
		Engine:          engineLib,
		Photos:          photoLib,
		Locations:       locLib,
		Events:          eventLib,
		Calendar:        calendarLib,
		Notify:          notifyLib,
		System:          systemLib,
		Audit:           auditLib,
		RateLimit:       guard,
		LoginOrigin:     publicOrigin(cfg.PublicBaseURL),
		TrustedProxies:  trustedProxies,
		UIDir:           cfg.UIDir,
		DocsDir:         cfg.DocsDir,
		// 人机验证只随认证用例存在：allow-no-db 时没有用例，也就不能放开 CSP。
		Turnstile: humanOn && authSvc != nil,
		// /metrics 是运维端点，不进契约：entry 只接 http.Handler，
		// 不 import prometheus（守卫测试钉住导入面）。
		Metrics: mx.Handler(),
	})
	if err != nil {
		closeFn()
		return nil, err
	}
	// Close 幂等：srv.Shutdown 触发一次，Run 的收尾再显式调一次。
	var closeOnce sync.Once
	closeAll := func() { closeOnce.Do(closeFn) }
	return &Stack{Engine: engine, DB: db, Worker: workerSvc, EngineState: engineState, Metrics: mx, Close: closeAll}, nil
}
