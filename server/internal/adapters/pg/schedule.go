package pg

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	coreaccount "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/account"
	coreaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/audit"
	coreerrs "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/errs"
	coreschedule "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/schedule"
	corescope "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/scope"
	corestatus "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/status"
)

// ErrScheduleConflict 是 CAS 认领竞争失败的错误：
// 另一个 worker 已把该行推进到非 pending 态。
var ErrScheduleConflict = coreerrs.New(coreerrs.CodeConflict, "pg: sign task already claimed")

// ErrWindowStale 是窗口版本竞争失败的错误：库里已有更新的版本。
// 哨兵在 core/schedule：用例层与适配器按同一对象判定。
var ErrWindowStale = coreschedule.ErrWindowStale

// ErrScheduleAuditMissing 表示一次写账号状态的结算没有审计仓储。
// **缺依赖即报错**：引擎写状态必须带审计，不得静默跳过。
var ErrScheduleAuditMissing = errors.New("pg: schedule repo has no audit repo")

// credentialInvalidResult 是凭据错的结算结果词。
// 与 signing/contract.OutcomeCredentialBad 同词：本层不导入 signing 包，
// 故按字面复写，并由结算 e2e 逐字钉住。
const credentialInvalidResult = "credential_invalid"

// ScheduleRepo 是排期四表的仓储。
// 唯一约束 (account_id, school_task_id, day) 是 CAS 判据的库级兜底：
// 应用层条件 UPDATE 之外，重复插行必然失败。
type ScheduleRepo struct {
	db     *DB
	audits *AuditRepo
	// lease 是每次认领写入的租约时长。零值取 2 分钟。
	lease time.Duration
	// reclaimGrace 是回收已过期租约后的冷却：落点 = now + grace。
	// 零值保持旧行为（落点 = now，立即可再领）。
	reclaimGrace time.Duration
}

// NewScheduleRepo 构造排期仓储。未注入审计仓储时，
// 任何写账号状态的结算都返回 ErrScheduleAuditMissing。
func NewScheduleRepo(db *DB) *ScheduleRepo {
	return &ScheduleRepo{db: db, lease: 2 * time.Minute}
}

// NewScheduleRepoWithAudit 构造带审计仓储的排期仓储。
// 引擎写账号状态的结算必须用它装配。
func NewScheduleRepoWithAudit(db *DB, audits *AuditRepo) *ScheduleRepo {
	return &ScheduleRepo{db: db, audits: audits, lease: 2 * time.Minute}
}

// WithLease 覆盖认领租约时长。d<=0 时保持缺省 2 分钟。
// 返回同一实例：装配层在构造后立刻调用，之后只读。
func (r *ScheduleRepo) WithLease(d time.Duration) *ScheduleRepo {
	if d > 0 {
		r.lease = d
	}
	return r
}

// WithReclaimGrace 覆盖回收过期租约后的冷却时长。d<0 夹到 0（立即重领）。
// 返回同一实例：装配层在构造后立刻调用，之后只读。
//
// 冷却解决的是租约到期那一刻的窗口：租约到期不等于持有者已死——
// 它可能只是卡在一次慢提交上（GC 停顿、对端半开、DNS 重试）。
// 回收已把行置回 pending，旧持有者的结算会被 claim_seq 栅栏拒掉
// （Finish 要求 state='running' 且序号相符），终态写不进去，也不会留下结论；
// 若落点是 now，第二个执行体下一 tick 就能领走同一账号，于是
// "两个进程同时在一个账号上跑"真实发生——库层唯一索引只盖 state='running'
// （旧行已被回收改成 pending），拦不住这条路径。
// 冷却把"并发重复"降级成"串行重复"：重放最多晚 grace 秒，代价是
// 迟到的那次提交在平台上已经发生、撤不回来。它是可观测性缓冲，不是止损。
func (r *ScheduleRepo) WithReclaimGrace(d time.Duration) *ScheduleRepo {
	if d < 0 {
		d = 0
	}
	r.reclaimGrace = d
	return r
}

// CreateSchoolTask 建一条学校任务。同名任务返回既有行（幂等）。
func (r *ScheduleRepo) CreateSchoolTask(ctx context.Context, schoolID, name string) (string, error) {
	var id string
	err := r.db.q(ctx).QueryRow(ctx,
		`INSERT INTO school_tasks (school_id, name) VALUES ($1::uuid, $2)
		 ON CONFLICT (school_id, name) DO UPDATE SET name = EXCLUDED.name
		 WHERE school_tasks.name = EXCLUDED.name
		 RETURNING id`,
		schoolID, name).Scan(&id)
	if err != nil {
		return "", mapInsertForeignKey(err)
	}
	return id, nil
}

// GetSchoolTask 按学校与任务名取任务 ID；不存在返回 errs.ErrNotFound。
func (r *ScheduleRepo) GetSchoolTask(ctx context.Context, schoolID, name string) (string, error) {
	var id string
	err := r.db.q(ctx).QueryRow(ctx,
		`SELECT id FROM school_tasks WHERE school_id = $1::uuid AND name = $2`,
		schoolID, name).Scan(&id)
	if err != nil {
		return "", mapError(err)
	}
	return id, nil
}

// PutWindow 写窗口缓存。expectedVersion 为 0 时首写（冲突则版本 +1 覆盖）；
// 大于 0 时做乐观锁：版本对不上即 ErrWindowStale。
// 版本重排（平台窗口变更）由此推进：新版本覆盖旧值，计划层据此重排。
func (r *ScheduleRepo) PutWindow(ctx context.Context, w coreschedule.WindowRecord, expectedVersion int) (int, error) {
	var version int
	var err error
	if expectedVersion > 0 {
		err = r.db.q(ctx).QueryRow(ctx,
			`UPDATE window_cache SET start_at = $3, end_at = $4, source = $5, version = version + 1
			 WHERE school_task_id = $1::uuid AND day = $2 AND version = $6
			 RETURNING version`,
			w.SchoolTaskID, w.Day, w.Start, w.End, w.Source, expectedVersion).Scan(&version)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, ErrWindowStale
		}
	} else {
		err = r.db.q(ctx).QueryRow(ctx,
			`INSERT INTO window_cache (school_task_id, day, start_at, end_at, source, version)
			 VALUES ($1::uuid, $2, $3, $4, $5, 1)
			 ON CONFLICT (school_task_id, day) DO UPDATE
			 SET start_at = EXCLUDED.start_at, end_at = EXCLUDED.end_at,
			     source = EXCLUDED.source, version = window_cache.version + 1
			 RETURNING version`,
			w.SchoolTaskID, w.Day, w.Start, w.End, w.Source).Scan(&version)
	}
	if err != nil {
		return 0, mapError(err)
	}
	return version, nil
}

