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

	"github.com/gin-gonic/gin"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/config"
	appmetrics "github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/metrics"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/pg"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/session"
	appaccount "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/account"
	appauth "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/auth"
	appegress "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/egress"
	appevents "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/events"
	applocation "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/location"
	appnotify "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/notify"
	appphotos "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/photos"
	appschool "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/school"
	appadmin "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/schooladmin"
	appsettings "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/settings"
	appuser "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/user"
	appworker "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/worker"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/auth"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	coremail "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/mail"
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

// buildState 是 Build 的装配状态：配置输入定型一次，
// 各域构造器按依赖顺序填充输出；closeFn 只追加不覆盖，
// 每个域把自己的收尾包在上一层之外，Close 因此逆序执行。
type buildState struct {
	cfg    *config.Config
	logger *slog.Logger
	clk    clock.System

	// humanOn 在 Build 顶层定型：人机验证端口与路由的 CSP 开关都用它。
	// 只认 log/on 是启用：Config 零值 Mode 是空串（结构体字面量的测试
	// 夹具就是这样建的），不能把空串当成未关闭而造出空密钥的验证器。
	humanOn bool

	// 只依赖配置的共享面。
	trustedProxies   []ratelimit.Prefix
	metricsAllow     []ratelimit.Prefix
	guard            *ratelimit.Guard
	mailTestThrottle *ratelimit.Throttle
	mx               *appmetrics.Metrics

	// closeFn 是已装配资源的释放链；空操作初值使失败路径无需判空。
	closeFn func()

	// 数据库与基础设施。
	db                  *pg.DB
	audits              *pg.AuditRepo
	settingsRepo        *pg.SettingsRepo
	settingsResolver    *appsettings.Resolver
	cipher              *appaccount.Cipher
	mailResolver        *appsettings.MailResolver
	mailer              coremail.Sender
	webhookSender       corewebhook.Sender
	webhookTestThrottle *ratelimit.Throttle

	// 业务域服务。
	schoolRepo *pg.SchoolRepo
	schoolSvc  *appschool.Service
	adminSvc   *appadmin.Service
	// authz 驱动 master 专属写操作与审计可见面：注册开关、审计列表、
	// 审计巡检都经它定 scope。无数据库时为 nil：注册开关回 501，
	// 审计列表与巡检回 500（fail-closed）。
	authz        router.Authorizer
	settingsSvc  *appsettings.Service
	issuer       auth.SessionIssuer
	authSvc      *appauth.Service
	kdf          *auth.Bounded
	userRepo     *pg.UserRepo
	userSvc      *appuser.Service
	loc          *time.Location
	provider     *yiban.Provider
	egressSvc    *appegress.Service
	gatedLimiter appworker.RateGate
	pausedGate   func(ctx context.Context) (bool, error)
	gated        gatedProvider
	accountSvc   *appaccount.Service
	broker       *appevents.Broker
	// notificationDispatcher 是管理员事件、用户失败邮件与每日摘要的同一投递面。
	notificationDispatcher *appnotify.Dispatcher
	photoSvc               *appphotos.Service
	locationSvc            *applocation.Service
	scheduleRepo           *pg.ScheduleRepo
	workerSvc              *appworker.Service
	// engineState 是执行循环的进程内时刻记录，DB 分支构造：
	// 循环（Run）写入，执行监控端点读取，两者共享同一实例。
	// 无数据库时保持 nil：没有循环就没有进程时刻。
	engineState *appworker.EngineState

	// 入口处理器。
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
}

// newBuildState 定型配置输入与进程时钟；closeFn 初值为空操作。
func newBuildState(cfg *config.Config, logger *slog.Logger) *buildState {
	return &buildState{
		cfg:     cfg,
		logger:  logger,
		clk:     clock.System{},
		closeFn: func() {},
		humanOn: cfg.TurnstileMode == config.TurnstileModeLog || cfg.TurnstileMode == config.TurnstileModeOn,
	}
}

// prepare 构造只依赖配置的共享面：可信代理表、入站限流、测试邮件冷却与
// /metrics 埋点集。它在两条装配路径之前执行：无数据库时 /metrics 端点仍在。
func (s *buildState) prepare() error {
	cfg, logger := s.cfg, s.logger
	// 可信代理表同时服务登录来源判定；与限流开关解耦。
	trustedProxies, err := ratelimit.ParseTrustedProxies(cfg.TrustedProxies)
	if err != nil {
		return fmt.Errorf("assembly: trusted proxies: %w", err)
	}
	s.trustedProxies = trustedProxies
	// /metrics 来源白名单：非法 CIDR 即启动失败，不静默忽略。
	metricsAllow, err := ratelimit.ParsePrefixes(cfg.MetricsAllowedCIDRs)
	if err != nil {
		return fmt.Errorf("assembly: metrics allowed cidrs: %w", err)
	}
	s.metricsAllow = metricsAllow
	// 限流面只依赖配置：提前构造，账号处理器与路由共用同一实例。
	guard, err := buildRateLimit(cfg)
	if err != nil {
		return err
	}
	s.guard = guard
	// 测试邮件冷却：每个管理员 60s 一封。复用入站限流器的令牌桶实现，
	// 但独立实例与键前缀：不占用登录/签到等账号限流额度。
	mailTestThrottle, err := buildMailTestThrottle()
	if err != nil {
		return err
	}
	s.mailTestThrottle = mailTestThrottle
	reportConfiguredCapacity(logger, cfg)

	// /metrics 埋点集先于两条装配路径：无数据库时端点仍在（计数族与
	// 直方图可见），只缺队列积压族——没有库就没有水位可读。
	s.mx = appmetrics.New(logger)
	return nil
}

