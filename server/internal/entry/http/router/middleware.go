package router

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/auth"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/errs"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/logfield"
	ratelimit "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/ratelimit"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/respond"
)

const contextRequestID = "request_id"

// maxRequestBodyBytes 是单请求体的上界：1 MiB。
// 登录、忘记与重置是公开 POST；无上界时绑定会把整个请求体读进内存。
// 合法认证请求体远小于 1 MiB，故正常调用不受影响。
const maxRequestBodyBytes int64 = 1 << 20

// maxPhotoUploadBytes 是图片上传的上界：10 MiB 原图加 multipart 头。
// 只在 POST /api/me/photos 生效；其余路径仍是 1 MiB。
const maxPhotoUploadBytes int64 = 10<<20 + 1<<20

// requestBodyLimit 按路径返回请求体上界。
// 端口与路径的比较用请求行原值，不解析、不重写。
func requestBodyLimit(c *gin.Context) int64 {
	if c.Request.Method == http.MethodPost && c.Request.URL.Path == "/api/me/photos" {
		return maxPhotoUploadBytes
	}
	return maxRequestBodyBytes
}

// publicPaths 永不要求会话。其余 /api 路径一律要求。
// 文档页与爬虫协议也在表内：它们是注册在引擎上的路由，FullPath 非空，
// 不登记就会被鉴权中间件拦成 401。
var publicPaths = map[string]struct{}{
	"/healthz":                  {},
	"/api/auth/login":           {},
	"/api/auth/logout":          {},
	"/api/auth/register":        {},
	"/api/auth/registration":    {},
	"/api/auth/forgot-password": {},
	"/api/auth/reset-password":  {},
	"/api/me/restore":           {},
	"/api/changelog":            {},
	"/terms":                    {},
	"/privacy":                  {},
	"/robots.txt":               {},
	// /metrics 是运维抓取端点（同机 cron），不要求会话：
	// 来源网段白名单在处理器前判定（网段外回 404）；
	// 反代/Tunnel 片段拒绝是主控，见 deploy/README 运维节。
	"/metrics": {},
	// /metrics/*rest 是尾斜杠/多斜杠/编码变体的 catch-all 404 路由：
	// 登记公开只是为了让鉴权中间件不先回 401，最终响应仍是 404 且不泄露端点。
	"/metrics/*rest": {},
	"/site-meta":     {},
}

// csrfExemptPaths 要么建立会话，要么不携带会话权限。
// **logout 不豁免**：它销毁会话，需要令牌。
var csrfExemptPaths = map[string]struct{}{
	"/healthz":                  {},
	"/api/auth/login":           {},
	"/api/auth/register":        {},
	"/api/auth/forgot-password": {},
	"/api/auth/reset-password":  {},
	// 恢复是公开端点，且不建立会话；跨站提交由 loginOriginAllowed 拒绝，
	// 与登录同等级。
	"/api/me/restore": {},
}

var fallbackRequestID atomic.Uint64

// requestID 每次都造新 id。
// **客户端自带值不复用**：审计层记录 trace id，
// 攻击者可控的请求头不得决定写进审计的内容。
func requestID() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := newRequestID()
		c.Request.Header.Set(respond.RequestIDHeader, id)
		c.Header(respond.RequestIDHeader, id)
		c.Set(contextRequestID, id)
		c.Next()
	}
}

func newRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "req-" + strconv.FormatUint(fallbackRequestID.Add(1), 10)
	}
	return hex.EncodeToString(b[:])
}

// listRequestHeaders 列出 RFC 9110 定义为列表值的请求头。
// 生成绑定要求每个头恰好一行；多行被它判成 400。
// RFC 9110 §5.3 允许接收方把同名字段行按逗号合并为一值，语义不变。
// 新增列表头必须登记到本表；非列表头（X-CSRF-Token、Last-Event-ID）
// 多行仍是畸形请求，保持生成绑定的 400。
var listRequestHeaders = []string{"If-None-Match"}

