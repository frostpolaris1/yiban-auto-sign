package router

// 认证端点的处理器。
//
// # 功能
// 登录、登出、会话主体、忘记口令、重置口令与登录态改密的 HTTP 编码。
// 本文件**不**校验口令，**不**写 SQL；用例在 app/auth。
//
// # 归属
// entry/http。中间件已解析会话并执行 CSRF 门禁；
// 处理器只做绑定、调用用例、写 cookie 与响应。
//
// # 口径
// 登录与重置的请求体绑定失败回 400 validation_failed。
// 登录失败回 401，文案与错误码由用例统一给出；冷静期内口令正确的
// 引导登录同回 401，details 由用例给出 recoverable/recover_until。
// 自助注销成功回 200＋恢复窗（recover_until），注销当下就告知
// 「7 天内可恢复」；撞号恢复由用例给出 409。
// 登出、忘记口令、重置口令与改密回 204，响应体为空。
// 改密**不**改写当前会话的 cookie：只撤销其余会话。

import (
	"context"
	"encoding/hex"
	"errors"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	appaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/audit"
	appauth "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/auth"
	coreauth "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/auth"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/errs"
	corescope "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/scope"
	coreuser "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/user"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/oapi"
	ratelimit "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/ratelimit"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/respond"
)

// AuthService 是入口需要的认证用例集合。
// 实现在 app/auth.Service；测试可注入替身。
type AuthService interface {
	Login(ctx context.Context, email, password string) (coreauth.Issued, error)
	Logout(ctx context.Context, sess coreauth.Session, token string) error
	ForgotPassword(ctx context.Context, email string) error
	ResetPassword(ctx context.Context, token, newPassword string) error
	ChangePassword(ctx context.Context, sess coreauth.Session, keepToken, currentPassword, newPassword string) error
	// DeleteSelf 注销会话用户自己的登录账号，要求 current_password；
	// 返回注销时刻（UTC），入口层据此给出恢复窗终点。
	DeleteSelf(ctx context.Context, sess coreauth.Session, currentPassword string) (time.Time, error)
	// RestoreSelf 以邮箱＋口令恢复宽限内软删的登录账号；不建立会话。
	RestoreSelf(ctx context.Context, email, password string) error
	// Registration 读公开注册状态。
	Registration(ctx context.Context) (appauth.RegistrationStatus, error)
	// Register 建普通用户并签发会话。
	Register(ctx context.Context, in appauth.RegisterInput) (coreauth.Issued, error)
	// SetRegistration 开关公开注册；master 判定在用例层。
	SetRegistration(ctx context.Context, scope corescope.Scope, actor appaudit.Actor, enabled bool) (appauth.RegistrationStatus, error)
}

// AuthLogin 校验口令并写入会话 cookie。
func (s *server) AuthLogin(c *gin.Context) {
	if s.auth == nil {
		notImplemented(c)
		return
	}
	// 登录免 CSRF；跨站表单顶号必须在这里挡住。
	// 浏览器给的 Origin 与 Sec-Fetch-Site 是唯一可信的跨站信号。
	if !s.loginOriginAllowed(c) {
		respond.Error(c.Writer, c.Request, errs.New(errs.CodeForbidden, "cross-site login is not allowed"))
		return
	}
	var req oapi.AuthLoginJSONRequestBody
	if err := c.ShouldBindJSON(&req); err != nil {
		bindError(c, err)
		return
	}
	// 账号面在付出 KDF 之前判：归一邮箱与用例同口径，大小写变体共用一个桶。
	// 登录域独立：登录失败洪水不得挤占 forgot/restore 的额度。
	if !s.accountLimitFor(c, accountDomainLogin, coreuser.NormalizeEmail(string(req.Email))) {
		return
	}
	issued, err := s.auth.Login(c.Request.Context(), string(req.Email), req.Password)
	if err != nil {
		respond.Error(c.Writer, c.Request, err)
		return
	}
	s.cookies.set(c.Writer, issued.Token)
	respond.JSON(c.Writer, http.StatusOK, sessionUserOf(issued.Session))
}