// fail 释放已装配资源并返回原错误。每个失败点只调一次。
func (s *buildState) fail(err error) error {
	s.closeFn()
	return err
}

// pushClose 把 fn 追加到关闭链前端：后装配的域先收尾。
func (s *buildState) pushClose(fn func()) {
	prev := s.closeFn
	s.closeFn = func() {
		fn()
		prev()
	}
}

// ginModeForEnv 把 YIBAN_ENV 映射到 Gin 运行模式：
// development 保留 debug 便于本地排查，test 用 test，staging/production 用 release。
func ginModeForEnv(env string) string {
	switch env {
	case "development":
		return gin.DebugMode
	case "test":
		return gin.TestMode
	default:
		return gin.ReleaseMode
	}
}

// Build 装配数据库、用例与路由。
//
// 有 DSN 时：迁移 → 连接池 → 仓储 → 认证与全部业务域用例。
// 无 DSN 时：内存会话；认证与业务域端点回 501，并打印警告。
// **不静默降级**：没有数据库就没有可用登录，警告写在启动日志里。
// Build 装配全部服务与真实签到提供方。
// 函数体只保留域间依赖顺序；每个域一个构造器（见 assembly_*.go）。
func Build(cfg *config.Config, logger *slog.Logger) (*Stack, error) {
	if cfg == nil {
		return nil, errors.New("assembly: nil config")
	}
	if logger == nil {
		logger = slog.Default()
	}
	// Gin 运行模式按现有环境模型定型；必须在建路由之前设置，
	// 否则 production 默认 debug 会把整张路由表打印到 stdout。
	gin.SetMode(ginModeForEnv(cfg.Env))
	s := newBuildState(cfg, logger)
	if err := s.prepare(); err != nil {
		return nil, s.fail(err)
	}

	if strings.TrimSpace(cfg.DatabaseURL) == "" {
		s.issuer = session.NewMemory(s.clk, cfg.HashPepper)
		logger.Warn("auth endpoints are disabled: YIBAN_DATABASE_URL is empty")
		logger.Warn("user, school, admin and account endpoints return 501: YIBAN_DATABASE_URL is empty")
	} else {
		// 依赖顺序：锁与迁移 → 基础设施 → 访问域 → 设置面 → 认证 → 通知 →
		// 出口闸 → 账号与用户 → 入口处理器 → 事件总线 → 图片与保留期 →
		// 位置 → 排期仓储 → worker → 排期用例 → 摘要 → 事件面 → 路由。
		if err := s.openDatabase(); err != nil {
			return nil, s.fail(err)
		}
		if err := s.buildRepos(); err != nil {
			return nil, s.fail(err)
		}
		if err := s.buildAccess(); err != nil {
			return nil, s.fail(err)
		}
		if err := s.buildSettingsSurface(); err != nil {
			return nil, s.fail(err)
		}
		if err := s.buildAuth(); err != nil {
			return nil, s.fail(err)
		}
		if err := s.buildNotify(); err != nil {
			return nil, s.fail(err)
		}
		if err := s.buildPlatformGate(); err != nil {
			return nil, s.fail(err)
		}
		if err := s.buildAccount(); err != nil {
			return nil, s.fail(err)
		}
		if err := s.buildUser(); err != nil {
			return nil, s.fail(err)
		}
		s.buildHandlers()
		// 事件总线先于 worker 与计划装配：两者的发布端口引用同一实例。
		s.broker = appevents.NewBroker()
		if err := s.buildPhotos(); err != nil {
			return nil, s.fail(err)
		}
		if err := s.buildRetention(); err != nil {
			return nil, s.fail(err)
		}
		s.startNotifyDeliveries()
		if err := s.buildLocation(); err != nil {
			return nil, s.fail(err)
		}
		s.buildScheduleStore()
		if err := s.buildWorker(); err != nil {
			return nil, s.fail(err)
		}
		s.wireSigningAndLibraries()
		if err := s.buildSchedule(); err != nil {
			return nil, s.fail(err)
		}
		if err := s.buildDigestCron(); err != nil {
			return nil, s.fail(err)
		}
		if err := s.buildEventsSurface(); err != nil {
			return nil, s.fail(err)
		}
	}

	engine, err := s.buildEngine()
	if err != nil {
		return nil, s.fail(err)
	}
	// Close 幂等：srv.Shutdown 触发一次，Run 的收尾再显式调一次。
	var closeOnce sync.Once
	closeAll := func() { closeOnce.Do(s.closeFn) }
	return &Stack{Engine: engine, DB: s.db, Worker: s.workerSvc, EngineState: s.engineState, Metrics: s.mx, Close: closeAll}, nil
}
