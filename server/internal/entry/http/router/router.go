// Package router 装配 Gin 引擎、中间件链与生成的契约处理器。
//
// # 功能
// 建路由、串中间件、读会话 cookie。
// 认证端点由 Options.Auth 注入；未注入时保持 501。
// 学校、管理员、账号、用户四组端点委托到域处理器。
// 本包**不**连数据库、**不**写业务逻辑。
//
// # 归属
// entry/http 入口层。存储与用例经 Options 注入，路由不自行构造依赖。
//
// # 复用
// New、Options、AuthService；server 实现生成的契约接口。
//
// # 口径
// 中间件顺序固定：requestID → mergeListHeaders → bodyLimit → accessLog →
// recoverPanic → securityHeaders → clientMeta → rateLimitInbound →
// authenticate → requireCSRF。
// 不安全 cookie 名只用于本地 HTTP。
package router

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"

	appaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/audit"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/auth"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	corescope "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/scope"
	accounthttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/account"
	adminhttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/admin"
	audithttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/audit"
	calendarhttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/calendar"
	eventshttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/events"
	locationhttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/location"
	notifyhttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/notify"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/oapi"
	photoshttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/photos"
	ratelimit "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/ratelimit"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/respond"
	schedulehttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/schedule"
	schoolhttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/school"
	signinghttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/signing"
	systemhttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/system"
	userhttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/user"
)

// Options 装配路由。Sessions 必填；其余有默认值。
//
// Schools、Admins、Accounts、Users 是四组业务端点的域处理器。
// 生产由 cmd/server 装配；为 nil 时对应端点回 501，
// 该状态只出现在测试或降级进程里。
type Options struct {
	Sessions auth.SessionIssuer
	// Auth 是认证用例。为 nil 时登录、登出与口令重置回 501。
	// 生产必须有值；cmd/server 在配置了数据库时注入。
	Auth AuthService
	// Authorizer 把会话用户解析为作用域与审计主体。
	// 驱动 master 专属的注册开关与审计可见面；为 nil 时注册开关回 501，
	// 审计列表与巡检回 500（fail-closed）。
	Authorizer Authorizer
	Clock      clock.Clock
	// InsecureCookies 选择无前缀的 cookie 名。
	// 浏览器拒绝不带 Secure 的 __Host- cookie，故仅限本地 HTTP。
	InsecureCookies bool
	Logger          *slog.Logger
	// Schools、Admins、Accounts、Users 是四组业务端点的域处理器。
	// 为 nil 时对应端点回 501，装配代码必须显式决定。
	Schools  *schoolhttp.Handler
	Admins   *adminhttp.Handler
	Accounts *accounthttp.Handler
	Users    *userhttp.Handler
	// Signing 校验账号凭据。为 nil 时校验端点回 501。
	Signing *signinghttp.Handler
	// Schedule 提供计划、容量与自选时间片端点。
	// 为 nil 时这些端点回 501。
	Schedule *schedulehttp.Handler
	// Tasks 提供运行页任务检索与 CSV 导出端点。
	// 为 nil 时这些端点回 501。
	Tasks *schedulehttp.TasksHandler
	// Engine 提供执行监控快照端点。为 nil 时该端点回 501。
	Engine *schedulehttp.EngineHandler
	// Photos 提供图片库端点。为 nil 时这些端点回 501。
	Photos *photoshttp.Handler
	// Locations 提供账号定位策略端点。为 nil 时这些端点回 501。
	Locations *locationhttp.Handler
	// Events 提供管理员事件流与诊断轮询端点。为 nil 时这些端点回 501。
	Events *eventshttp.Handler
	// Calendar 提供用户签到日历端点。为 nil 时这些端点回 501。
	Calendar *calendarhttp.Handler
	// Notify 提供通知订阅与站内信读端点。为 nil 时这些端点回 501。
	Notify *notifyhttp.Handler
	// System 提供设置名册、公告与测试邮件端点。为 nil 时这些端点回 501。
	System *systemhttp.Handler
	// Audit 提供审计只读列表端点。为 nil 时该端点回 501。
	Audit *audithttp.Handler
	// RateLimit 限制入站速率。nil 表示不限流：只用于测试与降级进程。
	// 生产装配必须给值，且必须带可信代理表。
	RateLimit *ratelimit.Guard
	// LoginOrigin 是登录端点接受的页面来源（scheme://host[:port]）。
	// 空串表示只做同源判定；跨站 Origin 一律 403。
	LoginOrigin string
	// TrustedProxies 是可信反向代理网段。
	// 只有它们的 X-Forwarded-Proto 才用于判定登录 scheme。
	// 与限流开关解耦：关限流时登录来源仍能判对。
	TrustedProxies []ratelimit.Prefix
	// UIDir 是前端构建产物目录（含 index.html）。
	// 空表示只提供 API；非空时未命中的路径交给页面路由。
	// 目录无效或缺 index.html 时 New 失败：启动期暴露，不带病上线。
	UIDir string
	// DocsDir 是合规文档目录（CHANGELOG.md、USER_AGREEMENT.md、PRIVACY_POLICY.md）。
	// 空表示未提供：更新日志与协议页回退内置文案，不报错。
	DocsDir string
	// Turnstile 表示启用了人机验证：为 Cloudflare 控件放开 CSP 的
	// script-src/frame-src/connect-src。关闭时 CSP 与旧基线逐字相同。
	Turnstile bool
	// Metrics 是 /metrics 抓取端点（Prometheus 文本格式）。
	// 运维面不是业务契约：文本格式没有 JSON 形状，与文档页同批挂在
	// 契约之外。为 nil 时不挂该路由（进程不提供指标面）。
	Metrics http.Handler
	// MetricsAllow 是允许抓取 /metrics 的来源网段。
	// 空表即全部拒绝（fail-closed）；来源判定走可信代理解析。
	MetricsAllow []ratelimit.Prefix
	// OfficialDomains 是官方站点域名表（已归一化）。
	// 空是合法形态：/site-meta 回空列表，New 在启动日志留一条 WARN。
	OfficialDomains []string
	// ReportContact 是举报联系方式文本；/site-meta 原样回显，空表示未提供。
	ReportContact string
	// ServiceFree 是免费声明开关；只决定 /site-meta 的 free 字段，
	// 公告文案是固定文本。
	ServiceFree bool
}