// mergeListHeaders 把多行列表头合并成一行。
// 它必须排在生成处理器之前：绑定直接读 c.Request.Header。
func mergeListHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		header := c.Request.Header
		for _, name := range listRequestHeaders {
			values := header.Values(name)
			if len(values) < 2 {
				continue
			}
			header.Set(name, strings.Join(values, ", "))
		}
		c.Next()
	}
}

// bodyLimit 把请求体包成有界读取器。它排在 requestID 之后、其余中间件之前。
// 超界读取在处理器绑定时暴露；bindError 把它转成 413。
// 本中间件**不**自己读请求体：读走即无法再次绑定。
func bodyLimit(limitFor func(*gin.Context) int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Body != nil {
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limitFor(c))
		}
		c.Next()
	}
}

// bindError 是 respond.BindError 的 Gin 适配。
// 口径只在 respond 实现一份：认证与三个业务域共用。
func bindError(c *gin.Context, err error) {
	respond.BindError(c.Writer, c.Request, err)
}

// recoverPanic 把 panic 转成 500 信封。
// panic 值不记日志，因为它可能携带请求数据。
func recoverPanic(logger *slog.Logger) gin.HandlerFunc {
	return gin.CustomRecovery(func(c *gin.Context, _ any) {
		logger.Error("panic recovered",
			logfield.KeyPath, c.Request.URL.Path,
			logfield.KeyRequestID, c.GetString(contextRequestID),
		)
		respond.Error(c.Writer, c.Request, errs.New(errs.CodeInternal, "internal error"))
		c.Abort()
	})
}

// accessLog 记录方法、路径、状态与耗时。
// 它**从不**记录查询串、请求体或请求头的值。
// 它排在 panic 恢复之前，故 panic 的请求仍产出一行日志。
func accessLog(logger *slog.Logger, clk clock.Clock) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := clk.Now()
		c.Next()
		attrs := []any{
			logfield.KeyMethod, c.Request.Method,
			logfield.KeyPath, c.Request.URL.Path,
			logfield.KeyStatus, c.Writer.Status(),
			logfield.KeyBytes, c.Writer.Size(),
			logfield.KeyDurationMS, clk.Now().Sub(start).Milliseconds(),
			logfield.KeyRequestID, c.GetString(contextRequestID),
		}
		if sess, ok := auth.FromContext(c.Request.Context()); ok {
			attrs = append(attrs, logfield.KeyUserID, sess.User.ID)
		}
		logger.Info("http request", attrs...)
	}
}

// contentSecurityPolicy 是全站基线 CSP。
//
// script-src 基线只有 'self'：UI 的主题引导已外置为 /theme-boot.js，
// 内联脚本会被浏览器拦掉（router 包的守卫测试钉住 index.html 无内联块）。
// 开人机验证时额外放行 Cloudflare 的脚本、iframe 与上报来源（turnstileOrigin），
// 站点自己的脚本仍然只有 'self'；关着时策略与旧基线逐字相同。
// style-src 保留 'unsafe-inline'：React 组件的 style 属性是行内样式，
// 不属于脚本注入面。
// img-src 保留 data:：样式表里的下拉箭头是 data:image/svg+xml；
// 照片字节走同源 /api/me/photos/{id}，不需要额外来源。
// HSTS 不在进程内下发：TLS 由反向代理终结，HSTS 由代理统一下发
// （见 deploy/README.md §5）。

// turnstileOrigin 是 Cloudflare Turnstile 的脚本、iframe 与上报来源。
// 只在启用人机验证时写进 CSP。
const turnstileOrigin = "https://challenges.cloudflare.com"

// contentSecurityPolicy 按开关决定要不要给人机验证控件开口子。
// 关着的时候与旧基线逐字相同（守卫测试钉住）。
func contentSecurityPolicy(turnstile bool) string {
	script := "script-src 'self'; "
	extra := ""
	if turnstile {
		script = "script-src 'self' " + turnstileOrigin + "; "
		// 控件是跨源 iframe，令牌与挑战结果也回到 Cloudflare，故两者都要放行。
		extra = "connect-src 'self' " + turnstileOrigin + "; frame-src " + turnstileOrigin + "; "
	}
	return "default-src 'self'; " +
		script +
		"style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data:; " +
		extra +
		"frame-ancestors 'none'; " +
		"object-src 'none'; " +
		"base-uri 'none'"
}

