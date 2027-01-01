package assembly

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/config"
	turnstileadapter "github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/turnstile"
	appauth "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/auth"
	appsettings "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/settings"
	accounthttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/account"
	adminhttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/admin"
	locationhttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/location"
	photoshttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/photos"
	ratelimit "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/ratelimit"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/router"
	schoolhttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/school"
	signinghttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/signing"
	userhttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/user"
)

// 入口面的配置派生：入站限流、测试冷却与人机验证。
//
// # 功能
// buildRateLimit 构造入站限流面；两枚测试冷却构造 60s/封的独立令牌桶；
// newHumanVerifier 集中读人机验证三键；publicOrigin 收敛公开基址。
//
// # 归属
// 组合根的入口面，仅 Build 调用；路由挂载见 Build 的 router.Options。
//
// # 口径
// production 不得关闭入站限流；关闭开关返回 nil Guard（路由视为不限流）。

// buildWebhookTestThrottle 构造测试推送的每管理员冷却。
// 与测试邮件同值 60s、同形态：60s = 1/min + burst 1，独立实例不占邮件额度。
func buildWebhookTestThrottle() (*ratelimit.Throttle, error) {
	throttle, err := ratelimit.NewThrottle(ratelimit.Quota{
		PerMinute: int(time.Minute / appsettings.WebhookTestCooldown),
		Burst:     1,
	})
	if err != nil {
		return nil, fmt.Errorf("assembly: webhook test throttle: %w", err)
	}
	return throttle, nil
}