// GetWindow 取某任务某日的窗口；不存在返回 errs.ErrNotFound。
// day 列是 date 型：经 time.Time 中转再格式化，pgx 不把 date 扫进 string。
func (r *ScheduleRepo) GetWindow(ctx context.Context, schoolTaskID, day string) (coreschedule.WindowRecord, error) {
	var w coreschedule.WindowRecord
	var start, end, dayAt time.Time
	err := r.db.q(ctx).QueryRow(ctx,
		`SELECT school_task_id, day, start_at, end_at, source, version
		 FROM window_cache WHERE school_task_id = $1::uuid AND day = $2`,
		schoolTaskID, day).Scan(&w.SchoolTaskID, &dayAt, &start, &end, &w.Source, &w.Version)
	if err != nil {
		return coreschedule.WindowRecord{}, mapError(err)
	}
	w.Day = dayAt.Format("2006-01-02")
	w.Start, w.End = start, end
	return w, nil
}

// InsertPlan 幂等落一批计划行。唯一约束挡重放：已存在的行不覆盖。
// 返回实际写入行数。计划批次小（单校账号量级），逐行 Exec 足够；
// 事务内调用复用 ctx 携带的连接。
func (r *ScheduleRepo) InsertPlan(ctx context.Context, rows []coreschedule.PlanRow) (int64, error) {
	q := r.db.q(ctx)
	var written int64
	for _, row := range rows {
		ct, err := q.Exec(ctx,
			`INSERT INTO sign_tasks (account_id, school_task_id, day, run_at)
			 VALUES ($1::uuid, $2::uuid, $3, $4)
			 ON CONFLICT (account_id, school_task_id, day) DO NOTHING`,
			row.AccountID, row.SchoolTaskID, row.Day, row.RunAt)
		if err != nil {
			return written, mapInsertForeignKey(err)
		}
		written += ct.RowsAffected()
	}
	return written, nil
}

// ClaimPending 是 CAS 认领：把一行从 pending 推到 running。
// 判据全部在 WHERE 里（单语句 CAS，无 SELECT-UPDATE 窗口）：
// state = 'pending' 是唯一放行条件；
// 账号必须活跃且未软删、学校任务仍启用——已停的面不领活。
// uq_sign_tasks_one_running 在库层保证同账号同时至多一条 running；
// 撞该索引（23505）与竞争失败同义：返回 ErrScheduleConflict。
// 返回 0 行即 ErrScheduleConflict。
// ClaimPending 把指定行推进到 running 并返回本次认领的 claim_seq。
// 当前只有 e2e 使用；结算必须带返回的序号。
func (r *ScheduleRepo) ClaimPending(ctx context.Context, accountID, schoolTaskID, day string, now time.Time) (int, error) {
	var seq int
	err := r.db.q(ctx).QueryRow(ctx,
		`UPDATE sign_tasks t SET state = 'running', claimed_at = $4,
		        lease_expires_at = $4::timestamptz + make_interval(secs => $5),
		        claim_seq = t.claim_seq + 1
		 WHERE t.account_id = $1::uuid AND t.school_task_id = $2::uuid AND t.day = $3 AND t.state = 'pending'
		   AND EXISTS (SELECT 1 FROM accounts a
		               WHERE a.id = t.account_id AND a.status = 'active' AND a.deleted_at IS NULL)
		   AND EXISTS (SELECT 1 FROM school_tasks st
		               WHERE st.id = t.school_task_id AND st.enabled)
		 RETURNING t.claim_seq`,
		accountID, schoolTaskID, day, now, r.lease.Seconds()).Scan(&seq)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return 0, ErrScheduleConflict
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, ErrScheduleConflict
		}
		return 0, mapError(err)
	}
	return seq, nil
}

// Finish 把 running 行落终态并记结果摘要。
// 只接受终态（success/failed/skipped）：非终态是调用方编舞错误，
// 放过去会让行回到可认领态、破坏 CAS 语义。
// 摘要经掩码后才允许入库（调用方负责；本层不二次校验形状）。
// 词表形状由库层 ENUM 兜底；非法值报 validation。
// clearSubmitUnconfirmed 为真时同一条 UPDATE 清掉未确认标记（确认成功等
// 明确结论）：清除与终态同存亡，不留「已成功但标记还在」或「已清但未落库」。
func (r *ScheduleRepo) Finish(ctx context.Context, accountID, schoolTaskID, day string, state corestatus.TaskState, result string, claimSeq int, now time.Time, clearSubmitUnconfirmed bool) error {
	if !state.Terminal() {
		return validationError("finish requires a terminal state: " + string(state))
	}
	ct, err := r.db.q(ctx).Exec(ctx,
		`UPDATE sign_tasks SET state = $4, result = $5, attempts = attempts + 1, lease_expires_at = NULL,
		        submit_unconfirmed_at = CASE WHEN $7 THEN NULL ELSE submit_unconfirmed_at END
		 WHERE account_id = $1::uuid AND school_task_id = $2::uuid AND day = $3
		   AND state = 'running' AND claim_seq = $6`,
		accountID, schoolTaskID, day, string(state), result, claimSeq, clearSubmitUnconfirmed)
	if err != nil {
		return mapError(err)
	}
	if ct.RowsAffected() == 0 {
		return ErrScheduleConflict
	}
	return nil
}

// FinishCredentialInvalid 结算一次凭据错：任务落 failed(credential_invalid)，
// 账号从 active 改为 credential_error，并写引擎审计。三件事同一事务。
//
// 判据：
//   - 任务行必须是 running；零行报 ErrScheduleConflict（不猜、不补写）。
//   - 账号 CAS 只认 active；零行不算错误——账号已被暂停/删除/标记时保持原状。
//     状态没变就不写审计：detail 声明 from=active 时，那必须是事实。
//   - 审计必须同事务：审计失败则任务与账号一并回滚，结算重试时不漏状态。
//
// schoolID 取自任务行（worker 认领时带回），审计据此落院校面。
// taskResult 是任务行落库的失败结果词：正常凭据错为 credential_invalid；
// 带未确认提交标记时由调用方改传 submit_unconfirmed（标记保留为事实）。
// clearSubmitUnconfirmed 同 Finish：与结算同一语句清标记。
func (r *ScheduleRepo) FinishCredentialInvalid(ctx context.Context, schoolID, accountID, schoolTaskID, day, taskResult string, claimSeq int, now time.Time, clearSubmitUnconfirmed bool) error {
	if r.audits == nil {
		return ErrScheduleAuditMissing
	}
	return r.db.InTx(ctx, func(ctx context.Context) error {
		q := r.db.q(ctx)
		ct, err := q.Exec(ctx,
			`UPDATE sign_tasks SET state = $4, result = $5, attempts = attempts + 1, lease_expires_at = NULL,
			        submit_unconfirmed_at = CASE WHEN $7 THEN NULL ELSE submit_unconfirmed_at END
			 WHERE account_id = $1::uuid AND school_task_id = $2::uuid AND day = $3
			   AND state = 'running' AND claim_seq = $6`,
			accountID, schoolTaskID, day, string(corestatus.TaskFailed), taskResult, claimSeq, clearSubmitUnconfirmed)
		if err != nil {
			return mapError(err)
		}
		if ct.RowsAffected() == 0 {
			return ErrScheduleConflict
		}
		ct, err = q.Exec(ctx,
			`UPDATE accounts SET status = $2::account_status, updated_at = $3
			 WHERE id = $1::uuid AND status = 'active'::account_status
			   AND deleted_at IS NULL`,
			accountID, string(coreaccount.StatusCredentialError), now)
		if err != nil {
			return mapError(err)
		}
		if ct.RowsAffected() == 0 {
			return nil
		}
		_, err = r.audits.Append(ctx, coreaudit.Entry{
			TS:          now.UTC(),
			SchoolID:    schoolID,
			ActorUserID: "",
			ActorRole:   "",
			ActorLabel:  "engine",
			Action:      coreaudit.ActionAccountCredentialError,
			TargetType:  "account",
			TargetID:    accountID,
			Detail: map[string]any{
				"field": "status",
				"from":  string(coreaccount.StatusActive),
				"to":    string(coreaccount.StatusCredentialError),
			},
		})
		return err
	})
}

