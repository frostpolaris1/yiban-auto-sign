package assembly

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/config"
	turnstileadapter "github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/turnstile"
	appauth "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/auth"
	appsettings "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/settings"
	ratelimit "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/ratelimit"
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
	return &ratelimit.Guard{IP: ip, Account: account, Trusted: trusted}, nil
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