// securityHeaders 设置不随响应变化的头。
func securityHeaders(turnstile bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		h := c.Writer.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", contentSecurityPolicy(turnstile))
		// /api 与 /api/* 同一口径：未知 API 的 404 也不得被缓存。
		if c.Request.URL.Path == "/api" || strings.HasPrefix(c.Request.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
		}
		c.Next()
	}
}

// rateLimitedPaths 是按客户端 IP 限流的端点。
// 模式取 Gin 注册形状（:id），不是契约的 {id}。
var rateLimitedPaths = map[string]struct{}{
	"/api/auth/login":                  {},
	"/api/auth/forgot-password":        {},
	"/api/auth/reset-password":         {},
	"/api/auth/change-password":        {},
	"/api/me/restore":                  {},
	"/api/accounts/detect":             {},
	"/api/accounts/:id/verify":         {},
	"/api/accounts/:id/person-name":    {},
	"/api/accounts/:id/sign":           {},
	"/api/accounts/batch/sign":         {},
	"/api/accounts/:id/device-refresh": {},
}

// exportLimitedPaths 是导出端点，仅 GET 走独立的每 IP 桶。
// 导出是高成本读放大（最多 10000 行、最坏 ~41MB 序列化），
// 阈值（缺省 6/分钟）比通用桶紧，且不与登录/签到互相占额度。
var exportLimitedPaths = map[string]struct{}{
	"/api/admin/audit/export": {},
	"/api/admin/tasks/export": {},
}

// registerLimitedPaths 是公开注册端点，仅 POST 走独立的滑动窗口每 IP 桶。
// 与通用桶分开：单一来源刷注册打不满登录/签到额度，反之亦然；
// 缺省 5 次/10 分钟（沿用旧栈生产实测值）专防匿名批量占域。
var registerLimitedPaths = map[string]struct{}{
	"/api/auth/register": {},
}

// createLimitedPaths 是建号面端点，仅 POST 走独立的每 IP 桶。
// 与通用桶分开：批量建号打不满登录/签到额度，反之亦然；
// 阈值（缺省 10/分钟）比通用 60/分钟紧，专防注册脚本刷号。
// 同路径的 GET 是列表读面，不受建号闸影响。
var createLimitedPaths = map[string]struct{}{
	"/api/accounts": {},
}

// trustedProxyPrefixes 返回判定客户端 IP 与转发头用的可信代理表。
// Options.TrustedProxies 优先；限流开关关闭时仍能判登录来源。
func (s *server) trustedProxyPrefixes() []ratelimit.Prefix {
	if len(s.trustedProxies) > 0 {
		return s.trustedProxies
	}
	if s.rateLimit != nil {
		return s.rateLimit.Trusted
	}
	return nil
}

// clientMeta 把客户端 IP 与 User-Agent 放进请求 context。
// 会话签发只记录两者的 HMAC 摘要；本中间件不做任何判定。
func (s *server) clientMeta() gin.HandlerFunc {
	return func(c *gin.Context) {
		ip := ratelimit.ClientIP(c.Request.RemoteAddr,
			c.Request.Header.Values("X-Forwarded-For"), s.trustedProxyPrefixes())
		c.Request = c.Request.WithContext(auth.WithClientMeta(c.Request.Context(), auth.ClientMeta{
			IP:        ip,
			UserAgent: c.Request.UserAgent(),
		}))
		c.Next()
	}
}

// ipGateFor 返回该请求应使用的每 IP 判定，nil 表示不限流。
// 建号面与公开注册面命中各自独立桶——只认 POST：GET /api/accounts 与
// 建号同路径，若不按方法分发，正常列账号也会被 10/分钟掐断。
// 导出端点只认 GET，命中独立导出桶。
// 其余受限路径命中通用桶（表内路径在路由注册面上只有 POST 方法）。
func (s *server) ipGateFor(method, path string) func(string, []string) (bool, time.Duration) {
	if method == http.MethodGet {
		if _, ok := exportLimitedPaths[path]; ok {
			return s.rateLimit.AllowExportIP
		}
	}
	if method == http.MethodPost {
		if _, ok := createLimitedPaths[path]; ok {
			return s.rateLimit.AllowCreateIP
		}
		if _, ok := registerLimitedPaths[path]; ok {
			return s.rateLimit.AllowRegisterIP
		}
	}
	if _, ok := rateLimitedPaths[path]; ok {
		return s.rateLimit.AllowIP
	}
	return nil
}