// CountDone 报告某账号某日的已了结行数（success/skipped 计入）。
// 「同账号同任务同日只签一次」的查询面判据。
func (r *ScheduleRepo) CountDone(ctx context.Context, accountID, day string) (int64, error) {
	var n int64
	err := r.db.q(ctx).QueryRow(ctx,
		`SELECT count(*) FROM sign_tasks
		 WHERE account_id = $1::uuid AND day = $2 AND state IN ('success', 'skipped')`,
		accountID, day).Scan(&n)
	if err != nil {
		return 0, mapError(err)
	}
	return n, nil
}

// RearrangePlan 重排未执行行：只更新 state = 'pending' 的 run_at。
// 运行中与终态行一律不动——当日结论比计划新（重放安全的同一条判据）。
// 返回更新行数。
func (r *ScheduleRepo) RearrangePlan(ctx context.Context, schoolTaskID, day string, rows []coreschedule.PlanRow) (int64, error) {
	q := r.db.q(ctx)
	var updated int64
	for _, row := range rows {
		ct, err := q.Exec(ctx,
			`UPDATE sign_tasks SET run_at = $4
			 WHERE account_id = $1::uuid AND school_task_id = $2::uuid AND day = $3 AND state = 'pending'`,
			row.AccountID, schoolTaskID, day, row.RunAt)
		if err != nil {
			return updated, mapError(err)
		}
		updated += ct.RowsAffected()
	}
	return updated, nil
}

// PendingPlan 返回某任务某日仍为 pending 的计划行（账号与 run_at）。
// 构建用它与新计划逐行比对几何：窗口未变但名册/档位变了也要重排（P1-8）。
// 只读、不加锁：调用方随后在同一事务里重排，重复重排是幂等的。
func (r *ScheduleRepo) PendingPlan(ctx context.Context, schoolTaskID, day string) ([]coreschedule.PlanRow, error) {
	rows, err := r.db.q(ctx).Query(ctx,
		`SELECT account_id::text, school_task_id::text, day::text, run_at
		   FROM sign_tasks
		  WHERE school_task_id = $1::uuid AND day = $2::date AND state = 'pending'
		  ORDER BY account_id, id`,
		schoolTaskID, day)
	if err != nil {
		return nil, mapError(err)
	}
	defer rows.Close()
	var out []coreschedule.PlanRow
	for rows.Next() {
		var row coreschedule.PlanRow
		if err := rows.Scan(&row.AccountID, &row.SchoolTaskID, &row.Day, &row.RunAt); err != nil {
			return nil, mapError(err)
		}
		out = append(out, row)
	}
	return out, mapError(rows.Err())
}

// SkipPlanRows 把一批账号的 pending 行落 skipped(result)，不物理删除。
// 容量缩容后超出容量的行由此保留当日历史语义：行还在，结论是
// 「容量释放」而不是「从未存在」。运行中与终态行一律不动。
func (r *ScheduleRepo) SkipPlanRows(ctx context.Context, schoolTaskID, day string, accountIDs []string, result string) (int64, error) {
	if len(accountIDs) == 0 {
		return 0, nil
	}
	ct, err := r.db.q(ctx).Exec(ctx,
		`UPDATE sign_tasks SET state = 'skipped', result = $4, lease_expires_at = NULL
		 WHERE school_task_id = $1::uuid AND day = $2::date AND state = 'pending'
		   AND account_id = ANY($3::uuid[])`,
		schoolTaskID, day, accountIDs, result)
	if err != nil {
		return 0, mapError(err)
	}
	return ct.RowsAffected(), nil
}

// ReviveCapacityReleased 把当日该任务被容量释放、且仍在本次计划名单里的
// skipped 行翻回 pending。只认 result='capacity_released' 的等值匹配：
// window_closed 等其他 skipped 结论绝不复活。accountIDs 为空（停校/无账号）
// 时零复活：旧释放行留在 skipped，不会被 ClaimDue 重新认领。
// result 清空（列定义 NOT NULL DEFAULT 空串，空串即「无结果」，与 Rearm
// 同口径），否则管理面会把复活行显示成 capacity_released。run_at 暂留，
// 调用方随后统一重排（H1/N3）。
func (r *ScheduleRepo) ReviveCapacityReleased(ctx context.Context, schoolTaskID, day string, accountIDs []string) (int64, error) {
	if len(accountIDs) == 0 {
		return 0, nil
	}
	ct, err := r.db.q(ctx).Exec(ctx,
		`UPDATE sign_tasks SET state = 'pending', result = '', claimed_at = NULL,
		        lease_expires_at = NULL
		 WHERE school_task_id = $1::uuid AND day = $2::date
		   AND state = 'skipped' AND result = 'capacity_released'
		   AND account_id = ANY($3::uuid[])`,
		schoolTaskID, day, accountIDs)
	if err != nil {
		return 0, mapError(err)
	}
	return ct.RowsAffected(), nil
}

// SkipStalePending 把 beforeDay 之前的 pending 行落 skipped(result)。
// 跨业务日的行永远不会再被 ClaimDue 认领（day 过滤），日切时统一了结：
// 行还在，结论是「窗口已过」，不物理删除（P1-6）。
func (r *ScheduleRepo) SkipStalePending(ctx context.Context, beforeDay, result string) (int64, error) {
	ct, err := r.db.q(ctx).Exec(ctx,
		`UPDATE sign_tasks SET state = 'skipped', result = $2, lease_expires_at = NULL
		 WHERE state = 'pending' AND day < $1::date`,
		beforeDay, result)
	if err != nil {
		return 0, mapError(err)
	}
	return ct.RowsAffected(), nil
}

