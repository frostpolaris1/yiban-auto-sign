package pg

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	coreauth "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/auth"
	coreerrs "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/errs"
	coreuser "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/user"
)

// UserRepo 是 PostgreSQL 用户仓储。
type UserRepo struct {
	db *DB
}

// NewUserRepo 构造用户仓储。
func NewUserRepo(db *DB) *UserRepo { return &UserRepo{db: db} }

const userColumns = `id::text, email, password_hash, role::text, status::text,
	must_change_password, password_changed_at, last_login_at, created_at,
	updated_at, deleted_at, coalesce(deleted_by::text, ''), mail_notify`

// userPageColumns 是列表 page CTE 的行字段，不含账号计数。
// 先只按 users 的过滤/键集/排序/LIMIT 裁出本页，再对页内行聚合账号。
const userPageColumns = `u.id, u.email, u.password_hash, u.role, u.status,
	u.must_change_password, u.password_changed_at, u.last_login_at, u.created_at,
	u.updated_at, u.deleted_at, u.deleted_by, u.mail_notify`

// userListColumns 是列表专用列清单：行字段 + 名下账号计数。
// 计数来自页内 LEFT JOIN LATERAL 聚合，未持账号的用户得到 0。
const userListColumns = `u.id::text, u.email, u.password_hash, u.role::text, u.status::text,
	u.must_change_password, u.password_changed_at, u.last_login_at, u.created_at,
	u.updated_at, u.deleted_at, coalesce(u.deleted_by::text, ''), u.mail_notify,
	coalesce(c.account_count, 0), coalesce(c.pending_count, 0), coalesce(c.review_count, 0)`

// userAccountAggregate 是页内每行（或 Counts 里每个用户）的账号聚合。
// 口径：account 全部、pending 只 pending、review 含 pending 与 rejected；
// 只数未软删账号。相关子查询按 (owner_user_id) 走 idx_accounts_owner，
// 不再对 accounts 全表 GROUP BY。
const userAccountAggregate = `LEFT JOIN LATERAL (
		SELECT count(*)::int AS account_count,
		       count(*) FILTER (WHERE a.status = 'pending')::int AS pending_count,
		       count(*) FILTER (WHERE a.status IN ('pending', 'rejected'))::int AS review_count
		  FROM accounts a
		 WHERE a.owner_user_id = u.id AND a.deleted_at IS NULL
	) c ON TRUE`

// accountReviewExists / accountLiveExists 是分组过滤的相关存在性谓词。
// 分组在裁页前求值，聚合列尚不存在，只能引用 users 与相关 EXISTS。
// pending 组 = 存在 status IN ('pending','rejected') 的未软删账号；
// normal 组 = 无待审账号且存在任一未软删账号；vacant 组 = 不存在未软删账号。
const (
	accountReviewExists = `EXISTS (SELECT 1 FROM accounts a WHERE a.owner_user_id = u.id AND a.deleted_at IS NULL AND a.status IN ('pending', 'rejected'))`
	accountLiveExists   = `EXISTS (SELECT 1 FROM accounts a WHERE a.owner_user_id = u.id AND a.deleted_at IS NULL)`
)

// userCountsQuery 是四个分组计数的唯一口径。
// 单次扫描 users：未软删用户按名下账号聚合分三组，Deleted 只数软删用户。
const userCountsQuery = `SELECT
		count(*) FILTER (WHERE u.deleted_at IS NULL AND c.review_count > 0)::int,
		count(*) FILTER (WHERE u.deleted_at IS NULL AND c.review_count = 0 AND c.account_count > 0)::int,
		count(*) FILTER (WHERE u.deleted_at IS NULL AND c.account_count = 0)::int,
		count(*) FILTER (WHERE u.deleted_at IS NOT NULL)::int
	  FROM users u
	  ` + userAccountAggregate

