package router

// /metrics 的来源网段边界。
//
// # 功能
// 只允许来源在配置网段内的请求进入指标处理器，其余回 404。
//
// # 归属
// entry/http 入口层。网段表由配置在装配层解析后经 Options.MetricsAllow 注入。
//
// # 口径
// 来源判定走 ratelimit.ClientIP 与可信代理表：配了可信代理时取真实客户端 IP，
// 没配时只看直连对端、忽略 X-Forwarded-For。
// 拒绝回 404 而不是 403：不对外暴露运维端点的存在性。
// 空白名单即全部拒绝（fail-closed）。
// 部署面反代/Tunnel 片段拒绝 /metrics 是主控；本层是纵深——
// 经反代进来的请求对端是回环，应用层分不出来。

import (
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"

	ratelimit "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/ratelimit"
)

// metricsVariantPath 匹配「任意多个前导斜杠 + metrics + 任意多个尾随斜杠」
// 的路径变体（大小写按 Gin 路由口径，保持区分大小写）。
// 单斜杠 /metrics 不匹配，仍走来源白名单守卫。
var metricsVariantPath = regexp.MustCompile(`^/+metrics/+$`)

// metricsGuard 包住指标处理器，按来源网段放行或回 404。
func (s *server) metricsGuard(next http.Handler) gin.HandlerFunc {
	return func(c *gin.Context) {
		ip := ratelimit.ClientIP(c.Request.RemoteAddr,
			c.Request.Header.Values("X-Forwarded-For"), s.trustedProxyPrefixes())
		if !metricsSourceAllowed(ip, s.metricsAllow) {
			routeNotFound(c)
			return
		}
		next.ServeHTTP(c.Writer, c.Request)
	}
}

// metricsPathGuard 是只在挂了指标端点时启用的路径守卫中间件：
// 放在所有 /metrics 相关路由之前，命中尾斜杠/多斜杠/编码变体即直接 404，
// 不依赖 Gin 的 RedirectTrailingSlash，也不会进入指标处理器。
func (s *server) metricsPathGuard() gin.HandlerFunc {
	return func(c *gin.Context) {
		if metricsVariantRequest(c.Request.URL) {
			routeNotFound(c)
			c.Abort()
			return
		}
		c.Next()
	}
}

// metricsVariantRequest 判请求路径是否是 /metrics 的斜杠变体。
// net/http 通常已把 %2F/%6d 解码进 Path；这里再对 EscapedPath 解码一次，
// 兼容测试或前置层保留编码形态的入参。
func metricsVariantRequest(u *url.URL) bool {
	if u == nil {
		return false
	}
	// 快速短路：路径里既没有 metrics 子串又没有 RawPath 时，正则
	// （要求字面量 metrics）不可能命中，避免对绝大多数普通请求做
	// 两次正则匹配与一次 EscapedPath/PathUnescape。
	if !strings.Contains(u.Path, "metrics") && u.RawPath == "" {
		return false
	}
	if metricsVariantPath.MatchString(u.Path) {
		return true
	}
	if unescaped, err := url.PathUnescape(u.EscapedPath()); err == nil {
		return metricsVariantPath.MatchString(unescaped)
	}
	return false
}

// metricsVariantNotFound 是 /metrics/*rest catch-all 路由的终端处理器：
// 非正则命中的子路径（如 /metrics/foo）同样 404，不泄露端点存在性。
func (s *server) metricsVariantNotFound(c *gin.Context) {
	routeNotFound(c)
}

// metricsSourceAllowed 报告客户端 IP 是否落在允许网段内。
// 解析失败、IPv4-mapped 归一后不在表内、空表一律拒绝。
func metricsSourceAllowed(clientIP string, allow []ratelimit.Prefix) bool {
	if len(allow) == 0 {
		return false
	}
	addr, err := netip.ParseAddr(clientIP)
	if err != nil {
		return false
	}
	// ::ffff:a.b.c.d 形式先归一为 IPv4，否则 v4 网段的白名单匹配不到。
	if addr.Is4In6() {
		addr = addr.Unmap()
	}
	for _, prefix := range allow {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}