// Authorizer 把会话用户解析为作用域与审计主体。
// 实现是 app/schooladmin.Service；入口层只依赖这个窄接口。
type Authorizer interface {
	Authorize(ctx context.Context, user auth.User) (corescope.Scope, appaudit.Actor, error)
}

// server 实现生成的契约接口。
// 全部业务端点委托给域处理器。
type server struct {
	sessions       auth.SessionIssuer
	auth           AuthService
	authorizer     Authorizer
	cookies        sessionCookie
	schools        *schoolhttp.Handler
	admins         *adminhttp.Handler
	accounts       *accounthttp.Handler
	users          *userhttp.Handler
	signing        *signinghttp.Handler
	schedule       *schedulehttp.Handler
	tasks          *schedulehttp.TasksHandler
	engine         *schedulehttp.EngineHandler
	photos         *photoshttp.Handler
	locations      *locationhttp.Handler
	events         *eventshttp.Handler
	calendar       *calendarhttp.Handler
	notify         *notifyhttp.Handler
	system         *systemhttp.Handler
	audit          *audithttp.Handler
	rateLimit      *ratelimit.Guard
	loginOrigin    string
	trustedProxies []ratelimit.Prefix
	// metricsAllow 是 /metrics 的来源白名单；空表即全部拒绝。
	metricsAllow []ratelimit.Prefix
	// docs 服务更新日志与协议页。DocsDir 为空时它只回回落文案。
	docs *docsHandler
	// siteMeta 是 GET /site-meta 的定型载荷：启动期一次装配，运行期只读。
	// 值来自配置；变更须重启——与文档目录同一口径。
	siteMeta siteMetaResponse
}