// Create 在活跃用户数低于 limit 时插入用户。
// limit=0 是「不限」哨兵：计数判据整体跳过（不是数到 0 就全拒）；
// 负数不是合法上限，直接拒绝。
//
// **必须在事务内运行**。它按序取 UserCapacityLock、统计活跃行、插入，
// 三者同属一个事务且处于 READ COMMITTED。
// 绕过本函数直接 INSERT 不受该锁保护。
func (r *UserRepo) Create(ctx context.Context, in coreuser.New, limit int) (coreuser.Record, error) {
	if !r.db.hasTx(ctx) {
		return coreuser.Record{}, ErrNoTransaction
	}
	if limit < 0 {
		return coreuser.Record{}, validationError("limit must not be negative")
	}
	// 归一口径的唯一实现在 core/user；适配器只调用，不自己再写一遍。
	email := coreuser.NormalizeEmail(in.Email)
	if email == "" {
		return coreuser.Record{}, validationError("email is required")
	}
	if in.PasswordHash == "" {
		return coreuser.Record{}, validationError("password hash is required")
	}
	role := in.Role
	if role == "" {
		role = coreauth.RoleUser
	}
	if !role.Valid() {
		return coreuser.Record{}, validationError("unknown role")
	}
	id := in.ID
	if id == "" {
		var err error
		id, err = newID()
		if err != nil {
			return coreuser.Record{}, err
		}
	}

	q := r.db.q(ctx)
	if _, err := q.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", UserCapacityLock); err != nil {
		return coreuser.Record{}, mapError(err)
	}
	// 协议列（迁移 00035）：注册用例传入版本与同意时刻；
	// 其余建号路径传零值，落库即 0/0/NULL＝未接受。
	row := q.QueryRow(ctx, `
		WITH live AS (SELECT count(*) AS n FROM users WHERE deleted_at IS NULL)
		INSERT INTO users (id, email, password_hash, role, must_change_password,
			terms_version, privacy_version, terms_accepted_at)
		SELECT $1::uuid, $2, $3, $4::user_role, $5, $6::smallint, $7::smallint, $8::timestamptz
		  FROM live
		 WHERE ($9 = 0 OR live.n < $9)
		RETURNING `+userColumns,
		id, email, in.PasswordHash, string(role), in.MustChangePassword,
		in.TermsVersion, in.PrivacyVersion, in.TermsAcceptedAt, limit)
	record, err := scanUser(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return coreuser.Record{}, capacityError()
	}
	return record, mapError(err)
}

// GetByID 返回一个未删除用户。
func (r *UserRepo) GetByID(ctx context.Context, id string) (coreuser.Record, error) {
	row := r.db.q(ctx).QueryRow(ctx,
		`SELECT `+userColumns+` FROM users WHERE id = $1::uuid AND deleted_at IS NULL`, id)
	return recordOrNotFound(scanUser(row))
}

// GetByEmail 按登录名返回未删除用户。
// 入参与 Create 做同样的归一（小写、去空白）。
func (r *UserRepo) GetByEmail(ctx context.Context, email string) (coreuser.Record, error) {
	row := r.db.q(ctx).QueryRow(ctx,
		`SELECT `+userColumns+` FROM users WHERE email = $1 AND deleted_at IS NULL`,
		coreuser.NormalizeEmail(email))
	return recordOrNotFound(scanUser(row))
}

// FindDeletedByEmail 返回该邮箱最近一条软删用户行。
// 不加锁、不要求事务：恢复入口先读哈希做宽限判断，付 KDF 之前不持行锁。
// 同邮箱可能同时有活跃行；调用方把活跃行占用与不存在同判统一失败。
func (r *UserRepo) FindDeletedByEmail(ctx context.Context, email string) (coreuser.Record, error) {
	row := r.db.q(ctx).QueryRow(ctx, `
		SELECT `+userColumns+`
		  FROM users
		 WHERE email = $1 AND deleted_at IS NOT NULL
		 ORDER BY deleted_at DESC, id DESC
		 LIMIT 1`,
		coreuser.NormalizeEmail(email))
	return recordOrNotFound(scanUser(row))
}

// LockEmail 取邮箱维度的 advisory lock，**必须在事务内运行**。
// 同邮箱的自助注销与公开注册共用这把锁：注销先提交，注册后看到
// 软删行并回 409；注册先提交，注销随后执行也不会产生第二条活跃行。
func (r *UserRepo) LockEmail(ctx context.Context, email string) error {
	if !r.db.hasTx(ctx) {
		return ErrNoTransaction
	}
	_, err := r.db.q(ctx).Exec(ctx,
		`SELECT pg_advisory_xact_lock($1, hashtext($2))`,
		UserEmailLock, coreuser.NormalizeEmail(email))
	return mapError(err)
}

// HasSelfDeletedEmailWithin 报告该邮箱是否存在宽限内的**本人**软删行。
// **必须在事务内运行**，且调用方先 LockEmail 再调用本方法。
// EXISTS 扫全部同邮箱软删行：最近一条可能是管理员删除，不能只看它。
func (r *UserRepo) HasSelfDeletedEmailWithin(ctx context.Context, email string, notBefore time.Time) (bool, error) {
	if !r.db.hasTx(ctx) {
		return false, ErrNoTransaction
	}
	var blocked bool
	err := r.db.q(ctx).QueryRow(ctx, `
		SELECT EXISTS (
		  SELECT 1 FROM users
		   WHERE email = $1
		     AND deleted_at IS NOT NULL
		     AND deleted_at >= $2
		     AND deleted_by = id
		)`,
		coreuser.NormalizeEmail(email), notBefore).Scan(&blocked)
	if err != nil {
		return false, mapError(err)
	}
	return blocked, nil
}

