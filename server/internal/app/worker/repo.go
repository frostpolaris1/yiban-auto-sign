// Package worker 实现签到执行循环。
//
// # 功能
// 认领到期任务、按窗口与限速执行、按结论落终态或退避重排；
// 启动时回收上次崩溃遗留的 running 行；提供手动签到的入队入口。
// 本包**不**直接发 HTTP 请求（经 signing 契约）、**不**写 SQL。
//
// # 归属
// app 层用例。端口见本文件，存储实现见 adapters/pg，执行实现见 signing。
//
// # 复用
// Service、Deps、Request；端口 Store、Credentials、Signer、Egress、Limiter；
// EngineState（执行监控的进程时刻，Loop 写、入口层读）。
//
// # 口径
// 每账号串行：认领 SQL 排除已有 running 的账号，库层唯一索引是最终兜底。
// 窗口由 core/window 判定：关窗落 skipped(window_closed)，提前到点退回等待。
// 重试预算与落点来自 core/retry：不越窗，尾段放不下即失败。
// 状态词表只认 core/status；结论词表只认 signing/contract。
package worker

import (
	"context"
	"log/slog"
	"time"

	appaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/audit"
	coreclock "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	coreegress "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/egress"
	corenotify "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/notify"
	coreschedule "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/schedule"
	corestatus "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/status"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/signing/contract"
)

// TaskPicker 从当日多个等价候选任务里选一个。
// 实现必须能返回入参里的某个成员；空切片不会被调用。
// 生产用 crypto/rand 均匀选，测试注入固定序列。
type TaskPicker interface {
	Pick(candidates []string) string
}

// DayOutcomeCounts 是一个业务日的任务行汇总。
//
// 类型本体在 core/schedule：adapters/pg 实现 Store 端口时需要引用它，
// 而 adapters 不得反向依赖 app。
// 口径：按 sign_tasks 任务行计数，不做账号去重；Pending 含 pending 与
// running；FailedByOutcome 只含 failed 行的 result 原值，空串归 unknown
// 由 app 层处理。
type DayOutcomeCounts = coreschedule.DayOutcomeCounts