// ActiveAccounts 返回某校的活跃账号及其所有者，按手机号升序
// （稳定顺序即铺点行序号）。只取 active 且未软删、属主用户也 active 未删的行：
// 暂停/待审账号不占计划位；停用用户的账号从下一次铺点起退出选号面。
// 本查询与铺点写入不是同一事务：停用提交落在两者之间时，本轮仍可能插入
// pending 行。该行由 ClaimDue 的同一属主谓词拦住，直到属主重新启用；
// 已在途的 running 行会跑到终态（无取消路径）。
// 学校 disabled 时返回空：禁校不铺新号（D5 挡新）。
func (r *ScheduleRepo) ActiveAccounts(ctx context.Context, schoolID string) ([]coreschedule.AccountRef, error) {
	rows, err := r.db.q(ctx).Query(ctx,
		`SELECT a.id::text, a.owner_user_id::text FROM accounts a
		 WHERE a.school_id = $1::uuid AND a.status = 'active' AND a.deleted_at IS NULL
		   AND EXISTS (SELECT 1 FROM users u
		               WHERE u.id = a.owner_user_id AND u.status = 'active' AND u.deleted_at IS NULL)
		   AND EXISTS (SELECT 1 FROM schools sc WHERE sc.id = a.school_id AND sc.status = 'active')
		 ORDER BY a.phone, a.id`,
		schoolID)
	if err != nil {
		return nil, mapError(err)
	}
	defer rows.Close()
	var out []coreschedule.AccountRef
	for rows.Next() {
		var acct coreschedule.AccountRef
		if err := rows.Scan(&acct.ID, &acct.OwnerUserID); err != nil {
			return nil, mapError(err)
		}
		out = append(out, acct)
	}
	return out, mapError(rows.Err())
}

// GetOverride 取某任务某日的人工覆盖；不存在返回 errs.ErrNotFound。
func (r *ScheduleRepo) GetOverride(ctx context.Context, schoolTaskID, day string) (coreschedule.WindowOverride, error) {
	var ov coreschedule.WindowOverride
	err := r.db.q(ctx).QueryRow(ctx,
		`SELECT school_task_id::text, day::text, start_at, end_at, reason,
		        coalesce(created_by::text, '')
		 FROM window_overrides WHERE school_task_id = $1::uuid AND day = $2::date`,
		schoolTaskID, day).Scan(&ov.SchoolTaskID, &ov.Day, &ov.Start, &ov.End, &ov.Reason, &ov.CreatedBy)
	if err != nil {
		return coreschedule.WindowOverride{}, mapError(err)
	}
	return ov, nil
}

// PutOverride 覆盖写某任务某日的人工覆盖：同键只留最后一条。
func (r *ScheduleRepo) PutOverride(ctx context.Context, ov coreschedule.WindowOverride) error {
	_, err := r.db.q(ctx).Exec(ctx,
		`INSERT INTO window_overrides (school_task_id, day, start_at, end_at, reason, created_by)
		 VALUES ($1::uuid, $2::date, $3, $4, $5, $6::uuid)
		 ON CONFLICT (school_task_id, day) DO UPDATE
		 SET start_at = EXCLUDED.start_at, end_at = EXCLUDED.end_at,
		     reason = EXCLUDED.reason, created_by = EXCLUDED.created_by, created_at = now()`,
		ov.SchoolTaskID, ov.Day, ov.Start, ov.End, ov.Reason, ov.CreatedBy)
	if err != nil {
		return mapInsertForeignKey(err)
	}
	return nil
}

// ListWindows 返回作用域内任务与当日窗口缓存。
// LEFT JOIN 保留"尚未发现窗口"的任务：管理面要看到这一行。
func (r *ScheduleRepo) ListWindows(ctx context.Context, scope corescope.Scope, day string) ([]coreschedule.WindowView, error) {
	clause, args, err := schoolScopePredicate(scope, 2, "sc.")
	if err != nil {
		return nil, err
	}
	query := `SELECT sc.id::text, sc.name, st.id::text, st.name, st.enabled,
	                 wc.start_at, wc.end_at, wc.source, wc.version
	          FROM school_tasks st
	          JOIN schools sc ON sc.id = st.school_id
	          LEFT JOIN window_cache wc ON wc.school_task_id = st.id AND wc.day = $1::date
	          WHERE true` + clause + `
	          ORDER BY sc.name, st.name, st.id`
	rows, err := r.db.q(ctx).Query(ctx, query, append([]any{day}, args...)...)
	if err != nil {
		return nil, mapError(err)
	}
	defer rows.Close()
	var out []coreschedule.WindowView
	for rows.Next() {
		var v coreschedule.WindowView
		var start, end *time.Time
		var source *string
		var version *int
		if err := rows.Scan(&v.SchoolID, &v.SchoolName, &v.TaskID, &v.TaskName, &v.Enabled,
			&start, &end, &source, &version); err != nil {
			return nil, mapError(err)
		}
		v.Day = day
		if start != nil && end != nil {
			v.Start, v.End, v.Cached = *start, *end, true
		}
		if source != nil {
			v.Source = *source
		}
		if version != nil {
			v.Version = *version
		}
		out = append(out, v)
	}
	return out, mapError(rows.Err())
}

// Task 读任务元数据；不存在返回 errs.ErrNotFound。
func (r *ScheduleRepo) Task(ctx context.Context, taskID string) (coreschedule.TaskInfo, error) {
	var t coreschedule.TaskInfo
	err := r.db.q(ctx).QueryRow(ctx,
		`SELECT id::text, school_id::text, name, enabled FROM school_tasks WHERE id = $1::uuid`,
		taskID).Scan(&t.ID, &t.SchoolID, &t.Name, &t.Enabled)
	if err != nil {
		return coreschedule.TaskInfo{}, mapError(err)
	}
	return t, nil
}