// List 按可选角色、状态与邮箱前缀列用户，并用游标分页。
// 过滤条件是**与**关系；空串表示不过滤。
// includeDeleted 缺省滤掉软删行；置真时软删行也入选。
//
// 前缀按已归一（小写去空白）的邮箱比较，LIKE 的通配符被转义：
// 邮箱里的 %、_ 与 \ 是合法字符，不得当成通配或转义符。
// 归一后为空但入参非空时恒假，**不得**退化成「不过滤」。
func (r *UserRepo) List(ctx context.Context, role coreauth.Role, status coreauth.Status, query string, group coreuser.Group, cursor string, limit int, includeDeleted bool) ([]coreuser.Record, string, error) {
	if limit < 1 || limit > 200 {
		return nil, "", validationError("limit must be between 1 and 200")
	}
	sqlText, args, err := userListQuery(role, status, query, group, cursor, limit, includeDeleted)
	if err != nil {
		return nil, "", err
	}

	rows, err := r.db.q(ctx).Query(ctx, sqlText, args...)
	if err != nil {
		return nil, "", mapError(err)
	}
	defer rows.Close()

	items := make([]coreuser.Record, 0, limit)
	for rows.Next() {
		record, err := scanUserList(rows)
		if err != nil {
			return nil, "", mapError(err)
		}
		items = append(items, record)
	}
	if err := rows.Err(); err != nil {
		return nil, "", mapError(err)
	}
	more := len(items) > limit
	if more {
		items = items[:limit]
	}
	next := nextCursor(items, more, func(rec coreuser.Record) (time.Time, string) {
		return rec.CreatedAt, rec.ID
	})
	return items, next, nil
}

// userListQuery 构造 List 的 SQL 与参数。**不执行**查询。
//
// 抽出本函数是为了让 SQL 形状可以被无数据库单测覆盖。
// 三条承重性质由 user_query_test.go 逐字钉住：
// 键集条件带 ::uuid、ORDER BY 带限定名与 tiebreaker、LIKE 元字符被转义。
func userListQuery(role coreauth.Role, status coreauth.Status, query string, group coreuser.Group, cursor string, limit int, includeDeleted bool) (string, []any, error) {
	if group != "" && !group.Valid() {
		return "", nil, validationError("unknown user group")
	}
	if group != "" && includeDeleted {
		return "", nil, validationError("group cannot be combined with include_deleted")
	}
	where := ` WHERE u.deleted_at IS NULL`
	if includeDeleted {
		where = ` WHERE TRUE`
	}
	var args []any
	if role != "" {
		if !role.Valid() {
			return "", nil, validationError("unknown role")
		}
		args = append(args, string(role))
		where += fmt.Sprintf(" AND u.role = $%d::user_role", len(args))
	}
	if status != "" {
		if !status.Valid() {
			return "", nil, validationError("unknown user status")
		}
		args = append(args, string(status))
		where += fmt.Sprintf(" AND u.status = $%d::user_status", len(args))
	}
	prefix := coreuser.NormalizeEmail(query)
	switch {
	case prefix != "":
		args = append(args, escapeLikePrefix(prefix))
		where += fmt.Sprintf(` AND u.email LIKE $%d || '%%' ESCAPE '\'`, len(args))
	case query != "":
		where += " AND FALSE"
	}
	switch group {
	case coreuser.GroupPending:
		where += " AND " + accountReviewExists
	case coreuser.GroupNormal:
		where += " AND NOT " + accountReviewExists + " AND " + accountLiveExists
	case coreuser.GroupVacant:
		where += " AND NOT " + accountLiveExists
	}
	// 先裁页：page CTE 只引用 users 的过滤、键集、排序与 LIMIT。
	// 分组谓词必须在裁页前求值，所以只能引用 users 与相关 EXISTS，
	// 不能引用聚合列（那会把聚合拉回全表）。
	base := `WITH page AS (
		SELECT ` + userPageColumns + `
		  FROM users u` + where
	sqlText, args, err := appendKeyset(base, args, cursor, "u.created_at", "u.id")
	if err != nil {
		return "", nil, err
	}
	// ORDER BY 的 id 必须写成限定名 u.id：
	// 选择列里的 id::text 也以 id 为输出名；裸 id 在 ORDER BY 中解析成该输出列，
	// 排序键会变成 text，与 idx_users_created_live 的 uuid 列不同型。
	sqlText += ` ORDER BY u.created_at DESC, u.id DESC`
	sqlText, args = appendLimit(sqlText, args, limit)
	sqlText += `
	)
	SELECT ` + userListColumns + `
	  FROM page u
	  ` + userAccountAggregate + `
	 ORDER BY u.created_at DESC, u.id DESC`
	return sqlText, args, nil
}

// Counts 返回四个分组的全局计数。
// 前三个只数未软删用户，Deleted 只数软删用户；与列表筛选和分页无关。
func (r *UserRepo) Counts(ctx context.Context) (coreuser.Counts, error) {
	row := r.db.q(ctx).QueryRow(ctx, userCountsQuery)
	var counts coreuser.Counts
	if err := row.Scan(&counts.Pending, &counts.Normal, &counts.Vacant, &counts.Deleted); err != nil {
		return coreuser.Counts{}, mapError(err)
	}
	return counts, nil
}