// Store 是任务队列的存储端口。
type Store interface {
	// ClaimDue 认领到期任务并推进到 running（单语句 CAS）。
	// 租约由仓储写入 lease_expires_at；过期的 running 由 ReclaimExpired 回收。
	// day 是当前业务日：只领 day >= 今天的行，跨日 pending 行不再执行（P1-6）。
	ClaimDue(ctx context.Context, now time.Time, day string, limit int) ([]coreschedule.TaskRow, error)
	// ReclaimExpired 把租约过期的 running 行放回 pending，并写 task.reclaim 审计。
	ReclaimExpired(ctx context.Context, now time.Time, limit int) (int64, error)
	// Finish 把 running 行落终态。clearSubmitUnconfirmed 为真时同一语句
	// 清掉未确认提交标记（只在提供方确认成功或明确未受理/已签时传）。
	Finish(ctx context.Context, accountID, schoolTaskID, day string, state corestatus.TaskState, result string, claimSeq int, now time.Time, clearSubmitUnconfirmed bool) error
	// FinishCredentialInvalid 把 running 行落 failed(taskResult)，
	// 并在同一事务里把 active 账号改为 credential_error 且写引擎审计。
	// taskResult 正常为 credential_invalid；带未确认标记的终态由调用方
	// 传 submit_unconfirmed。账号已非 active 时保持原状：不改状态，也不写审计。
	FinishCredentialInvalid(ctx context.Context, schoolID, accountID, schoolTaskID, day, taskResult string, claimSeq int, now time.Time, clearSubmitUnconfirmed bool) error
	// RequeueWait 是"等待型"重排：窗口未开、限速、出口不可用、
	// 批处理中止。**不计业务尝试数**——等待不是一次失败的尝试。
	// clearSubmitUnconfirmed 为真时同一语句清掉未确认提交标记。
	RequeueWait(ctx context.Context, taskID string, runAt time.Time, result string, claimSeq int, clearSubmitUnconfirmed bool) error
	// RequeueRetry 是业务失败后的退避：计一次尝试数。
	RequeueRetry(ctx context.Context, taskID string, runAt time.Time, result string, claimSeq int, clearSubmitUnconfirmed bool) error
	// MarkSubmitUnconfirmed 以 claim_seq 栅栏写入提交未确认时刻。
	// 提交类外部请求发出前调用；写失败不得发出请求。
	// 每次调用把时刻更新为本次提交前时刻（重发前再次写入重置冷却起点）。
	MarkSubmitUnconfirmed(ctx context.Context, taskID string, claimSeq int, at time.Time) error
	// Rearm 把当日 failed、skipped 或等待型重扫行放回队列（手动签到的重试入口）。
	// 等待行重开即清退避：落点取调用方时刻，重扫计数随 result 清空。
	// 同一事务里写 task.rearm 审计；actor 是发起手动签到的会话主体。
	Rearm(ctx context.Context, taskID string, runAt time.Time, actor appaudit.Actor) error
	// ResetRunning 回收无租约或租约已过期的 running 行（启动时调用）。
	// now 是注入时钟的当前时刻：落点与过期判据都用它，不读库内 now()。
	// 仓储带 advisory lock：多实例同时启动时只有一个执行。
	ResetRunning(ctx context.Context, now time.Time) (int64, error)
	// CountRunning 数当前 running 行。优雅停机用它报在飞清零。
	CountRunning(ctx context.Context) (int64, error)
	// GetWindow 取任务当日窗口；无缓存返回 errs.ErrNotFound。
	GetWindow(ctx context.Context, schoolTaskID, day string) (coreschedule.WindowRecord, error)
	// EnsureTask 为手动签到建或取当日任务行；created 表示本次插入。
	EnsureTask(ctx context.Context, accountID, schoolTaskID, day string, runAt time.Time) (coreschedule.TaskRow, bool, error)
	// DayTasks 返回账号当日已有 sign_tasks 行的启用任务 ID。
	// 只算启用任务：停用任务的行永远不会被认领。
	DayTasks(ctx context.Context, accountID, day string) ([]string, error)
	// HasSuccessOn 判账号在业务日 day 是否已有 success 行（决策 2A：
	// 同账号同日任一任务成功即视为今日已签到，兄弟任务不再认领）。
	// 只认 state='success'：skipped 是一次明确的"今天不做"，不算成功，
	// 不拦兄弟任务；failed 同理。already_done 由 worker 落 state=success，
	// 因此也算成功。
	HasSuccessOn(ctx context.Context, accountID, day string) (bool, error)
	// AccountOwnerActive 报告账号属主是否 active 且未软删。
	// 手动入队的前置门：判据与认领 SQL 的属主谓词同形，入队面与认领面
	// 不各写一套停用条件。门与建行之间的窄窗由认领面兜住——停用期间
	// 已铺的 pending 行不会被领取。
	// 账号自身的状态判据不在这里：入口层按账号状态回 409。
	AccountOwnerActive(ctx context.Context, accountID string) (bool, error)
	// EnabledTasks 返回账号所属学校的全部启用任务 ID。
	// 账号不可用（停用、软删、不存在）返回 errs.ErrNotFound。
	AccountEnabledTasks(ctx context.Context, accountID string) ([]string, error)
	// AccountSignHistory 返回账号在 today 之前的签到历史，供放弃行现场使用。
	// 历史只覆盖保留窗口（sign_tasks 保留 90 天）内、today 之前的行：
	// 窗口内无成功即返回空串（放弃行写 never），不是"账号历史上从未成功"。
	// lastSuccess 是最近一次 success 的日期（YYYY-MM-DD）。
	// failedDays 是自那次成功之后（不含 today）落在 failed 的天数。
	// 只读、无副作用：调用方失败时降级为"历史不可用"，不得影响签到结论。
	AccountSignHistory(ctx context.Context, accountID, today string) (lastSuccess string, failedDays int, err error)
	// DayOutcomeCounts 汇总某业务日的任务行状态与失败分布。
	// 任务行口径：按 sign_tasks 行计数，不做账号去重。
	// Pending 含 pending 与 running；FailedByOutcome 只含 failed 行的
	// result 原值，空串保留，由 app 层归入 unknown。
	DayOutcomeCounts(ctx context.Context, day string) (DayOutcomeCounts, error)
}

// Credentials 取一次调用内有效的账号凭据。
//
// KID 是当前凭据密钥的单向指纹：放弃行用它自证"我方解密密文正常、
// 是平台拒绝了这组凭据"，不必再靠备份取证（2026-11-03 排查成本）。
// 空串表示未装配密钥面，日志不带该字段。
type Credentials interface {
	Credential(ctx context.Context, accountID string) (contract.Credential, error)
	KID() string
}

// Signer 是 signing 契约的执行子集。
type Signer interface {
	DiscoverTargets(ctx context.Context, req contract.DiscoverRequest) ([]contract.Target, error)
	Sign(ctx context.Context, req contract.SignRequest) (contract.Result, error)
}

// Egress 返回账号的粘性出口。
type Egress interface {
	Assign(ctx context.Context, accountID string) (coreegress.Record, error)
}

// RateGate 是每出口 GCRA 的取额接口（实现为 core/rate.Limiter）。
type RateGate interface {
	Admit(egress string, now time.Time) bool
	RetryAfter(egress string, now time.Time) time.Duration
}