// AuthLogout 撤销当前会话并清除 cookie。
// 无会话时仍回 204：契约把登出定义为幂等。
// 带会话但不带 CSRF 的请求已在中间件被拒。
func (s *server) AuthLogout(c *gin.Context, _ oapi.AuthLogoutParams) {
	sess, ok := coreauth.FromContext(c.Request.Context())
	if !ok {
		s.cookies.clear(c.Writer)
		c.Status(http.StatusNoContent)
		return
	}
	if s.auth == nil {
		notImplemented(c)
		return
	}
	token, err := c.Cookie(s.cookies.name)
	if err != nil {
		// 已有会话却读不到令牌，说明中间件与处理器口径不一致。
		// 不在这里「当作已登出」：那会留下未撤销的会话。
		respond.Error(c.Writer, c.Request, errs.New(errs.CodeInternal, "session cookie is missing"))
		return
	}
	if err := s.auth.Logout(c.Request.Context(), sess, token); err != nil {
		respond.Error(c.Writer, c.Request, err)
		return
	}
	s.cookies.clear(c.Writer)
	c.Status(http.StatusNoContent)
}

// AuthMe 返回当前用户与 CSRF 令牌。
func (s *server) AuthMe(c *gin.Context) {
	sess, err := appauth.Me(c.Request.Context())
	if err != nil {
		respond.Error(c.Writer, c.Request, err)
		return
	}
	respond.JSON(c.Writer, http.StatusOK, sessionUserOf(sess))
}

// PasswordPolicyGet 返回会话角色对应的口令强度档位。
//
// 只读：不写库、不写审计。响应只有三个数字，**不**回英文校验文案，
// 也**不**带用户标识；界面自行本地化提示。
func (s *server) PasswordPolicyGet(c *gin.Context) {
	sess, ok := coreauth.FromContext(c.Request.Context())
	if !ok {
		// 中间件已拒绝无会话请求；这里保留同口径，避免接线变更后放行。
		respond.Error(c.Writer, c.Request, errs.New(errs.CodeUnauthorized, "authentication required"))
		return
	}
	minChars, minClasses, maxBytes := coreauth.PasswordPolicyForRole(sess.User.Role)
	respond.JSON(c.Writer, http.StatusOK, oapi.PasswordPolicy{
		MinChars:   minChars,
		MinClasses: minClasses,
		MaxBytes:   maxBytes,
	})
}