// ClaimDue 认领到期任务：单条 UPDATE 批量领取。
// 统计新鲜度由日切 BuildToday 在 built>0 后 ANALYZE sign_tasks 保证（P2-11），
// 认领发生在窗口内，不另跑 ANALYZE。
// 判据全在 SQL：pending、run_at 已到、day >= 当前业务日、账号活跃未删且
// 属主用户 active 未删、任务启用、同账号当前无 running（I-7 的查询面，
// 库层唯一索引仍是最终兜底）。
// 属主谓词只挡未认领行：停用只改 users.status，已铺的 pending 行不再被领。
// 已在途的 running 行会跑完（认领后没有取消路径）；停用事务提交晚于本轮
// picked 快照时还剩一个执行窗，这是单语句认领的固有边界。
// 同账号同业务日已有 success 的也不再认领（决策 2A：任一任务成功即视为
// 今日已签到，兄弟任务不该再打一次平台）。只判 state='success'：
// skipped/failed 不算成功，不拦兄弟任务。
// **不按学校状态过滤**（D5 挡新不挡旧）：禁校前已铺的 pending 行照常执行。
// day 过滤是跨日清理的兜底：日切前残留的旧行即使还在 pending 也不领（P1-6）。
// 每个账号只选一行。跳过锁定行后再计入批量上限，避免队首被锁时空领。
// 外层 state='pending' 是第二道闸：READ COMMITTED 下 CTE 快照与行锁之间
// 存在窗口，并发语句可能在快照后改状态；该谓词把这类行排除。
func (r *ScheduleRepo) ClaimDue(ctx context.Context, now time.Time, day string, limit int) ([]coreschedule.TaskRow, error) {
	if limit < 1 {
		limit = 1
	}
	rows, err := r.db.q(ctx).Query(ctx,
		`WITH picked AS (
		   SELECT DISTINCT ON (s.account_id) s.id, s.account_id
		   FROM sign_tasks s
		   WHERE s.state = 'pending' AND s.run_at <= $1 AND s.day >= $4::date
		     AND NOT EXISTS (
		       SELECT 1 FROM sign_tasks r
		       WHERE r.account_id = s.account_id AND r.state = 'running')
		     AND NOT EXISTS (
		       SELECT 1 FROM sign_tasks d
		       WHERE d.account_id = s.account_id AND d.day = s.day AND d.state = 'success')
		     AND EXISTS (
		       SELECT 1 FROM accounts a
		       WHERE a.id = s.account_id AND a.status = 'active' AND a.deleted_at IS NULL
		         AND EXISTS (
		           SELECT 1 FROM users u
		           WHERE u.id = a.owner_user_id AND u.status = 'active' AND u.deleted_at IS NULL))
		     AND EXISTS (
		       SELECT 1 FROM school_tasks st
		       WHERE st.id = s.school_task_id AND st.enabled)
		   ORDER BY s.account_id, s.run_at, s.id
		 ),
		locked AS (
		   SELECT q.id FROM picked p JOIN sign_tasks q ON q.id = p.id
		   WHERE q.state = 'pending'
		   ORDER BY p.account_id
		   LIMIT $2 FOR UPDATE OF q SKIP LOCKED
		 )
		 UPDATE sign_tasks t SET state = 'running', claimed_at = $1,
		        lease_expires_at = $1::timestamptz + make_interval(secs => $3),
		        claim_seq = t.claim_seq + 1
		 WHERE t.id IN (SELECT id FROM locked) AND t.state = 'pending'
		 RETURNING t.id::text, t.account_id::text, t.school_task_id::text,
		           (SELECT st.school_id::text FROM school_tasks st WHERE st.id = t.school_task_id),
		           t.day::text, t.run_at, t.state::text, t.attempts, t.claim_seq,
		           (SELECT a.owner_user_id::text FROM accounts a WHERE a.id = t.account_id),
		           t.result, t.lease_expires_at, t.submit_unconfirmed_at`,
		now, limit, r.lease.Seconds(), day)
	if err != nil {
		return nil, mapError(err)
	}
	defer rows.Close()
	var out []coreschedule.TaskRow
	for rows.Next() {
		var t coreschedule.TaskRow
		var submitUnconfirmed pgtype.Timestamptz
		if err := rows.Scan(&t.ID, &t.AccountID, &t.SchoolTaskID, &t.SchoolID, &t.Day, &t.RunAt, &t.State, &t.Attempts, &t.ClaimSeq, &t.OwnerUserID, &t.Result, &t.LeaseExpiresAt, &submitUnconfirmed); err != nil {
			return nil, mapError(err)
		}
		t.SubmitUnconfirmedAt = timePtr(submitUnconfirmed)
		out = append(out, t)
	}
	return out, mapError(rows.Err())
}

// RequeueWait 把 running 退回 pending 并移到新落点，**不计尝试数**。
//
// 适用场景：窗口未开、出口限速、出口暂不可用、批处理中途中止。
// 这些等待不是"试过了没成"，若计进业务预算，一个账号可能一整天
// 只真正打过一次平台就被判 failed。
//
// result 写的是内部等待原因（wait_*），不是 signing 结论词。
// clearSubmitUnconfirmed 为真时同一语句清掉未确认标记（仅明确结论/未发出
// 请求的路径传 true；带标记的等待必须保留）。
func (r *ScheduleRepo) RequeueWait(ctx context.Context, taskID string, runAt time.Time, result string, claimSeq int, clearSubmitUnconfirmed bool) error {
	ct, err := r.db.q(ctx).Exec(ctx,
		`UPDATE sign_tasks SET state = 'pending', run_at = $2, result = $3,
		        claimed_at = NULL, lease_expires_at = NULL,
		        submit_unconfirmed_at = CASE WHEN $5 THEN NULL ELSE submit_unconfirmed_at END
		 WHERE id = $1::uuid AND state = 'running' AND claim_seq = $4`,
		taskID, runAt, result, claimSeq, clearSubmitUnconfirmed)
	if err != nil {
		return mapError(err)
	}
	if ct.RowsAffected() == 0 {
		return ErrScheduleConflict
	}
	return nil
}

// RequeueRetry 是业务失败后的退避：退回 pending、移到新落点、**计一次尝试**。
// 预算比较在 app 层（core/retry），这里只负责如实记账。
// clearSubmitUnconfirmed 同 RequeueWait。
func (r *ScheduleRepo) RequeueRetry(ctx context.Context, taskID string, runAt time.Time, result string, claimSeq int, clearSubmitUnconfirmed bool) error {
	ct, err := r.db.q(ctx).Exec(ctx,
		`UPDATE sign_tasks SET state = 'pending', run_at = $2, result = $3,
		        attempts = attempts + 1, claimed_at = NULL, lease_expires_at = NULL,
		        submit_unconfirmed_at = CASE WHEN $5 THEN NULL ELSE submit_unconfirmed_at END
		 WHERE id = $1::uuid AND state = 'running' AND claim_seq = $4`,
		taskID, runAt, result, claimSeq, clearSubmitUnconfirmed)
	if err != nil {
		return mapError(err)
	}
	if ct.RowsAffected() == 0 {
		return ErrScheduleConflict
	}
	return nil
}

// MarkSubmitUnconfirmed 以 claim_seq 栅栏写入提交未确认时刻。
// 只更新仍归本次认领持有的行；0 行报 ErrScheduleConflict（认领已丢）。
// 每次调用把时刻更新为本次提交前时刻：重发前的二次写入重置冷却起点，
// 语义是"最近一次提交结果未确认"。
func (r *ScheduleRepo) MarkSubmitUnconfirmed(ctx context.Context, taskID string, claimSeq int, at time.Time) error {
	ct, err := r.db.q(ctx).Exec(ctx,
		`UPDATE sign_tasks SET submit_unconfirmed_at = $3
		 WHERE id = $1::uuid AND state = 'running' AND claim_seq = $2`,
		taskID, claimSeq, at)
	if err != nil {
		return mapError(err)
	}
	if ct.RowsAffected() == 0 {
		return ErrScheduleConflict
	}
	return nil
}