// rateLimitInbound 在解析会话之前按客户端 IP 限流。
// 未认证洪水不得先付一次会话查询或一次请求体绑定。
func (s *server) rateLimitInbound() gin.HandlerFunc {
	return func(c *gin.Context) {
		allow := s.ipGateFor(c.Request.Method, c.FullPath())
		if allow == nil {
			c.Next()
			return
		}
		if ok, wait := allow(c.Request.RemoteAddr,
			c.Request.Header.Values("X-Forwarded-For")); !ok {
			tooManyRequests(c, wait)
			c.Abort()
			return
		}
		c.Next()
	}
}

// tooManyRequests 写 429 与 Retry-After。
// Retry-After 取秒并向上取整：0 秒会被客户端读成"立即可重试"。
func tooManyRequests(c *gin.Context, wait time.Duration) {
	seconds := int(math.Ceil(wait.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
	c.Header("Retry-After", strconv.Itoa(seconds))
	respond.Error(c.Writer, c.Request, errs.New(errs.CodeRateLimited, "too many requests"))
}

// 账号限流域。同一邮箱在登录、忘记口令、恢复与注册之间**不共用桶**：
// 攻击者用登录错误洪水不得锁死受害者的 forgot/restore。
// 域前缀同时隔开注册的任意邮箱键与默认域的十六进制/UUID 键。
const (
	accountDomainLogin    = "auth.login"
	accountDomainForgot   = "auth.forgot"
	accountDomainRestore  = "auth.restore"
	accountDomainRegister = "auth.register"
)

// accountLimit 在付出 KDF 之前按默认账号域判限流。
// 键由调用方给出：重置用令牌摘要，改密用会话 userID，
// 校验与签到用账号 id。默认域键不含冒号，与四个邮箱域互不碰撞。
func (s *server) accountLimit(c *gin.Context, key string) bool {
	return s.accountLimitFor(c, "", key)
}

// accountLimitFor 在指定域内按账号键判限流。
// 键先经 NormalizeAccountKey 归一：UUID 与邮箱大小写不敏感，
// 不归一就能用大小写变体把同一个账号拆成多个桶。
// 域前缀的唯一来源是 AllowAccountIn：本函数只传裸键，
// 不在这里拼 "<domain>:<key>"，否则会落成双前缀桶。
func (s *server) accountLimitFor(c *gin.Context, domain, key string) bool {
	key = ratelimit.NormalizeAccountKey(key)
	if ok, wait := s.rateLimit.AllowAccountIn(domain, key); !ok {
		tooManyRequests(c, wait)
		return false
	}
	return true
}

// requireCSRF 拒绝「带会话但不带匹配 X-CSRF-Token 头」的改状态请求。
// 令牌由会话令牌派生，**不存储任何值**。
// 登录、重置密码与健康检查豁免：它们要么建立会话，要么不带会话权限。
func (s *server) requireCSRF() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !unsafeMethod(c.Request.Method) {
			c.Next()
			return
		}
		route := c.FullPath()
		if route == "" {
			c.Next()
			return
		}
		if _, exempt := csrfExemptPaths[route]; exempt {
			c.Next()
			return
		}
		sess, ok := auth.FromContext(c.Request.Context())
		if !ok {
			c.Next()
			return
		}
		got := c.GetHeader("X-CSRF-Token")
		want := sess.CSRFToken
		if got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
			respond.Error(c.Writer, c.Request, errs.New(errs.CodeForbidden, "missing or invalid CSRF token"))
			c.Abort()
			return
		}
		c.Next()
	}
}

func unsafeMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