// escapeLikePrefix 转义 LIKE 的三个元字符。
// NewReplacer 单遍扫描，替换结果不会再被处理。
func escapeLikePrefix(value string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(value)
}

// UpdatePassword 替换密码哈希与改密标记。
func (r *UserRepo) UpdatePassword(ctx context.Context, id, passwordHash string, mustChange bool, at time.Time) error {
	if passwordHash == "" {
		return validationError("password hash is required")
	}
	tag, err := r.db.q(ctx).Exec(ctx, `
		UPDATE users
		   SET password_hash = $2, must_change_password = $3,
		       password_changed_at = $4, updated_at = now()
		 WHERE id = $1::uuid AND deleted_at IS NULL`,
		id, passwordHash, mustChange, at)
	if err != nil {
		return mapError(err)
	}
	if tag.RowsAffected() == 0 {
		return coreerrNotFound()
	}
	return nil
}

// RehashPassword 只替换口令哈希。
//
// 登录时的透明升级走本方法：口令没有变，故 password_changed_at
// 与 must_change_password **保持不变**。改密请用 UpdatePassword。
func (r *UserRepo) RehashPassword(ctx context.Context, id, passwordHash string) error {
	if passwordHash == "" {
		return validationError("password hash is required")
	}
	tag, err := r.db.q(ctx).Exec(ctx, `
		UPDATE users SET password_hash = $2, updated_at = now()
		 WHERE id = $1::uuid AND deleted_at IS NULL`, id, passwordHash)
	if err != nil {
		return mapError(err)
	}
	if tag.RowsAffected() == 0 {
		return coreerrNotFound()
	}
	return nil
}

// SetStatus 修改用户状态。
// 停用用户**还必须撤销其会话**；那属于调用方的事务，不在本方法内。
func (r *UserRepo) SetStatus(ctx context.Context, id string, status coreauth.Status, at time.Time) error {
	if !status.Valid() {
		return validationError("unknown user status")
	}
	tag, err := r.db.q(ctx).Exec(ctx, `
		UPDATE users SET status = $2::user_status, updated_at = $3
		 WHERE id = $1::uuid AND deleted_at IS NULL`,
		id, string(status), at)
	if err != nil {
		return mapError(err)
	}
	if tag.RowsAffected() == 0 {
		return coreerrNotFound()
	}
	return nil
}

// MarkLogin 记录一次成功登录的时间。
func (r *UserRepo) MarkLogin(ctx context.Context, id string, at time.Time) error {
	tag, err := r.db.q(ctx).Exec(ctx, `
		UPDATE users SET last_login_at = $2, updated_at = now()
		 WHERE id = $1::uuid AND deleted_at IS NULL`, id, at)
	if err != nil {
		return mapError(err)
	}
	if tag.RowsAffected() == 0 {
		return coreerrNotFound()
	}
	return nil
}

// MailNotify 读未删用户的签到失败邮件开关。
// 行不存在或已软删报 not_found：开关属于仍然生效的本人。
func (r *UserRepo) MailNotify(ctx context.Context, id string) (bool, error) {
	var enabled bool
	err := r.db.q(ctx).QueryRow(ctx,
		`SELECT mail_notify FROM users WHERE id = $1::uuid AND deleted_at IS NULL`,
		id).Scan(&enabled)
	if err != nil {
		return false, mapError(err)
	}
	return enabled, nil
}

// SetMailNotify 写签到失败邮件开关。未删行才更新；零行报 not_found。
// 审计由用例层在同一事务里追加。
func (r *UserRepo) SetMailNotify(ctx context.Context, id string, enabled bool) error {
	tag, err := r.db.q(ctx).Exec(ctx, `
		UPDATE users SET mail_notify = $2, updated_at = now()
		 WHERE id = $1::uuid AND deleted_at IS NULL`, id, enabled)
	if err != nil {
		return mapError(err)
	}
	if tag.RowsAffected() == 0 {
		return coreerrNotFound()
	}
	return nil
}

// SoftDelete 把用户标记为已删除。
// 物理删除留给后续清理任务；用户名下的账号未清空之前，删除会被拦截。
func (r *UserRepo) SoftDelete(ctx context.Context, id, by string, at time.Time) error {
	if strings.TrimSpace(by) == "" {
		return validationError("deleted_by is required")
	}
	tag, err := r.db.q(ctx).Exec(ctx, `
		UPDATE users
		   SET deleted_at = $2, deleted_by = $3::uuid, updated_at = now()
		 WHERE id = $1::uuid AND deleted_at IS NULL`, id, at, by)
	if err != nil {
		return mapError(err)
	}
	if tag.RowsAffected() == 0 {
		return coreerrNotFound()
	}
	return nil
}