// Rearm 把当日 failed、skipped 或等待型重扫（result=wait_target:*）行
// 重新放回队列（手动签到的重试入口）。
//
// 为什么单独一条而不是复用 Requeue*：Requeue* 只接受 running 行，
// 而手动签到遇到的是当日已落终态或等待中的行。重排不覆盖 result 之外的历史，
// attempts 保留（预算仍是当日的真实消耗，重开不退预算）；
// 等待行的 result 清空即清掉重扫计数——手动重开是一轮新的等待周期，
// 落点取调用方给的 now，退避随之清零、立即重扫。
// 状态谓词是 CAS：读到的状态到写入之间若被别人改走，回 conflict。
// 重开与 task.rearm 审计同事务；没有审计仓储即回滚——重开是受审计的动作。
func (r *ScheduleRepo) Rearm(ctx context.Context, taskID string, runAt time.Time, actor coreaudit.Actor) error {
	return r.db.InTx(ctx, func(ctx context.Context) error {
		var schoolID, fromState string
		err := r.db.q(ctx).QueryRow(ctx, `
			WITH prev AS (
			  SELECT t.id, t.state::text AS state, st.school_id::text AS school_id
			    FROM sign_tasks t
			    JOIN school_tasks st ON st.id = t.school_task_id
			   WHERE t.id = $1::uuid
			)
			UPDATE sign_tasks s
			   SET state = 'pending', run_at = $2, claimed_at = NULL,
			       lease_expires_at = NULL, result = ''
			  FROM prev
			 WHERE s.id = prev.id
			   AND (s.state IN ('failed', 'skipped')
			        OR (s.state = 'pending' AND s.result LIKE 'wait\_target:%' ESCAPE '\'))
			RETURNING prev.school_id, prev.state`, taskID, runAt).Scan(&schoolID, &fromState)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrScheduleConflict
			}
			return mapError(err)
		}
		if r.audits == nil {
			return ErrScheduleAuditMissing
		}
		_, err = r.audits.Append(ctx, coreaudit.Entry{
			TS:          runAt.UTC(),
			SchoolID:    schoolID,
			ActorUserID: actor.UserID,
			ActorRole:   actor.Role,
			ActorLabel:  actor.Label,
			Action:      coreaudit.ActionTaskRearm,
			TargetType:  "task",
			TargetID:    taskID,
			Detail:      map[string]any{"from": fromState},
		})
		return err
	})
}

// CountRunning 数当前 running 行。优雅停机与 doctor 复用；
// 词表经参数传入，不在 SQL 里写状态字面量。
func (r *ScheduleRepo) CountRunning(ctx context.Context) (int64, error) {
	return r.db.QueryInt64(ctx,
		"SELECT count(*) FROM sign_tasks WHERE state = $1", string(corestatus.TaskRunning))
}

// ReclaimExpired 把租约过期的 running 行放回 pending，并写 task.reclaim 审计。
// 每行一条审计；UPDATE 与审计同事务。上限 limit 防止一次回收过多行占住锁。
// 没有审计仓储时有行可回收即回滚；无行可回收时不需要审计。
// 落点是 now + reclaimGrace（见 WithReclaimGrace）：回收已经把行置回 pending，
// 旧持有者的 Finish 会被 claim_seq 栅栏拒掉、写不进终态；冷却只推迟
// "下一次认领"，把并发重复降级为串行重复，不会让旧持有者"先写完"。
func (r *ScheduleRepo) ReclaimExpired(ctx context.Context, now time.Time, limit int) (int64, error) {
	if limit < 1 {
		limit = 1
	}
	var n int64
	err := r.db.InTx(ctx, func(ctx context.Context) error {
		rows, err := r.db.q(ctx).Query(ctx, `
			WITH expired AS (
			  SELECT id FROM sign_tasks
			  WHERE state = 'running'
			    AND lease_expires_at IS NOT NULL
			    AND lease_expires_at <= $1
			  ORDER BY lease_expires_at
			  LIMIT $2
			  FOR UPDATE SKIP LOCKED
			)
			UPDATE sign_tasks t
			   SET state = 'pending', claimed_at = NULL,
			       lease_expires_at = NULL,
			       run_at = $1::timestamptz + make_interval(secs => $3::double precision)
			 WHERE t.id IN (SELECT id FROM expired)
			RETURNING t.id::text,
			          (SELECT st.school_id::text FROM school_tasks st
			            WHERE st.id = t.school_task_id)`, now, limit, r.reclaimGrace.Seconds())
		if err != nil {
			return mapError(err)
		}
		type expiredRow struct{ id, schoolID string }
		var out []expiredRow
		for rows.Next() {
			var it expiredRow
			if err := rows.Scan(&it.id, &it.schoolID); err != nil {
				rows.Close()
				return mapError(err)
			}
			out = append(out, it)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return mapError(err)
		}
		rows.Close()
		if len(out) > 0 && r.audits == nil {
			// 没有审计仓储就不能回收：回滚，保持行原状。
			return ErrScheduleAuditMissing
		}
		for _, it := range out {
			if _, err := r.audits.Append(ctx, coreaudit.Entry{
				TS:         now.UTC(),
				SchoolID:   it.schoolID,
				ActorLabel: "engine",
				Action:     coreaudit.ActionTaskReclaim,
				TargetType: "task",
				TargetID:   it.id,
				Detail: map[string]any{
					"reason": "lease_expired",
					// 冷却秒数入审计：事后判"这次回收之后多久被重领"
					// 要用当时的冷却值，配置会变。
					"grace_sec": int64(r.reclaimGrace.Seconds()),
				},
			}); err != nil {
				return err
			}
		}
		n = int64(len(out))
		return nil
	})
	return n, err
}

// EnabledTasks 列出全部启用任务，供日切构建。
// 学校 disabled 的任务不出现：禁校不铺新计划（D5 挡新）。
func (r *ScheduleRepo) EnabledTasks(ctx context.Context) ([]coreschedule.TaskInfo, error) {
	rows, err := r.db.q(ctx).Query(ctx,
		`SELECT st.id::text, st.school_id::text, st.name, st.enabled
		   FROM school_tasks st
		   JOIN schools sc ON sc.id = st.school_id AND sc.status = 'active'
		  WHERE st.enabled ORDER BY st.school_id, st.id`)
	if err != nil {
		return nil, mapError(err)
	}
	defer rows.Close()
	var out []coreschedule.TaskInfo
	for rows.Next() {
		var t coreschedule.TaskInfo
		if err := rows.Scan(&t.ID, &t.SchoolID, &t.Name, &t.Enabled); err != nil {
			return nil, mapError(err)
		}
		out = append(out, t)
	}
	return out, mapError(rows.Err())
}