// New 构造 HTTP 引擎。缺 SessionIssuer 时**失败关闭**。
func New(opts Options) (*gin.Engine, error) {
	if opts.Sessions == nil {
		return nil, errors.New("router: nil SessionIssuer")
	}
	clk := opts.Clock
	if clk == nil {
		clk = clock.System{}
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	srv := &server{
		sessions:   opts.Sessions,
		auth:       opts.Auth,
		authorizer: opts.Authorizer,
		cookies:    newSessionCookie(opts.InsecureCookies),
	}
	if srv.auth == nil {
		// 显性可见：没有用例就没有可用登录。
		// 健康检查与 me 仍可服务，其余认证端点回 501。
		logger.Warn("auth endpoints are not wired: login, logout, password reset and password change return 501")
	}
	srv.schools = opts.Schools
	srv.admins = opts.Admins
	srv.accounts = opts.Accounts
	srv.users = opts.Users
	srv.signing = opts.Signing
	srv.schedule = opts.Schedule
	srv.tasks = opts.Tasks
	srv.engine = opts.Engine
	srv.photos = opts.Photos
	srv.locations = opts.Locations
	srv.events = opts.Events
	srv.calendar = opts.Calendar
	srv.notify = opts.Notify
	srv.system = opts.System
	srv.audit = opts.Audit
	srv.rateLimit = opts.RateLimit
	srv.loginOrigin = opts.LoginOrigin
	srv.trustedProxies = opts.TrustedProxies
	srv.metricsAllow = opts.MetricsAllow
	srv.docs = newDocsHandler(opts.DocsDir)
	// 公开声明面：空域名表是合法部署形态，不是错误——但必须显性可见，
	// 否则「官方域名」声明在没人注意的配置里静默消失。
	srv.siteMeta = newSiteMetaResponse(opts.OfficialDomains, opts.ReportContact, opts.ServiceFree)
	if len(srv.siteMeta.OfficialDomains) == 0 {
		logger.Warn("site meta: official domains are not configured; GET /site-meta returns an empty list and mail footers omit the official-site line")
	}

	engine := gin.New()
	middlewares := []gin.HandlerFunc{
		requestID(),
		mergeListHeaders(),
		bodyLimit(requestBodyLimit),
		accessLog(logger, clk),
		recoverPanic(logger),
		securityHeaders(opts.Turnstile),
	}
	if opts.Metrics != nil {
		// /metrics 变体守卫放在基础响应包装（请求 ID/访问日志/panic 恢复/
		// 安全头）之后、来源解析/限流/鉴权之前：变体的 404 带同样的
		// X-Request-Id、安全头、trace_id 与访问日志（与其它 404 同口径，
		// 不借响应形状泄露端点存在性）；同时不消耗限流桶、不需要会话。
		middlewares = append(middlewares, srv.metricsPathGuard())
	}
	middlewares = append(middlewares,
		// 来源摘要在会话签发时读取；它不做任何判定。
		srv.clientMeta(),
		// 限流在解析会话之前：未认证洪水不得先付一次会话查询。
		srv.rateLimitInbound(),
		srv.authenticate(),
		srv.requireCSRF(),
	)
	engine.Use(middlewares...)
	oapi.RegisterHandlersWithOptions(engine, srv, oapi.GinServerOptions{
		ErrorHandler: func(c *gin.Context, err error, _ int) {
			bindError(c, err)
		},
	})
	// 文档页、爬虫协议与公开声明是页面/声明路由，不进契约：它们不依赖
	// 契约生成物，读者包括未登录用户与站外程序。
	// 挂在契约注册之后、NoRoute 之前：命中即由这里回，未命中才落页面路由。
	engine.GET("/terms", srv.docs.terms)
	engine.GET("/privacy", srv.docs.privacy)
	engine.GET("/robots.txt", srv.docs.robots)
	// /metrics 与文档页同批挂契约之外：Prometheus 文本不是 JSON API。
	// 免会话见 publicPaths 登记；来源网段白名单是应用层纵深
	// （反代/Tunnel 片段拒绝是主控，见 deploy/README）。
	if opts.Metrics != nil {
		engine.GET("/metrics", srv.metricsGuard(opts.Metrics))
		// catch-all 接住 /metrics/ 与多斜杠变体，避免 Gin 按全局
		// RedirectTrailingSlash 回 301；metricsPathGuard 命中斜杠变体
		// 直接 404，/metrics/foo 子路径由终端处理器回 404。
		engine.GET("/metrics/*rest", srv.metricsVariantNotFound)
	}
	engine.GET("/site-meta", srv.serveSiteMeta)
	if opts.UIDir != "" {
		ui, err := newUIHandler(opts.UIDir)
		if err != nil {
			return nil, err
		}
		engine.NoRoute(ui.serve)
	} else {
		engine.NoRoute(routeNotFound)
	}
	return engine, nil
}

// HealthCheck 报告进程正在服务请求。
func (s *server) HealthCheck(c *gin.Context) {
	respond.JSON(c.Writer, http.StatusOK, oapi.HealthStatus{Status: oapi.HealthStatusStatus("ok")})
}
