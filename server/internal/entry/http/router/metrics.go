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

	"github.com/gin-gonic/gin"

	ratelimit "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/ratelimit"
)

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

// metricsVariantNotFound 对 /metrics 的尾斜杠/编码变体直接回 404。
// 不 301 重定向、不暴露端点存在性；正路径 /metrics 仍走 metricsGuard。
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