// ResetRunning 回收无租约或租约已过期的 running 行（启动时调用）：
// 无租约的历史行立即可执行。过期租约与定时回收使用相同冷却期。
// now 来自注入时钟：过期判据与落点同源，不读库内 now()（P3-18）。
// 回收前取 pg_try_advisory_xact_lock：多实例同时启动时只有一个执行。
func (r *ScheduleRepo) ResetRunning(ctx context.Context, now time.Time) (int64, error) {
	var n int64
	err := r.db.InTx(ctx, func(ctx context.Context) error {
		var ok bool
		if err := r.db.q(ctx).QueryRow(ctx,
			"SELECT pg_try_advisory_xact_lock($1)", ResetRunningLockKey).Scan(&ok); err != nil {
			return mapError(err)
		}
		if !ok {
			// 另一实例正在回收；本次视为已完成，不重复改行。
			return nil
		}
		ct, err := r.db.q(ctx).Exec(ctx,
			`UPDATE sign_tasks SET state = 'pending', claimed_at = NULL,
			        lease_expires_at = NULL,
			        run_at = CASE WHEN lease_expires_at IS NULL THEN $1::timestamptz
			                      ELSE $1::timestamptz + make_interval(secs => $2::double precision) END
			 WHERE state = 'running'
			   AND (lease_expires_at IS NULL OR lease_expires_at <= $1)`,
			now, r.reclaimGrace.Seconds())
		if err != nil {
			return mapError(err)
		}
		count := ct.RowsAffected()
		if count > 0 {
			if r.audits == nil {
				return ErrScheduleAuditMissing
			}
			// 一次启动回收一条汇总审计：跨校动作不挂单一学校/任务。
			if _, err := r.audits.Append(ctx, coreaudit.Entry{
				TS:         now.UTC(),
				ActorLabel: "engine",
				Action:     coreaudit.ActionTaskStartupReclaim,
				TargetType: "engine",
				TargetID:   "reset_running",
				Detail: map[string]any{
					"count":     count,
					"grace_sec": int64(r.reclaimGrace.Seconds()),
					"reason":    "startup_reset",
				},
			}); err != nil {
				return err
			}
		}
		n = count
		return nil
	})
	return n, err
}

// ResetRunningLockKey 是启动回收的 advisory lock 键（ASCII "yiba"）。
// 它只防多实例同时回收；单进程是当前部署不变量。
// 导出供 e2e 验证锁确实生效；生产代码不应另用该键。
const ResetRunningLockKey int64 = 0x79696261

// EnsureTask 为手动签到建或取当日任务行。
// created=true 表示本次插入；(xmax = 0) 是 PostgreSQL 区分插入与冲突更新的惯用判据。
func (r *ScheduleRepo) EnsureTask(ctx context.Context, accountID, schoolTaskID, day string, runAt time.Time) (coreschedule.TaskRow, bool, error) {
	var t coreschedule.TaskRow
	var created bool
	var submitUnconfirmed pgtype.Timestamptz
	err := r.db.q(ctx).QueryRow(ctx,
		`INSERT INTO sign_tasks (account_id, school_task_id, day, run_at)
		 VALUES ($1::uuid, $2::uuid, $3, $4)
		 ON CONFLICT (account_id, school_task_id, day) DO UPDATE SET run_at = sign_tasks.run_at
		 RETURNING id::text, account_id::text, school_task_id::text,
		           (SELECT st.school_id::text FROM school_tasks st WHERE st.id = sign_tasks.school_task_id),
		           day::text, run_at, state::text, attempts,
		           (SELECT a.owner_user_id::text FROM accounts a WHERE a.id = sign_tasks.account_id),
		           result, submit_unconfirmed_at, (xmax = 0) AS created`,
		accountID, schoolTaskID, day, runAt).
		Scan(&t.ID, &t.AccountID, &t.SchoolTaskID, &t.SchoolID, &t.Day, &t.RunAt, &t.State, &t.Attempts, &t.OwnerUserID, &t.Result, &submitUnconfirmed, &created)
	if err != nil {
		return coreschedule.TaskRow{}, false, mapInsertForeignKey(err)
	}
	t.SubmitUnconfirmedAt = timePtr(submitUnconfirmed)
	return t, created, nil
}

// ActiveAccountByOwner 返回用户名下的生效账号（一人一号）。
// 没有生效账号时返回 errs.ErrNotFound；待审、已拒、管理员暂停与软删都不算。
// 若历史数据出现多行生效账号，取最新创建的一行：读面只需一个稳定答案。
func (r *ScheduleRepo) ActiveAccountByOwner(ctx context.Context, userID string) (coreschedule.SelfAccount, error) {
	var acct coreschedule.SelfAccount
	err := r.db.q(ctx).QueryRow(ctx,
		`SELECT id::text, school_id::text FROM accounts
		 WHERE owner_user_id = $1::uuid AND status = 'active' AND deleted_at IS NULL
		 ORDER BY created_at DESC, id DESC
		 LIMIT 1`, userID).Scan(&acct.ID, &acct.SchoolID)
	if err != nil {
		return coreschedule.SelfAccount{}, mapError(err)
	}
	return acct, nil
}

// AccountOwnerActive 报告账号属主是否为活跃未删用户。
// 形状与 ClaimDue/ActiveAccounts 的属主谓词一致：users.status='active'
// 且 deleted_at IS NULL。账号自身的 active 判据不在这里——入口层
// 已按账号状态回 409，本查询只管属主。账号不存在同样回 false。
func (r *ScheduleRepo) AccountOwnerActive(ctx context.Context, accountID string) (bool, error) {
	var ok bool
	err := r.db.q(ctx).QueryRow(ctx, `
		SELECT EXISTS (
		    SELECT 1 FROM accounts a
		      JOIN users u ON u.id = a.owner_user_id
		     WHERE a.id = $1::uuid AND u.status = 'active' AND u.deleted_at IS NULL)`,
		accountID).Scan(&ok)
	if err != nil {
		return false, mapError(err)
	}
	return ok, nil
}

// DayTaskRows 返回账号当日已有任务行的启用任务与台账计划时刻。
// 排序即用户自选读面的选法：未了结（pending/running）优先，其次 run_at，
// 最后任务名与任务 ID——第一行就是该账号当日最早要执行的任务。
// 零行是正常结论（当日还没建计划），返回空列表与 nil。
func (r *ScheduleRepo) DayTaskRows(ctx context.Context, accountID, day string) ([]coreschedule.SelfTask, error) {
	rows, err := r.db.q(ctx).Query(ctx, `
		SELECT s.school_task_id::text, s.run_at
		  FROM sign_tasks s
		  JOIN school_tasks st ON st.id = s.school_task_id AND st.enabled
		  JOIN accounts a ON a.id = s.account_id
		 WHERE s.account_id = $1::uuid AND s.day = $2::date
		   AND a.status = 'active' AND a.deleted_at IS NULL
		 ORDER BY (s.state IN ('pending', 'running')) DESC, s.run_at, st.name, st.id`,
		accountID, day)
	if err != nil {
		return nil, mapError(err)
	}
	defer rows.Close()
	var out []coreschedule.SelfTask
	for rows.Next() {
		var t coreschedule.SelfTask
		if err := rows.Scan(&t.SchoolTaskID, &t.RunAt); err != nil {
			return nil, mapError(err)
		}
		out = append(out, t)
	}
	return out, mapError(rows.Err())
}

// DayTasks 返回账号当日已有任务行的启用任务 ID（按名称序）。
// 只算启用任务：停用任务的行永远不会被 ClaimDue 认领，
// 拿它当手动签到的目标只会入队一条死行。
// **不按学校状态过滤**（D5 挡新不挡旧）：禁校前已铺的行照常可手动签到。
// 零行是正常结论（当日还没建计划），返回空列表与 nil。
func (r *ScheduleRepo) DayTasks(ctx context.Context, accountID, day string) ([]string, error) {
	return r.taskIDs(ctx, `
		SELECT st.id::text
		  FROM sign_tasks s
		  JOIN school_tasks st ON st.id = s.school_task_id AND st.enabled
		  JOIN accounts a ON a.id = s.account_id
		 WHERE s.account_id = $1::uuid AND s.day = $2::date
		   AND a.status = 'active' AND a.deleted_at IS NULL
		 ORDER BY st.name, st.id`, accountID, day)
}