// mustChangePasswordAllowed 报告强制改密会话能否访问当前路由。
//
// # 威胁模型
// 只把 must_change_password 写进会话、由 UI 自己引导改密，不构成强制：
// 绕过 UI 直接调 API 的客户端仍拥有全部权限。门必须在 authenticate()
// 解析出会话之后、进入处理器之前拒绝，且必须挡下注销账号——
// 否则先删号、再在恢复窗内恢复，就能绕开改密。
//
// # 放行面
// publicPaths 全部优先放行：登出与恢复必须可用，否则用户被永久卡死。
// 唯一例外是 /api/auth/registration：只放行 GET，PUT 是 master-only
// 的写接口，必须继续挡。
// 另加三条精确路由：
//   - GET /api/auth/me：UI 读强制改密标志与 CSRF 令牌；
//   - GET /api/auth/password-policy：改密对话框唯一的规则来源。
//     它只回 min_chars/min_classes/max_bytes 三个数字、需会话、只读、
//     无状态副作用。不给 policy，UI 就禁用保存，用户无法构造合规新密码，
//     强制改密会变成死锁——这是对「只放行 me 与 change-password」的
//     最小必要扩展；
//   - POST /api/auth/change-password：唯一真正改密的出口。
//
// 判断只看 Gin 注册形状 c.FullPath()：前缀匹配会让 /api/auth/me/xxx
// 之类漏过；方法与路径必须同时匹配。
func mustChangePasswordAllowed(c *gin.Context) bool {
	route := c.FullPath()
	// 公开注册状态是 GET；同名 PUT 是 master-only 的写接口，
	// 不能随 publicPaths 整表漏过，否则强制改密的 master 仍能改设置。
	if route == "/api/auth/registration" {
		return c.Request.Method == http.MethodGet
	}
	if _, public := publicPaths[route]; public {
		return true
	}
	switch route {
	case "/api/auth/me", "/api/auth/password-policy":
		return c.Request.Method == http.MethodGet
	case "/api/auth/change-password":
		return c.Request.Method == http.MethodPost
	}
	return false
}

// authenticate 解析会话 cookie。
// 未知路由落到 NoRoute（404）；公开路由无会话也放行。
// **数据库故障不是未登录**：只有 ErrNoSession 走 401 与公开路径。
// 解析出的会话若带 must_change_password，除 publicPaths、精确
// GET /api/auth/me、精确 GET /api/auth/password-policy 与精确
// POST /api/auth/change-password 外一律 403。
func (s *server) authenticate() gin.HandlerFunc {
	return func(c *gin.Context) {
		route := c.FullPath()
		if route == "" {
			// NoRoute 不吐数据：未注册路径交给 NoRoute 回 404 信封，
			// 这里既不解析会话，也不套强制改密门。
			c.Next()
			return
		}
		if token, err := c.Cookie(s.cookies.name); err == nil {
			sess, rerr := s.sessions.Resolve(c.Request.Context(), token)
			if rerr == nil {
				c.Request = c.Request.WithContext(auth.WithSession(c.Request.Context(), sess))
				// 强制改密的硬门：标志只写进会话、等 UI 自觉改密，等于没有强制。
				// 门在处理器之前，注销账号与全部业务 API 一并挡下；只有改密必需的 me、password-policy 与 change-password 放行。
				// 403 用既有 forbidden 码；文案用中文——UI 的错误信封只保留含中文的 message，英文会被替换成通用「权限不足」，用户就看不出该去改密。不回显口令或会话令牌。
				if sess.User.MustChangePassword && !mustChangePasswordAllowed(c) {
					respond.Error(c.Writer, c.Request, errs.New(errs.CodeForbidden, "请先修改密码后再操作"))
					c.Abort()
					return
				}
				c.Next()
				return
			}
			if !errors.Is(rerr, auth.ErrNoSession) {
				// 存储故障不得表现成「全体用户被登出」。
				// 也不得放行到公开路径：带着坏会话的请求失败关闭。
				respond.Error(c.Writer, c.Request, errs.New(errs.CodeInternal, "session lookup failed"))
				c.Abort()
				return
			}
		}
		if _, ok := publicPaths[route]; ok {
			c.Next()
			return
		}
		respond.Error(c.Writer, c.Request, errs.New(errs.CodeUnauthorized, "authentication required"))
		c.Abort()
	}
}