// SoftDeleteSelf 在同一事务内软删用户与其名下全部未删账号，返回连带软删的账号数。
// 用户行零行报 not_found。会话不在本方法内撤销：调用方在同一事务里调用会话端口。
func (r *UserRepo) SoftDeleteSelf(ctx context.Context, id string, at time.Time) (int, error) {
	if !r.db.hasTx(ctx) {
		return 0, ErrNoTransaction
	}
	// 与公开注册共用邮箱锁：先锁邮箱再改行。注册方在锁内复核
	// 软删行，注销未提交时它看不到本事务，故只能等本事务结束。
	if _, err := r.db.q(ctx).Exec(ctx, `
		SELECT pg_advisory_xact_lock($1, hashtext(email))
		  FROM users WHERE id = $2::uuid`, UserEmailLock, id); err != nil {
		return 0, mapError(err)
	}
	tag, err := r.db.q(ctx).Exec(ctx, `
		UPDATE users
		   SET deleted_at = $2, deleted_by = $1::uuid, updated_at = now()
		 WHERE id = $1::uuid AND deleted_at IS NULL`, id, at)
	if err != nil {
		return 0, mapError(err)
	}
	if tag.RowsAffected() == 0 {
		return 0, coreerrNotFound()
	}
	// 与旧线一致：登录账号注销时连带软删名下仍生效的签到账号，
	// 软删行立即退出排期与容量计数；deleted_by 记本人，故管理员删除的
	// 行不会被自助恢复。时间戳与用户行同一个 at，恢复时按它选回这一行。
	accounts, err := r.db.q(ctx).Exec(ctx, `
		UPDATE accounts
		   SET deleted_at = $2, deleted_by = $1::uuid, updated_at = now()
		 WHERE owner_user_id = $1::uuid AND deleted_at IS NULL`, id, at)
	if err != nil {
		return 0, mapError(err)
	}
	return int(accounts.RowsAffected()), nil
}

// RestoreSelfUser 在宽限期与活跃用户容量判据下恢复一条软删用户行。
// limit=0 是「不限」哨兵：容量判据整体跳过。
// **必须在事务内运行**，且调用方先用 GetDeleted 锁行并复核 deleted_at。
// 零行分类：行已恢复/不存在/超出 notBefore 报 not_found；否则容量满报 capacity。
func (r *UserRepo) RestoreSelfUser(ctx context.Context, id string, notBefore time.Time, limit int) (coreuser.Record, error) {
	if !r.db.hasTx(ctx) {
		return coreuser.Record{}, ErrNoTransaction
	}
	if limit < 0 {
		return coreuser.Record{}, validationError("limit must not be negative")
	}
	// 与 Create/Restore 同锁族：先取用户容量锁再计数，
	// 串行化并发建号/恢复，防两者一起把活跃用户数推过上限。
	if _, err := r.db.q(ctx).Exec(ctx, "SELECT pg_advisory_xact_lock($1)", UserCapacityLock); err != nil {
		return coreuser.Record{}, mapError(err)
	}
	row := r.db.q(ctx).QueryRow(ctx, `
		UPDATE users
		   SET deleted_at = NULL, deleted_by = NULL, updated_at = now()
		 WHERE id = $1::uuid
		   AND deleted_at IS NOT NULL
		   AND deleted_at >= $2
		   AND ($3 = 0 OR (SELECT count(*) FROM users WHERE deleted_at IS NULL) < $3)
		RETURNING `+userColumns,
		id, notBefore, limit)
	record, err := scanUser(row)
	if err == nil {
		return record, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return coreuser.Record{}, mapError(err)
	}
	// 零行分类：先看行是否仍软删且在窗内；否则就是容量满。
	var deletedAt pgtype.Timestamptz
	err = r.db.q(ctx).QueryRow(ctx,
		`SELECT deleted_at FROM users WHERE id = $1::uuid AND deleted_at IS NOT NULL`, id).Scan(&deletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return coreuser.Record{}, coreerrNotFound()
	}
	if err != nil {
		return coreuser.Record{}, mapError(err)
	}
	if deletedAt.Time.Before(notBefore) {
		return coreuser.Record{}, coreerrNotFound()
	}
	return coreuser.Record{}, capacityError()
}