// publicOrigin 把公开基址收敛成 scheme://host[:port]。
// 解析失败返回空串：登录端点退回同源判定，不静默放行跨站。
func publicOrigin(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// buildRateLimit 构造入站限流面。
// 关闭开关时返回 nil：路由层把 nil Guard 视为不限流。
// production 例外：nil Guard 会静默关掉全部入站限速，误配
// YIBAN_RATE_LIMIT_ENABLE=false 必须启动失败；不自动改回 true，
// 否则运维看不到误配。development/test/staging 仍可关闭，供本地与压测。
// 可信代理表非法即启动失败：静默忽略会让限流按代理 IP 计数。
func buildRateLimit(cfg *config.Config) (*ratelimit.Guard, error) {
	if !cfg.RateLimitEnabled {
		if cfg.Env == "production" {
			return nil, errors.New("assembly: YIBAN_RATE_LIMIT_ENABLE=false is not allowed in production; inbound rate limiting must stay on")
		}
		return nil, nil
	}
	trusted, err := ratelimit.ParseTrustedProxies(cfg.TrustedProxies)
	if err != nil {
		return nil, fmt.Errorf("assembly: trusted proxies: %w", err)
	}
	ip, err := ratelimit.NewThrottle(ratelimit.Quota{
		PerMinute: cfg.RateIPPerMin, Burst: cfg.RateIPBurst,
	})
	if err != nil {
		return nil, fmt.Errorf("assembly: ip rate limit: %w", err)
	}
	account, err := ratelimit.NewThrottle(ratelimit.Quota{
		PerMinute: cfg.RateAccountPerMin, Burst: cfg.RateAccountBurst,
	})
	if err != nil {
		return nil, fmt.Errorf("assembly: account rate limit: %w", err)
	}
	// 建号面独立桶：批量注册脚本打不穿通用 60/min，也不与签到互相占额度。
	create, err := ratelimit.NewThrottle(ratelimit.Quota{
		PerMinute: cfg.RateCreatePerMin, Burst: cfg.RateCreateBurst,
	})
	if err != nil {
		return nil, fmt.Errorf("assembly: create rate limit: %w", err)
	}
	// 导出端点独立每 IP 桶：审计与任务 CSV 是高成本读放大，阈值更紧。
	export, err := ratelimit.NewThrottle(ratelimit.Quota{
		PerMinute: cfg.RateExportPerMin, Burst: cfg.RateExportBurst,
	})
	if err != nil {
		return nil, fmt.Errorf("assembly: export rate limit: %w", err)
	}
	// 公开注册独立每 IP 滑动窗口桶：默认 5 次/10 分钟。
	// 上限为 0 时关闭该桶（nil 实例在 Guard 内按不限流处理）。
	var register *ratelimit.WindowThrottle
	if cfg.RegisterIPLimit > 0 {
		register, err = ratelimit.NewWindowThrottle(cfg.RegisterIPLimit,
			time.Duration(cfg.RegisterIPWindowSec)*time.Second)
		if err != nil {
			return nil, fmt.Errorf("assembly: register ip rate limit: %w", err)
		}
	}
	return &ratelimit.Guard{IP: ip, Account: account, Create: create, Export: export, Register: register, Trusted: trusted}, nil
}

// buildMailTestThrottle 构造测试邮件的每管理员冷却。
// 60s 冷却 = 1/min + burst 1：burst 若大于 1，窗口开头可连发，
// 与「每管理员 60s 一封」的口径不符。独立实例，不占账号限流额度。
func buildMailTestThrottle() (*ratelimit.Throttle, error) {
	throttle, err := ratelimit.NewThrottle(ratelimit.Quota{
		PerMinute: int(time.Minute / appsettings.TestMailCooldown),
		Burst:     1,
	})
	if err != nil {
		return nil, fmt.Errorf("assembly: mail test throttle: %w", err)
	}
	return throttle, nil
}

// newHumanVerifier 按配置造人机验证端口与站点密钥。
// 私钥与两个可选的令牌绑定期望同源在这里读取：配置项漏传会让绑定
// 静默失效，故集中一处并由装配测试钉住传参。
func newHumanVerifier(cfg *config.Config) (appauth.HumanVerifier, string, error) {
	verifier, err := turnstileadapter.New(cfg.TurnstileSecret,
		cfg.TurnstileExpectedHostname, cfg.TurnstileExpectedAction)
	if err != nil {
		return nil, "", err
	}
	return verifier, cfg.TurnstileSiteKey, nil
}

// buildHandlers 装配四组业务端点与签到处理器。
// 二次口令只注入危险操作面：handler 只见 authSvc 的 Reauthenticate。
func (s *buildState) buildHandlers() {
	schoolSvc, adminSvc, authSvc := s.schoolSvc, s.adminSvc, s.authSvc
	accountSvc, userSvc, guard := s.accountSvc, s.userSvc, s.guard
	gated := s.gated
	schools := schoolhttp.NewHandler(schoolSvc, adminSvc)
	admins := adminhttp.NewHandler(adminSvc, adminSvc).WithReauth(authSvc)
	// 二次口令用例注入三个危险操作面：改角色/删用户/重置口令/恢复/新建、
	// 凭据编辑/删号/自助删号/设备刷新/恢复、学校管理员绑定/解绑。
	// 用例是 authSvc 的窄接口，handler 只见 Reauthenticate。
	accounts := accounthttp.NewHandler(accountSvc, adminSvc, guard).WithReauth(authSvc)
	users := userhttp.NewHandler(userSvc, adminSvc).WithReauth(authSvc)
	// 姓名揭示审计与凭据读取是同一个账号用例实例：揭示行由它追加。
	// verifier 用交互面 gated provider：person-name 与 verify 同过急停/出口闸。
	signing := signinghttp.NewHandler(accountSvc, adminSvc, gated).WithRevealAudit(accountSvc)
	s.schools, s.admins, s.accounts, s.users, s.signing = schools, admins, accounts, users, signing
}

// wireSigningAndLibraries 补齐签到处理器的执行面与图片/定位库处理器。
// worker 必须先装配：手动签到入口引用执行循环用例。
func (s *buildState) wireSigningAndLibraries() {
	workerSvc, accountSvc, guard := s.workerSvc, s.accountSvc, s.guard
	photoSvc, locationSvc, adminSvc := s.photoSvc, s.locationSvc, s.adminSvc
	signing := s.signing
	signing.WithManual(workerSvc)
	// 手动签到的可见面判据：user 只能签自己的账号，
	// admin 只能签绑定学校的账号（跨校回 404）。
	signing.WithAccess(accountSvc)
	// 批量签到的账号键限流：与单条端点共用同一 Guard，
	// 逐项判定，命中项回 rate_limited 不拖垮整批。
	signing.WithAccountLimiter(guard)

	s.photoLib = photoshttp.NewHandler(photoSvc, adminSvc)
	s.locLib = locationhttp.NewHandler(locationSvc, adminSvc)
}

// buildEngine 装配路由；/metrics 走 http.Handler，entry 不 import prometheus。
func (s *buildState) buildEngine() (http.Handler, error) {
	cfg, logger, clk, mx := s.cfg, s.logger, s.clk, s.mx
	issuer, authSvc, authz := s.issuer, s.authSvc, s.authz
	engine, err := router.New(router.Options{
		Sessions:        issuer,
		Auth:            authSvc,
		Authorizer:      authz,
		Clock:           clk,
		Logger:          logger,
		InsecureCookies: cfg.InsecureCookies,
		Schools:         s.schools,
		Admins:          s.admins,
		Accounts:        s.accounts,
		Users:           s.users,
		Signing:         s.signing,
		Schedule:        s.planning,
		Tasks:           s.taskLib,
		Engine:          s.engineLib,
		Photos:          s.photoLib,
		Locations:       s.locLib,
		Events:          s.eventLib,
		Calendar:        s.calendarLib,
		Notify:          s.notifyLib,
		System:          s.systemLib,
		Audit:           s.auditLib,
		RateLimit:       s.guard,
		LoginOrigin:     publicOrigin(cfg.PublicBaseURL),
		TrustedProxies:  s.trustedProxies,
		UIDir:           cfg.UIDir,
		DocsDir:         cfg.DocsDir,
		// 人机验证只随认证用例存在：allow-no-db 时没有用例，也就不能放开 CSP。
		Turnstile: s.humanOn && authSvc != nil,
		// 公开声明面：三键原样进路由；空域名表由 router.New 留 WARN。
		OfficialDomains: cfg.OfficialDomains,
		ReportContact:   cfg.ReportContact,
		ServiceFree:     cfg.ServiceFree,
		// /metrics 是运维端点，不进契约：entry 只接 http.Handler，
		// 不 import prometheus（守卫测试钉住导入面）。
		Metrics:      mx.Handler(),
		MetricsAllow: s.metricsAllow,
	})
	if err != nil {
		return nil, err
	}
	return engine, nil
}
