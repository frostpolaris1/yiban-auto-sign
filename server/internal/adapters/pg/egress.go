package pg

import (
	"context"

	coreegress "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/egress"
)

// EgressRepo 是出口与粘性绑定的仓储。
type EgressRepo struct {
	db *DB
}

// NewEgressRepo 构造出口仓储。
func NewEgressRepo(db *DB) *EgressRepo { return &EgressRepo{db: db} }

// Get 按 ID 取出口（含停用）。
func (r *EgressRepo) Get(ctx context.Context, egressID string) (coreegress.Record, error) {
	var e coreegress.Record
	err := r.db.q(ctx).QueryRow(ctx,
		`SELECT id::text, identity FROM egresses WHERE id = $1::uuid`,
		egressID).Scan(&e.ID, &e.Identity)
	if err != nil {
		return coreegress.Record{}, mapError(err)
	}
	return e, nil
}

// ListEnabled 返回启用出口，按 ID 升序（顺序参与确定性取模）。
func (r *EgressRepo) ListEnabled(ctx context.Context) ([]coreegress.Record, error) {
	rows, err := r.db.q(ctx).Query(ctx,
		`SELECT id::text, identity FROM egresses WHERE enabled ORDER BY id`)
	if err != nil {
		return nil, mapError(err)
	}
	defer rows.Close()
	var out []coreegress.Record
	for rows.Next() {
		var e coreegress.Record
		if err := rows.Scan(&e.ID, &e.Identity); err != nil {
			return nil, mapError(err)
		}
		out = append(out, e)
	}
	return out, mapError(rows.Err())
}

// CountUsable 返回「已绑定且启用」的出口数（容量口径：每出口独立 GCRA 桶）。
//
// 粘性绑定下，零绑定的新出口行不承载任何账号；把它计入容量会让计划提前
// 放大、不截行，而存量账号仍挤在原行，窗口尾静默 window_closed。
// 只计数不取值：计划容量只需要 N，不需要 identity。
// 残余乐观偏差：轻绑定出口仍按整条 rate 计（挂起态已知口径边界）。
func (r *EgressRepo) CountUsable(ctx context.Context) (int, error) {
	var n int
	if err := r.db.q(ctx).QueryRow(ctx,
		`SELECT count(*) FROM egresses e
		 WHERE e.enabled
		   AND EXISTS (SELECT 1 FROM account_egress ae WHERE ae.egress_id = e.id)`).
		Scan(&n); err != nil {
		return 0, mapError(err)
	}
	return n, nil
}

// GetAssignment 返回账号已绑定的出口 ID；无绑定返回 errs.ErrNotFound。
func (r *EgressRepo) GetAssignment(ctx context.Context, accountID string) (string, error) {
	var id string
	err := r.db.q(ctx).QueryRow(ctx,
		`SELECT egress_id::text FROM account_egress WHERE account_id = $1::uuid`,
		accountID).Scan(&id)
	if err != nil {
		return "", mapError(err)
	}
	return id, nil
}

// AssignOrGet 原子写入首选绑定并返回最终绑定：
// 单语句 upsert。冲突分支是**空更新**，只为了让语句必定返回既有行——
// `DO NOTHING` + 子查询在 READ COMMITTED 下会读不到并发刚提交的行
// （语句快照先于对方提交），表现为偶发 not_found。
func (r *EgressRepo) AssignOrGet(ctx context.Context, accountID, preferredEgressID string) (string, error) {
	var id string
	err := r.db.q(ctx).QueryRow(ctx,
		`INSERT INTO account_egress (account_id, egress_id)
		 VALUES ($1::uuid, $2::uuid)
		 ON CONFLICT (account_id) DO UPDATE SET egress_id = account_egress.egress_id
		 RETURNING egress_id::text`,
		accountID, preferredEgressID).Scan(&id)
	if err != nil {
		return "", mapInsertForeignKey(err)
	}
	return id, nil
}