// HasSuccessOn 判账号在业务日 day 是否已有 success 行（决策 2A）。
//
// 只认 state='success'。skipped 是"今天不做"的明确结论，failed 是失败，
// 两者都不是成功，不能拦住同账号同日的兄弟任务。already_done 在 worker
// 落库时写的就是 success，因此自然计入。
// 索引走 uq_sign_tasks_account_task_day 的 account_id 前导列，
// 与 00032 的 day/state 索引组合即可，无需新增迁移。
func (r *ScheduleRepo) HasSuccessOn(ctx context.Context, accountID, day string) (bool, error) {
	var ok bool
	err := r.db.q(ctx).QueryRow(ctx, `
		SELECT EXISTS (
		    SELECT 1 FROM sign_tasks
		     WHERE account_id = $1::uuid AND day = $2::date AND state = 'success'
		)`, accountID, day).Scan(&ok)
	if err != nil {
		return false, mapError(err)
	}
	return ok, nil
}

// AccountEnabledTasks 返回账号所属学校的全部启用任务 ID（按名称序）。
// 零行表示账号不可用（停用、软删、不存在）、学校 disabled 或学校没有
// 启用任务；调用方对两者都给 404，故不再区分。
// 学校 disabled 时为空：手动签到不得为禁校新建任务行（D5 挡新）。
func (r *ScheduleRepo) AccountEnabledTasks(ctx context.Context, accountID string) ([]string, error) {
	return r.taskIDs(ctx, `
		SELECT st.id::text FROM accounts a
		  JOIN school_tasks st ON st.school_id = a.school_id AND st.enabled
		  JOIN schools sc ON sc.id = a.school_id AND sc.status = 'active'
		 WHERE a.id = $1::uuid AND a.status = 'active' AND a.deleted_at IS NULL
		 ORDER BY st.name, st.id`, accountID)
}

// AccountSignHistory 返回账号在 today 之前的签到历史。
//
// 口径（与 worker 放弃行的现场一致）：
//   - 历史只覆盖保留窗口（sign_tasks 保留 90 天）内、today 之前的行；
//     更早的行已被清理，查不到不等于没发生过。
//   - lastSuccess：today 之前最近一次 success 的日期；窗口内从未成功返回空串；
//   - failedDays：自那次成功之后、today 之前落在 failed 的天数。
//
// 空串由调用方写成 never：语义是"保留窗口内无成功"，
// 不是"账号历史上从未成功"。
// 一校多任务会让同一天出现多行，故按 day 去重计数（DISTINCT）。
// 只读单行聚合，不加锁；失败时调用方降级为"历史不可用"。
func (r *ScheduleRepo) AccountSignHistory(ctx context.Context, accountID, today string) (string, int, error) {
	row := r.db.q(ctx).QueryRow(ctx, `
		WITH last_ok AS (
		    SELECT max(day) AS day
		      FROM sign_tasks
		     WHERE account_id = $1::uuid AND state = 'success' AND day < $2::date
		)
		SELECT coalesce((SELECT day::text FROM last_ok), ''),
		       (SELECT count(DISTINCT t.day)::int
		          FROM sign_tasks t
		         WHERE t.account_id = $1::uuid AND t.state = 'failed'
		           AND t.day < $2::date
		           AND t.day > coalesce((SELECT day FROM last_ok), DATE '0001-01-01'))`,
		accountID, today)
	var last string
	var failedDays int
	if err := row.Scan(&last, &failedDays); err != nil {
		return "", 0, mapError(err)
	}
	return last, failedDays, nil
}

// AnalyzeSignTasks 刷新 sign_tasks 的统计信息（P0-3）。
//
// 迁移 00032 已把该表的 autovacuum analyze 阈值收到 500 行 / 1%；
// 日切构建铺完当日后主动 ANALYZE 一次，让新行的分布立刻进入计划。
// 失败由调用方决定是否致命：日切只记 Warn，不阻断已落库的计划行。
func (r *ScheduleRepo) AnalyzeSignTasks(ctx context.Context) error {
	if _, err := r.db.q(ctx).Exec(ctx, "ANALYZE sign_tasks"); err != nil {
		return mapError(err)
	}
	return nil
}

// DayOutcomeCounts 汇总某业务日的任务行状态与失败分布。
//
// 口径：
//   - 按 sign_tasks 任务行计数，不做账号去重（同账号多任务即多行）；
//   - Pending 含 pending 与 running：两者都还没有当日结论；
//   - FailedByOutcome 只收 state='failed' 行的 result 原值；空串保留，
//     由 app 层归入 unknown（本层不替调用方造词）。
//
// 一条 GROUP BY 查询，Go 内累加：结果行数 = 状态×结果组合数，
// 远小于任务行数。按日过滤走 day 列，别的业务日不计。
// day 当前无单列索引：每日一次聚合，规模增长后再评估。
func (r *ScheduleRepo) DayOutcomeCounts(ctx context.Context, day string) (coreschedule.DayOutcomeCounts, error) {
	rows, err := r.db.q(ctx).Query(ctx,
		`SELECT state::text, result, count(*)::int
		   FROM sign_tasks
		  WHERE day = $1::date
		  GROUP BY state, result`, day)
	if err != nil {
		return coreschedule.DayOutcomeCounts{}, mapError(err)
	}
	defer rows.Close()
	var counts coreschedule.DayOutcomeCounts
	for rows.Next() {
		var state, result string
		var n int
		if err := rows.Scan(&state, &result, &n); err != nil {
			return coreschedule.DayOutcomeCounts{}, mapError(err)
		}
		// Total 数全部行：即使状态词表将来扩展，总数也不缺口。
		counts.Total += n
		switch corestatus.TaskState(state) {
		case corestatus.TaskSuccess:
			counts.Success += n
		case corestatus.TaskFailed:
			counts.Failed += n
			if counts.FailedByOutcome == nil {
				counts.FailedByOutcome = map[string]int{}
			}
			counts.FailedByOutcome[result] += n
		case corestatus.TaskSkipped:
			counts.Skipped += n
		case corestatus.TaskPending, corestatus.TaskRunning:
			counts.Pending += n
		}
	}
	return counts, mapError(rows.Err())
}

// taskIDs 执行一个返回任务 ID 列表的查询。
// 零行不是错误：清单类查询的空结果由调用方按业务解释。
func (r *ScheduleRepo) taskIDs(ctx context.Context, query string, args ...any) ([]string, error) {
	rows, err := r.db.q(ctx).Query(ctx, query, args...)
	if err != nil {
		return nil, mapError(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, mapError(err)
		}
		out = append(out, id)
	}
	return out, mapError(rows.Err())
}
