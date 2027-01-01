// Package auth 声明会话与密码重置的仓储端口，并实现认证用例。
//
// # 功能
// 声明会话仓储、一次性重置令牌仓储、全局设置与其余会话撤销端口；实现登录、
// 登出、会话主体、忘记口令、重置口令、登录态改密与公开注册。
// 本包**不**写 SQL，**不**做 HTTP 编码。
//
// # 归属
// app 层用例端口与用例。行类型留在 core/auth，
// 这样 PostgreSQL 适配器无需导入本包（canonical.tsv 的 boundary.adapters）。
//
// # 复用
// SessionRepo、PasswordResetRepo、OtherSessionRevoker、RegistrationStore；
// Service、Deps、NewService、Me、RegistrationStatus、RegisterInput；
// ErrInvalidCredentials、ErrInvalidResetToken、ErrPasswordUnchanged、ResetTokenTTL；
// 类型别名 Session、NewSession、ResolvedSession、PasswordReset、NewPasswordReset。
//
// # 口径
// 解析只返回有效会话；未知、已撤销、绝对过期、空闲超时一律 not_found。
// 每用户有效会话上限取自 core/auth.MaxSessionsPerUser。
// 登录失败不区分「用户不存在」与「口令错误」。
// 邮箱归一与形状校验取自 core/user，与建号同口径。
package auth

import (
	"context"
	"time"

	coreauth "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/auth"
)

// Session 是一行 sessions 记录。
type Session = coreauth.SessionRow

// NewSession 是创建会话的输入。
type NewSession = coreauth.NewSessionRow

// ResolvedSession 是有效会话与其用户的连接结果。
type ResolvedSession = coreauth.ResolvedSession

// PasswordReset 是一行 password_resets 记录。
type PasswordReset = coreauth.PasswordReset

// NewPasswordReset 是创建重置令牌的输入。
type NewPasswordReset = coreauth.NewPasswordReset

// SessionRepo 是会话仓储端口。
//
// Resolve 只返回有效会话：未知、已撤销、绝对过期、空闲过期
// 都产出 not_found（errs.CodeNotFound）。解析成功会刷新空闲窗口。
// Create 每用户最多保留 coreauth.MaxSessionsPerUser 个有效会话，
// 超出即淘汰最旧的一个。
type SessionRepo interface {
	Create(ctx context.Context, in NewSession) (Session, error)
	Resolve(ctx context.Context, tokenHash coreauth.TokenHash, now time.Time, idle time.Duration) (ResolvedSession, error)
	Revoke(ctx context.Context, tokenHash coreauth.TokenHash, now time.Time) error
	RevokeAllForUser(ctx context.Context, userID string, now time.Time) (int64, error)
	// RevokeAllSessions 撤销全部用户的有效会话，报告变更行数。幂等。
	// 事故止损用：实现必须让调用方能把吊销与审计放进同一事务。
	RevokeAllSessions(ctx context.Context, now time.Time) (int64, error)
	DeleteExpired(ctx context.Context, before time.Time, limit int) (int64, error)
}

// PasswordResetRepo 是一次性重置令牌仓储端口。
//
// Consume 标记该行已用并返回它。
// **第二次 Consume、过期令牌、未知令牌一律 not_found**。
type PasswordResetRepo interface {
	Create(ctx context.Context, in NewPasswordReset) (PasswordReset, error)
	// Peek 读一个未使用、未过期的令牌行，不改变状态。
	// 用途：在付出口令哈希之前先判令牌是否有效。
	// 与 Consume 的单次使用判据同源：两次读之间被消费时，Consume 仍会失败。
	Peek(ctx context.Context, tokenHash coreauth.TokenHash, now time.Time) (PasswordReset, error)
	Consume(ctx context.Context, tokenHash coreauth.TokenHash, now time.Time) (PasswordReset, error)
	// RevokeUnused 把 userID 所有未使用且未过期的重置令牌置为已用。
	// 改密与管理员重置口令时调用：旧令牌在剩余 TTL 内不得再改一次口令。
	// 幂等；实现必须与口令写入、会话撤销、审计同事务运行。
	RevokeUnused(ctx context.Context, userID string, now time.Time) error
}

// OtherSessionRevoker 撤销本人其余会话的端口。
//
// RevokeOthers 保留 keep 指向的会话，撤销 userID 的其余有效会话。
// 幂等：没有其余会话时是空操作。
// 实现必须与口令写入、审计同事务运行。
type OtherSessionRevoker interface {
	RevokeOthers(ctx context.Context, userID string, keep coreauth.TokenHash, now time.Time) error
}

// RegistrationStore 是全局注册开关的端口。
//
// RegistrationEnabled 读开关；键缺失或值不是 true 都按关闭处理。
// 关闭是安全默认：读不到可识别值时不开放注册。
// SetRegistrationEnabled 写入开关并记录操作者；实现必须与审计同事务运行。
type RegistrationStore interface {
	RegistrationEnabled(ctx context.Context) (bool, error)
	SetRegistrationEnabled(ctx context.Context, enabled bool, by string) error
}