// SettleObserver 记录一次结算的结论与耗时（实现为 adapters/metrics，
// 经 assembly 注入；本包不 import prometheus）。outcome 取 contract.Outcome
// 词面值；dur 为该次尝试总耗时，凭据读取即失败的面传 0（与 finishFailed 同口径）。
// 词表内终态全记：settleOutcome 之外，凭据读取失败与宿主自产 photo_missing
// 两处直达路径同样记账；关窗（window_closed）与定位越界
// （location_out_of_range）不是 Outcome 词，不进本族。
// 为 nil 时不记录，现行为不变。
type SettleObserver interface {
	ObserveSettle(outcome string, dur time.Duration)
}

// LocationSource 解析账号的定位策略（实现为 app/location.Service）。
// 为 nil 时 SignRequest 恒用 LocationAuto：未装配定位面就保持现行为。
type LocationSource interface {
	Resolve(ctx context.Context, accountID string) (contract.Location, error)
}

// PhotoSource 为一次尝试选一张图片（实现为 app/photos.Service）。
// ownerUserID 来自任务行的账号属主；attemptID 决定确定性的选图轮换。
// 为 nil 时等同空图库：要求图片的目标按 photo_missing 处理（fail-closed）。
type PhotoSource interface {
	PickForAttempt(ctx context.Context, ownerUserID, attemptID string) (contract.ImageRef, bool, error)
}

// Notifier 是任务事件的发布端口（实现为 app/events.Broker 的适配器）。
// kind 取 app/events 的 Type 词表。为 nil 时不发布，现行为不变。
// 实现必须不阻塞；实现 panic 视为发布失败，只丢事件（见 notify）。
type Notifier interface {
	TaskEvent(ctx context.Context, schoolID, taskID, day string, kind string, payload map[string]any)
}

// Alerts 是通知投递端口（实现为 app/notify.Dispatcher）。
// 为 nil 时不投递，现行为不变；实现失败或 panic 只记日志，不改结算返回。
// 事件类型来自 core/notify：适配器因此无须导入 app 层。
type Alerts interface {
	Dispatch(ctx context.Context, event corenotify.Event) error
	DispatchUserFailure(ctx context.Context, failure corenotify.UserFailure) error
}

// Deps 是执行循环的依赖。Locations 与 Photos 可为 nil：
// 缺哪个端口就退回哪个面的现行为（LocationAuto、无图注入）。
// Notifier 可为 nil：缺端口就不发事件。
// Alerts 可为 nil：缺端口就不投递通知。
// Logger 可为 nil：用 slog.Default。结论原因进日志，见 logOutcome。
// Picker 可为 nil：手动签到多候选时用缺省随机源；测试可注入固定序列。
// Paused 是全局暂停门（批 3a）：**必填**，装配缺失即构造失败——
// 急停面缺失不得静默读成「不暂停」放行认领。
type Deps struct {
	Store   Store
	Creds   Credentials
	Signer  Signer
	Egress  Egress
	Limiter RateGate
	// Settle 可为 nil：缺端口就不记录结算埋点（/metrics 观测面）。
	Settle SettleObserver
	// ObserveBatch 记录每批 Step 的耗时与满批标记（dur, full）。
	// 为 nil 时不记录；仅在成功认领到非空批次后记账，暂停/空批不记。
	ObserveBatch func(time.Duration, bool)
	Clock        coreclock.Clock
	Location     *time.Location
	Locations    LocationSource
	Photos       PhotoSource
	Notifier     Notifier
	Alerts       Alerts
	Picker       TaskPicker
	Logger       *slog.Logger
	// Paused 查询全局暂停开关（settings 行 engine.paused 的覆盖链生效值）。
	// true 时 Step 整轮不动：不认领、不回收；查询故障原样上抛——
	// 故障不是「未暂停」，急停面在故障时不得误放行。
	Paused func(ctx context.Context) (bool, error)
	// AttemptBudget 是一次真实尝试（发现＋提交）的总截止时间。
	// 端口层零值不设上限，保持引入预算前的行为：此时卡住的提供方会一直
	// 持住租约，直到回收器把行放回队列——而回收后同一账号能被第二个执行体
	// 再认领，库层唯一索引挡不住（它只盖 state='running'）。
	// 线上装配不传零：assembly.workerAttemptBudget 在配置为 0 时派生
	// 0.8×租约；非零值必须小于租约（config.LoadFrom 校验）。运行面还会
	// 用认领租约的剩余时间封顶（effectiveAttemptBudget），覆盖"预算从
	// 凭据就绪起算、租约从认领起算"的时间差。预算先到期，本次尝试由
	// 自己结算，回收器找不到过期行，同账号双跑因此不会出现。
	AttemptBudget time.Duration
	// SubmitReconcileCooldown 是未确认提交在发现面显示未签后允许重发前的
	// 最小等待（YIBAN_TASK_SUBMIT_RECONCILE_COOLDOWN_SEC，默认 60s）。
	// 以行上的 submit_unconfirmed_at 为起点；0 表示不等待立即重发。
	SubmitReconcileCooldown time.Duration
}