// RestoreSelfAccount 恢复该用户注销时刻仍生效的那一行账号。
// 只认 deleted_by=ownerID（管理员删除的行不复活）且 deleted_at 与用户行
// 同一时刻（注销连带软删的唯一时间戳）；无候选或属主名下已有 live 账号
// 都返回 (false, nil)，候选存在但容量满返回 capacity。
// limit=0 是「不限」哨兵：容量判据跳过。
// **必须在事务内运行**。
func (r *UserRepo) RestoreSelfAccount(ctx context.Context, ownerID string, deletedAt time.Time, limit int) (bool, error) {
	if !r.db.hasTx(ctx) {
		return false, ErrNoTransaction
	}
	if limit < 0 {
		return false, validationError("limit must not be negative")
	}
	// 与账号 Create/Restore 同锁族：容量判断与写行串行化。
	if _, err := r.db.q(ctx).Exec(ctx, "SELECT pg_advisory_xact_lock($1)", AccountCapacityLock); err != nil {
		return false, mapError(err)
	}
	var accountID string
	err := r.db.q(ctx).QueryRow(ctx, `
		SELECT id::text
		  FROM accounts
		 WHERE owner_user_id = $1::uuid
		   AND deleted_at IS NOT NULL
		   AND deleted_by = $1::uuid
		   AND deleted_at = $2
		 ORDER BY id DESC
		 LIMIT 1
		 FOR UPDATE`, ownerID, deletedAt).Scan(&accountID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, mapError(err)
	}
	// 一人一号是结构判据：候选已锁定，属主名下若已有 live 号就不能再复活。
	// 这不是错误：用户恢复的主流程继续，审计记 account_restored=false。
	var ownerLive int
	if err := r.db.q(ctx).QueryRow(ctx,
		`SELECT count(*) FROM accounts WHERE owner_user_id = $1::uuid AND deleted_at IS NULL`,
		ownerID).Scan(&ownerLive); err != nil {
		return false, mapError(err)
	}
	if ownerLive > 0 {
		return false, nil
	}
	var live int
	if err := r.db.q(ctx).QueryRow(ctx,
		`SELECT count(*) FROM accounts WHERE deleted_at IS NULL`).Scan(&live); err != nil {
		return false, mapError(err)
	}
	if limit > 0 && live >= limit {
		return false, capacityError()
	}
	tag, err := r.db.q(ctx).Exec(ctx, `
		UPDATE accounts
		   SET deleted_at = NULL, deleted_by = NULL, updated_at = now()
		 WHERE id = $1::uuid
		   AND deleted_at IS NOT NULL
		   AND NOT EXISTS (SELECT 1 FROM accounts live
		                    WHERE live.owner_user_id = accounts.owner_user_id
		                      AND live.deleted_at IS NULL)`, accountID)
	if err != nil {
		return false, mapError(err)
	}
	if tag.RowsAffected() == 0 {
		var candidateStillDeleted bool
		if err := r.db.q(ctx).QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM accounts WHERE id = $1::uuid AND deleted_at IS NOT NULL)`,
			accountID).Scan(&candidateStillDeleted); err != nil {
			return false, mapError(err)
		}
		// 候选已不在（并发恢复/清理）→ not_found；候选仍在却被
		// 上面的 NOT EXISTS 挡住 → 属主已有 live 号，按无候选处理。
		if !candidateStillDeleted {
			return false, coreerrNotFound()
		}
		return false, nil
	}
	return true, nil
}

// UpdateRole 替换用户角色。
// 最后 master 判据归用例层；本方法只改行。
func (r *UserRepo) UpdateRole(ctx context.Context, id string, role coreauth.Role, at time.Time) error {
	if !role.Valid() {
		return validationError("unknown role")
	}
	tag, err := r.db.q(ctx).Exec(ctx, `
		UPDATE users SET role = $2::user_role, updated_at = $3
		 WHERE id = $1::uuid AND deleted_at IS NULL`,
		id, string(role), at)
	if err != nil {
		return mapError(err)
	}
	if tag.RowsAffected() == 0 {
		return coreerrNotFound()
	}
	return nil
}

// GetDeleted 锁定并读取一个用户行，软删与活行都返回。
// **必须在事务内运行**：FOR UPDATE 持锁到事务结束，与恢复互斥——
// 恢复方等锁，不会出现「校验为已删后被并发恢复仍被物理删除」。
// 零行分类：不存在报 not_found；活行（未软删）报 conflict。
// 物理清除用它拿审计所需的目标行，不能用排除软删行的 GetByID。
func (r *UserRepo) GetDeleted(ctx context.Context, id string) (coreuser.Record, error) {
	if !r.db.hasTx(ctx) {
		return coreuser.Record{}, ErrNoTransaction
	}
	row := r.db.q(ctx).QueryRow(ctx,
		`SELECT `+userColumns+` FROM users WHERE id = $1::uuid FOR UPDATE`, id)
	record, err := scanUser(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return coreuser.Record{}, coreerrNotFound()
	}
	if err != nil {
		return coreuser.Record{}, mapError(err)
	}
	if record.DeletedAt == nil {
		return coreuser.Record{}, conflictError("user is not deleted")
	}
	return record, nil
}

// Purge 物理删除一个用户及其名下账号与从属行。
// **必须在事务内运行**：调用方先用 GetDeleted 锁行并校验软删状态，
// 本方法按 id 集合删除，不带重判。顺序与保留期任务一致：
// 名下账号的 sign_tasks 先分块删（RESTRICT），再删名下账号；
// 名下账号的删除连带 credentials、account_egress、account_location 级联；
// 被该用户审核的他人账号成对清 reviewed_at/reviewed_by，
// account_location.updated_by 置空；window_overrides 随 SET NULL 置空。
// 行已锁定仍删不到是数据事故，报 internal 而不是静默成功。
func (r *UserRepo) Purge(ctx context.Context, id string) error {
	if !r.db.hasTx(ctx) {
		return ErrNoTransaction
	}
	deleted, err := purgeUsersByIDs(ctx, r.db, []string{id}, nil)
	if err != nil {
		return err
	}
	if deleted != 1 {
		return coreerrs.New(coreerrs.CodeInternal, "purge deleted an unexpected number of users")
	}
	return nil
}

// Restore 在有空余容量时清除软删标记。
// limit=0 是「不限」哨兵：容量判据整体跳过。
//
// **必须在事务内运行**。软删行不计入上限，
// 故恢复必须在锁下重新计数；
// 提前计数会让并发建号与并发恢复一起把总数推过上限。
// 邮箱被活跃用户占用时，部分唯一索引 uq_users_email_live
// 拒绝本语句，由 mapError 报 conflict。
func (r *UserRepo) Restore(ctx context.Context, id string, limit int) (coreuser.Record, error) {
	if !r.db.hasTx(ctx) {
		return coreuser.Record{}, ErrNoTransaction
	}
	if limit < 0 {
		return coreuser.Record{}, validationError("limit must not be negative")
	}
	if _, err := r.db.q(ctx).Exec(ctx, "SELECT pg_advisory_xact_lock($1)", UserCapacityLock); err != nil {
		return coreuser.Record{}, mapError(err)
	}
	row := r.db.q(ctx).QueryRow(ctx, `
		UPDATE users
		   SET deleted_at = NULL, deleted_by = NULL, updated_at = now()
		 WHERE id = $1::uuid
		   AND deleted_at IS NOT NULL
		   AND ($2 = 0 OR (SELECT count(*) FROM users WHERE deleted_at IS NULL) < $2)
		RETURNING `+userColumns,
		id, limit)
	record, err := scanUser(row)
	if err == nil {
		return record, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return coreuser.Record{}, mapError(err)
	}
	// 零行分类：行不存在或未删都报 not_found；已删但容量满报 capacity。
	var deletedAt pgtype.Timestamptz
	err = r.db.q(ctx).QueryRow(ctx,
		`SELECT deleted_at FROM users WHERE id = $1::uuid`, id).Scan(&deletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return coreuser.Record{}, coreerrNotFound()
	}
	if err != nil {
		return coreuser.Record{}, mapError(err)
	}
	if !deletedAt.Valid {
		// 未删行不走恢复：与「不存在」同判 404。
		return coreuser.Record{}, coreerrNotFound()
	}
	return coreuser.Record{}, capacityError()
}

// CountLiveMasters 统计 active 未删 master（排除 excludeID）。
// 停用 master 不能登录（app/auth/login.go 要求 active），
// 不构成恢复路径，故**不计入**：
// 若计入，A 停用 B 后 A 自降即可达零 active master 锁死。
//
// **必须在事务内运行**。先取 UserCapacityLock 再计数：
// 与 Create、Restore、Delete 同锁族，串行化并发的建号、降级、
// 删除与恢复，防并发动作把系统推向零 active master。
func (r *UserRepo) CountLiveMasters(ctx context.Context, excludeID string) (int, error) {
	if !r.db.hasTx(ctx) {
		return 0, ErrNoTransaction
	}
	if _, err := r.db.q(ctx).Exec(ctx, "SELECT pg_advisory_xact_lock($1)", UserCapacityLock); err != nil {
		return 0, mapError(err)
	}
	var n int
	err := r.db.q(ctx).QueryRow(ctx, `
		SELECT count(*) FROM users
		 WHERE role = 'master' AND status = 'active' AND deleted_at IS NULL AND id <> $1::uuid`,
		excludeID).Scan(&n)
	if err != nil {
		return 0, mapError(err)
	}
	return n, nil
}

// CountLiveAccountsByOwner 统计某用户名下的活跃账号。
// 软删用户拦截判据的计数面；无锁需求，调用方决定事务。
func (r *UserRepo) CountLiveAccountsByOwner(ctx context.Context, userID string) (int, error) {
	var n int
	err := r.db.q(ctx).QueryRow(ctx, `
		SELECT count(*) FROM accounts
		 WHERE owner_user_id = $1::uuid AND deleted_at IS NULL`,
		userID).Scan(&n)
	if err != nil {
		return 0, mapError(err)
	}
	return n, nil
}

// OwnerCounts 按行聚合某用户名下未软删账号的三计数。
// 口径与列表/Counts 的账号聚合一致：account 全部、pending 只 pending、
// review 含 pending 与 rejected。无账号或行不存在都返回零值，
// 不报 not_found：调用方刚写成功过目标行。
// 无锁需求；计数是展示面，调用方决定事务。
func (r *UserRepo) OwnerCounts(ctx context.Context, id string) (coreuser.OwnerCounts, error) {
	var counts coreuser.OwnerCounts
	err := r.db.q(ctx).QueryRow(ctx, `
		SELECT count(*)::int,
		       count(*) FILTER (WHERE status = 'pending')::int,
		       count(*) FILTER (WHERE status IN ('pending', 'rejected'))::int
		  FROM accounts
		 WHERE owner_user_id = $1::uuid AND deleted_at IS NULL`,
		id).Scan(&counts.Account, &counts.Pending, &counts.Review)
	if err != nil {
		return coreuser.OwnerCounts{}, mapError(err)
	}
	return counts, nil
}

// Lookup 按已归一邮箱前缀取未删用户，按 email 升序取前 limit 条。
// exact 置真时 query 是完整邮箱：email 全等，至多一条；
// 活跃邮箱由 uq_users_email_live 兜底唯一（F1）。
// 归一后为空但入参非空时恒假（同 List 口径），直接给空页。
// q 在用例层已判必填；这里只管转义与排序。
func (r *UserRepo) Lookup(ctx context.Context, query string, limit int, exact bool) ([]coreuser.Record, error) {
	if limit < 1 || limit > 200 {
		return nil, validationError("limit must be between 1 and 200")
	}
	normalized := coreuser.NormalizeEmail(query)
	if normalized == "" {
		return []coreuser.Record{}, nil
	}
	if exact {
		row := r.db.q(ctx).QueryRow(ctx, `
			SELECT `+userColumns+` FROM users
			 WHERE deleted_at IS NULL
			   AND email = $1
			 LIMIT 1`, normalized)
		record, err := scanUser(row)
		if errors.Is(err, pgx.ErrNoRows) {
			return []coreuser.Record{}, nil
		}
		if err != nil {
			return nil, mapError(err)
		}
		return []coreuser.Record{record}, nil
	}
	rows, err := r.db.q(ctx).Query(ctx, `
		SELECT `+userColumns+` FROM users
		 WHERE deleted_at IS NULL
		   AND email LIKE $1 || '%' ESCAPE '\'
		 ORDER BY email ASC
		 LIMIT $2`,
		escapeLikePrefix(normalized), limit)
	if err != nil {
		return nil, mapError(err)
	}
	defer rows.Close()
	items := make([]coreuser.Record, 0, limit)
	for rows.Next() {
		record, err := scanUser(rows)
		if err != nil {
			return nil, mapError(err)
		}
		items = append(items, record)
	}
	if err := rows.Err(); err != nil {
		return nil, mapError(err)
	}
	return items, nil
}

// scanUserList 读列表专用列：行字段 + 名下账号计数。
func scanUserList(row pgx.Row) (coreuser.Record, error) {
	var (
		record          coreuser.Record
		role, status    string
		passwordChanged pgtype.Timestamptz
		lastLogin       pgtype.Timestamptz
		deleted         pgtype.Timestamptz
	)
	if err := row.Scan(&record.ID, &record.Email, &record.PasswordHash, &role, &status,
		&record.MustChangePassword, &passwordChanged, &lastLogin, &record.CreatedAt,
		&record.UpdatedAt, &deleted, &record.DeletedBy, &record.MailNotify,
		&record.AccountCount, &record.PendingCount, &record.ReviewCount); err != nil {
		return coreuser.Record{}, err
	}
	record.Role = coreauth.Role(role)
	record.Status = coreauth.Status(status)
	record.PasswordChangedAt = timePtr(passwordChanged)
	record.LastLoginAt = timePtr(lastLogin)
	record.DeletedAt = timePtr(deleted)
	return record, nil
}

func scanUser(row pgx.Row) (coreuser.Record, error) {
	var (
		record          coreuser.Record
		role, status    string
		passwordChanged pgtype.Timestamptz
		lastLogin       pgtype.Timestamptz
		deleted         pgtype.Timestamptz
	)
	if err := row.Scan(&record.ID, &record.Email, &record.PasswordHash, &role, &status,
		&record.MustChangePassword, &passwordChanged, &lastLogin, &record.CreatedAt,
		&record.UpdatedAt, &deleted, &record.DeletedBy, &record.MailNotify); err != nil {
		return coreuser.Record{}, err
	}
	record.Role = coreauth.Role(role)
	record.Status = coreauth.Status(status)
	record.PasswordChangedAt = timePtr(passwordChanged)
	record.LastLoginAt = timePtr(lastLogin)
	record.DeletedAt = timePtr(deleted)
	return record, nil
}