// AuthForgotPassword 创建一次性重置令牌。
// **始终回 204**，不区分邮箱是否存在。
func (s *server) AuthForgotPassword(c *gin.Context) {
	if s.auth == nil {
		notImplemented(c)
		return
	}
	var req oapi.AuthForgotPasswordJSONRequestBody
	if err := c.ShouldBindJSON(&req); err != nil {
		bindError(c, err)
		return
	}
	// 忘记口令有独立域：登录失败洪水不得锁死受害者找回口令。
	if !s.accountLimitFor(c, accountDomainForgot, coreuser.NormalizeEmail(string(req.Email))) {
		return
	}
	if err := s.auth.ForgotPassword(c.Request.Context(), string(req.Email)); err != nil {
		respond.Error(c.Writer, c.Request, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// AuthResetPassword 用一次性令牌替换口令。
func (s *server) AuthResetPassword(c *gin.Context) {
	if s.auth == nil {
		notImplemented(c)
		return
	}
	var req oapi.AuthResetPasswordJSONRequestBody
	if err := c.ShouldBindJSON(&req); err != nil {
		bindError(c, err)
		return
	}
	// 账号键取令牌摘要：原始令牌不进内存索引。
	if !s.accountLimit(c, hex.EncodeToString(coreauth.HashToken(req.Token).Bytes())) {
		return
	}
	if err := s.auth.ResetPassword(c.Request.Context(), req.Token, req.NewPassword); err != nil {
		respond.Error(c.Writer, c.Request, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// AuthChangePassword 校验旧口令并替换当前用户的口令。
// 会话与 CSRF 已由中间件校验。
// 成功回 204，**保留**当前会话的 cookie。
func (s *server) AuthChangePassword(c *gin.Context, _ oapi.AuthChangePasswordParams) {
	if s.auth == nil {
		notImplemented(c)
		return
	}
	var req oapi.AuthChangePasswordJSONRequestBody
	if err := c.ShouldBindJSON(&req); err != nil {
		bindError(c, err)
		return
	}
	sess, ok := coreauth.FromContext(c.Request.Context())
	if !ok {
		// 中间件已拒绝无会话请求；走到这里是接线错误。
		respond.Error(c.Writer, c.Request, errs.New(errs.CodeUnauthorized, "authentication required"))
		return
	}
	// 账号面按会话 userID 判：改密要付两次 KDF，先挡在门外。
	if !s.accountLimit(c, sess.User.ID) {
		return
	}
	token, err := c.Cookie(s.cookies.name)
	if err != nil {
		// 已有会话却读不到令牌，说明中间件与处理器口径不一致。
		respond.Error(c.Writer, c.Request, errs.New(errs.CodeInternal, "session cookie is missing"))
		return
	}
	if err := s.auth.ChangePassword(c.Request.Context(), sess, token,
		req.CurrentPassword, req.NewPassword); err != nil {
		respond.Error(c.Writer, c.Request, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// MeDelete 实现 POST /api/me/delete。
// 目标只来自会话；请求体只承载 current_password。
// 成功：软删登录账号与名下账号、撤销全部会话、清掉客户端 cookie，
// 并回 200＋恢复窗终点（注销时刻＋core/user.SelfRestoreGrace）。
func (s *server) MeDelete(c *gin.Context, _ oapi.MeDeleteParams) {
	if s.auth == nil {
		notImplemented(c)
		return
	}
	sess, ok := coreauth.FromContext(c.Request.Context())
	if !ok {
		// 中间件已拒绝无会话请求；走到这里是接线错误。
		respond.Error(c.Writer, c.Request, errs.New(errs.CodeUnauthorized, "authentication required"))
		return
	}
	var req oapi.MeDeleteJSONRequestBody
	if err := c.ShouldBindJSON(&req); err != nil {
		bindError(c, err)
		return
	}
	deletedAt, err := s.auth.DeleteSelf(c.Request.Context(), sess, req.CurrentPassword)
	if err != nil {
		writeRetryAfter(c, err)
		respond.Error(c.Writer, c.Request, err)
		return
	}
	s.cookies.clear(c.Writer)
	// 恢复窗终点在注销当下就给出：与冷静期登录引导的 recover_until 同锚点。
	respond.JSON(c.Writer, http.StatusOK, oapi.SelfDeleteOutcome{
		RecoverUntil: deletedAt.UTC().Add(coreuser.SelfRestoreGrace),
	})
}

// MeRestore 实现 POST /api/me/restore。
// 公开端点：恢复不建立会话，成功后调用方用同一口令登录。
// 浏览器跨站提交按登录同口径拒绝；限流在付 KDF 之前按 IP（中间件）
// 与归一邮箱（本处理器）各判一次。
func (s *server) MeRestore(c *gin.Context) {
	if s.auth == nil {
		notImplemented(c)
		return
	}
	if !s.loginOriginAllowed(c) {
		respond.Error(c.Writer, c.Request, errs.New(errs.CodeForbidden, "cross-site restore is not allowed"))
		return
	}
	var req oapi.MeRestoreJSONRequestBody
	if err := c.ShouldBindJSON(&req); err != nil {
		bindError(c, err)
		return
	}
	// 恢复有独立域：登录失败洪水不得锁死受害者恢复账号。
	if !s.accountLimitFor(c, accountDomainRestore, coreuser.NormalizeEmail(string(req.Email))) {
		return
	}
	if err := s.auth.RestoreSelf(c.Request.Context(), string(req.Email), req.Password); err != nil {
		respond.Error(c.Writer, c.Request, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// writeRetryAfter 在节流类 typed 错误上写 Retry-After 头（秒，向上取整，至少 1）。
// 二次口令节流与邮箱域注册节流共用本口径；其余错误不写。
func writeRetryAfter(c *gin.Context, err error) {
	var retryAfter time.Duration
	var reauth *appauth.ReauthThrottled
	var emailDomain *appauth.EmailDomainThrottled
	switch {
	case errors.As(err, &reauth):
		retryAfter = reauth.RetryAfter
	case errors.As(err, &emailDomain):
		retryAfter = emailDomain.RetryAfter
	default:
		return
	}
	seconds := int(math.Ceil(retryAfter.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
	c.Header("Retry-After", strconv.Itoa(seconds))
}

// AuthRegistration 返回公开注册状态。
// 公开端点：无会话也放行；读失败回 500，不伪装成「关闭」。
func (s *server) AuthRegistration(c *gin.Context) {
	if s.auth == nil {
		notImplemented(c)
		return
	}
	status, err := s.auth.Registration(c.Request.Context())
	if err != nil {
		respond.Error(c.Writer, c.Request, err)
		return
	}
	respond.JSON(c.Writer, http.StatusOK, registrationStatusOf(status))
}

// maxTurnstileTokenLength 是契约给的令牌长度上限（openapi.yaml 的
// RegisterRequest.turnstile_token.maxLength）。
// 处理器先拦，避免公开未认证调用者把 1 MiB 正文转发给验证服务。
const maxTurnstileTokenLength = 4096

// AuthRegister 创建普通用户并签发会话。
// 与登录同口径拒绝跨站浏览器提交：注册会建立会话。
func (s *server) AuthRegister(c *gin.Context) {
	if s.auth == nil {
		notImplemented(c)
		return
	}
	if !s.loginOriginAllowed(c) {
		respond.Error(c.Writer, c.Request, errs.New(errs.CodeForbidden, "cross-site registration is not allowed"))
		return
	}
	var req oapi.AuthRegisterJSONRequestBody
	if err := c.ShouldBindJSON(&req); err != nil {
		bindError(c, err)
		return
	}
	// 账号面按归一邮箱判：重复提交与变体邮箱共用一个桶。
	// 注册域独立：注册请求不得挤占登录/忘记/恢复的额度。
	if !s.accountLimitFor(c, accountDomainRegister, coreuser.NormalizeEmail(string(req.Email))) {
		return
	}
	// 人机验证令牌是可选字段；档位 off 时忽略，档位 on 时由用例层拒绝空值。
	turnstileToken := ""
	if req.TurnstileToken != nil {
		turnstileToken = strings.TrimSpace(*req.TurnstileToken)
	}
	if len(turnstileToken) > maxTurnstileTokenLength {
		respond.Error(c.Writer, c.Request, errs.New(errs.CodeHumanVerification, "turnstile token is too long"))
		return
	}
	// 客户端 IP 取自中间件写进 context 的那一份：与限流、会话摘要同源，
	// 不在处理器里重新解析 X-Forwarded-For。
	remoteIP := ""
	if meta, ok := coreauth.ClientMetaFromContext(c.Request.Context()); ok {
		remoteIP = meta.IP
	}
	issued, err := s.auth.Register(c.Request.Context(), appauth.RegisterInput{
		Email:          string(req.Email),
		Password:       req.Password,
		AgreeTerms:     req.AgreeTerms,
		AgreePrivacy:   req.AgreePrivacy,
		TermsVersion:   req.TermsVersion,
		PrivacyVersion: req.PrivacyVersion,
		TurnstileToken: turnstileToken,
		RemoteIP:       remoteIP,
	})
	if err != nil {
		// 邮箱域限流命中时补 Retry-After；其余错误不写该头。
		writeRetryAfter(c, err)
		respond.Error(c.Writer, c.Request, err)
		return
	}
	s.cookies.set(c.Writer, issued.Token)
	respond.JSON(c.Writer, http.StatusCreated, sessionUserOf(issued.Session))
}

// AuthRegistrationSet 打开或关闭公开注册。
// 会话与 CSRF 已由中间件校验；master 判定在用例层。
func (s *server) AuthRegistrationSet(c *gin.Context, _ oapi.AuthRegistrationSetParams) {
	if s.auth == nil || s.authorizer == nil {
		notImplemented(c)
		return
	}
	sess, ok := coreauth.FromContext(c.Request.Context())
	if !ok {
		respond.Error(c.Writer, c.Request, errs.New(errs.CodeUnauthorized, "authentication required"))
		return
	}
	scope, actor, err := s.authorizer.Authorize(c.Request.Context(), sess.User)
	if err != nil {
		respond.Error(c.Writer, c.Request, err)
		return
	}
	// enabled 是必填布尔：缺字段与 null 都回 400。
	// 生成结构体的 bool 零值会把畸形请求读成「关闭注册」，不能静默接受。
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		bindError(c, err)
		return
	}
	if req.Enabled == nil {
		respond.Error(c.Writer, c.Request, errs.New(errs.CodeValidation, "enabled is required"))
		return
	}
	status, err := s.auth.SetRegistration(c.Request.Context(), scope, actor, *req.Enabled)
	if err != nil {
		respond.Error(c.Writer, c.Request, err)
		return
	}
	respond.JSON(c.Writer, http.StatusOK, registrationStatusOf(status))
}

// registrationStatusOf 把用例结果转成契约类型。
func registrationStatusOf(status appauth.RegistrationStatus) oapi.RegistrationStatus {
	return oapi.RegistrationStatus{
		Enabled:           status.Enabled,
		TermsVersion:      status.TermsVersion,
		PrivacyVersion:    status.PrivacyVersion,
		TurnstileSiteKey:  status.TurnstileSiteKey,
		TurnstileEnforced: status.TurnstileEnforced,
	}
}

// sessionUserOf 把会话主体转成契约类型。
// **不输出会话令牌**，只输出 CSRF 令牌。
func sessionUserOf(sess coreauth.Session) oapi.SessionUser {
	return oapi.SessionUser{
		Id:                 sess.User.ID,
		Email:              openapiEmail(sess.User.Email),
		Role:               oapi.UserRole(sess.User.Role),
		Status:             oapi.UserStatus(sess.User.Status),
		MustChangePassword: sess.User.MustChangePassword,
		CsrfToken:          sess.CSRFToken,
	}
}

// loginOriginAllowed 判定登录请求的页面来源。
//
// 规则：
//   - Sec-Fetch-Site 是 cross-site/same-site：拒绝；
//   - 是 same-origin/none：放行（浏览器自证；反向代理可改写 Host）；
//   - 头缺失且无 Origin：放行（非浏览器客户端）；
//   - 头缺失且有 Origin：必须等于允许基址或请求自身的 scheme://Host；
//   - Origin 为字面量 null 或解析失败：拒绝。
//
// 允许基址来自 YIBAN_PUBLIC_BASE_URL；为空时只做同源判定。
// scheme 在可信代理后取 X-Forwarded-Proto，TLS 在容器外终结时仍判对。
func (s *server) loginOriginAllowed(c *gin.Context) bool {
	switch c.GetHeader("Sec-Fetch-Site") {
	case "cross-site", "same-site":
		return false
	case "same-origin", "none":
		return true
	}
	origin := strings.TrimSpace(c.GetHeader("Origin"))
	if origin == "" {
		return true
	}
	if origin == "null" {
		return false
	}
	if s.loginOrigin != "" && sameOrigin(origin, s.loginOrigin) {
		return true
	}
	return sameOrigin(origin, s.requestScheme(c)+"://"+c.Request.Host)
}

// requestScheme 返回浏览器感知的请求 scheme。
// 只有可信对端的 X-Forwarded-Proto 才采信；否则按连接是否 TLS。
func (s *server) requestScheme(c *gin.Context) string {
	if c.Request.TLS != nil {
		return "https"
	}
	if ratelimit.IsTrustedPeer(c.Request.RemoteAddr, s.trustedProxyPrefixes()) {
		raw := c.GetHeader("X-Forwarded-Proto")
		if i := strings.IndexByte(raw, ','); i >= 0 {
			raw = raw[:i]
		}
		switch scheme := strings.ToLower(strings.TrimSpace(raw)); scheme {
		case "http", "https":
			return scheme
		}
	}
	return "http"
}

// sameOrigin 比较两个 URL 的 scheme 与 host（host 含端口）。
// 解析失败或任一侧无 host 都判不同源。
func sameOrigin(a, b string) bool {
	ua, err := url.Parse(a)
	if err != nil {
		return false
	}
	ub, err := url.Parse(b)
	if err != nil {
		return false
	}
	if ua.Host == "" || ub.Host == "" {
		return false
	}
	return strings.EqualFold(ua.Scheme, ub.Scheme) && strings.EqualFold(ua.Host, ub.Host)
}
