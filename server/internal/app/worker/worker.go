package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	appcore "github.com/frostpolaris1/yiban-auto-sign/server/internal/app"
	appaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/audit"
	appevents "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/events"
	corediagnostic "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/diagnostic"
	coreerrs "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/errs"
	corelocation "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/location"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/logfield"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/mask"
	corenotify "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/notify"
	coreretry "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/retry"
	coreschedule "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/schedule"
	corestatus "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/status"
	corewindow "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/window"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/signing/contract"
)

// 四个手动签到的结论错误。
// 用包级哨兵而不是每次新建：入口层按 errors.Is 判定，错误码稳定。
var (
	// ErrSignRunning 表示该账号当日任务正在执行。
	ErrSignRunning = coreerrs.New(coreerrs.CodeSignRunning, "sign is already running")
	// ErrAlreadySigned 表示该账号当日任务已有结论。
	ErrAlreadySigned = coreerrs.New(coreerrs.CodeAlreadySigned, "already signed")
	// ErrWindowClosed 表示窗口已关闭。
	ErrWindowClosed = coreerrs.New(coreerrs.CodeWindowClosed, "window is closed")
	// ErrPaused 表示全局急停生效：手动签到不再静默排队。
	// 急停语义与执行面一致——暂停期间不产生任何平台动作或队列变化。
	// 线缆 code 沿用 capacity_exceeded，入口层映射 503。
	ErrPaused = coreerrs.NewPaused()
	// ErrOwnerInactive 表示账号属主已停用或已软删：手动签到不再入队。
	// 认领面已按同一属主谓词过滤（pg.ScheduleRepo.ClaimDue），入队若放行
	// 只留下一条停用期间领不到的 pending 行，还给操作者一个 202 的空头承诺。
	// 用通用 conflict 码：入口层映射 409，与「账号非 active」同形。
	ErrOwnerInactive = coreerrs.New(coreerrs.CodeConflict, "account owner is not active")
)

// 内部等待原因（写入 sign_tasks.result）。
//
// 这些词**不是** signing 结论词：它们描述"还没真正试过"的原因，
// 入口层与统计不得把 wait_* 当作业务结论。真正的业务结论一律取
// contract.Outcome 的词面值。前缀 wait_ 就是给读库的人一个直观分界。
const (
	waitWindowOpen    = "wait_window_open"    // 窗口未开（已知窗口，退回起点）
	waitWindowMissing = "wait_window_missing" // 当日窗口尚未发现（定时再看）
	waitRate          = "wait_rate"           // 出口限速未放行
	waitSubmitConfirm = "wait_submit_confirm" // 提交结果未确认，等待对账
	waitEgress        = "wait_egress"         // 出口不可用（无可用出口或分配失败）
	waitBatchAborted  = "wait_batch_aborted"  // 本行前置步骤遇基础设施失败，退回队列
	waitLeaseSpent    = "wait_lease_spent"    // 认领租约已被前置阶段耗尽，未发平台请求
	// submitUnconfirmedResult 是带未确认提交标记的终态任务的结果词。
	// 它是终态事实说明（优先于通用 unknown），不是等待词：读库的人看到它
	// 就知道这次失败/跳过背后至少有一次提交结果未知，应到平台核对后再决定
	// 是否手动重试。标记本身保留在 submit_unconfirmed_at 列。
	submitUnconfirmedResult = "submit_unconfirmed"
	windowMissingRetry      = 10 * time.Minute // 窗口未发现时的重试间隔
	// requeueBackoff 是未提交失败退回队列的最小等待：DB 故障期不让同一行
	// 每 2 秒热循环重领（P1-5）。
	requeueBackoff = 30 * time.Second
	// reclaimBatch 是每 tick 回收过期租约的上限。
	reclaimBatch = 100
)

// locationOutOfRange 是宿主自产的确定性结论词（与 window_closed 同形）：
// 固定点落在目标围栏外且无原因说明。它不在 contract.Outcome 词表内——
// 提供方永不返回它；确定结论不退避，落 skipped 档。
const locationOutOfRange = "location_out_of_range" // 与 core/errs.CodeLocationOutside 同词：宿主自产结论，不经 contract.Outcome。

// 对账结构化日志事件（I7）：进入对账、冷却后重发、确认后清除各一条。
const (
	eventReconcileEnter   = "worker.submit_reconcile.enter"
	eventReconcileResend  = "worker.submit_reconcile.resend"
	eventReconcileCleared = "worker.submit_reconcile.cleared"
)

// attemptBudgetReason 是一次尝试被自己的总预算截断时的日志原因。
// 结论词仍是 transient（可重试面）：提供方没给出业务结论，只是没能及时答。
// 必须与"基础设施故障"分开记：后者上抛退回队列、不计尝试数，
// 前者是一次真实尝试的失败，要按预算计数，否则卡死的行会每轮重撞。
const attemptBudgetReason = "attempt_budget_exceeded"

// Service 是执行循环服务。
type Service struct {
	deps Deps
	log  *slog.Logger

	// summaryMu 只保护 lastDay 状态。汇总查询在锁外执行：
	// Step 生产上串行，锁的职责仅是"同一进程同一业务日只汇总一次"。
	summaryMu sync.Mutex
	// lastDay 是进程最近一次见过的业务日（YYYY-MM-DD，上海时区）。
	// 空串表示进程尚未跑过 Step：首跑汇总前一日。
	lastDay string
}

// NewService 构造服务。缺依赖即失败。
func NewService(deps Deps) (*Service, error) {
	if deps.Store == nil {
		return nil, errors.New("worker: nil store")
	}
	if deps.Creds == nil {
		return nil, errors.New("worker: nil credentials")
	}
	if deps.Signer == nil {
		return nil, errors.New("worker: nil signer")
	}
	if deps.Egress == nil {
		return nil, errors.New("worker: nil egress")
	}
	if deps.Limiter == nil {
		return nil, errors.New("worker: nil limiter")
	}
	if deps.Clock == nil {
		return nil, errors.New("worker: nil clock")
	}
	if deps.Location == nil {
		return nil, errors.New("worker: nil location")
	}
	if deps.Paused == nil {
		// 全局暂停门（3a）是必填端口：装配缺失是编程错误，
		// 失败关闭——急停面缺失不得静默读成「不暂停」放行认领。
		return nil, errors.New("worker: nil pause gate")
	}
	log := deps.Logger
	if log == nil {
		log = slog.Default()
	}
	if deps.Picker == nil {
		deps.Picker = randomTaskPicker{}
	}
	return &Service{deps: deps, log: log}, nil
}

// Recover 回收无租约或租约已过期的 running 行；返回回收数。进程启动时调用一次。
//
// 单进程是明文不变量：启动瞬间仍为 running 的行必然来自上次崩溃，
// 它们不会再有人收尾，必须放回队列。
func (s *Service) Recover(ctx context.Context) (int64, error) {
	return s.deps.Store.ResetRunning(ctx, s.deps.Clock.Now())
}

// CountRunning 数当前 running 行。优雅停机用它报在飞清零。
func (s *Service) CountRunning(ctx context.Context) (int64, error) {
	return s.deps.Store.CountRunning(ctx)
}

// Step 认领并执行至多 limit 个到期任务，返回处理数。
//
// 批内并行：认领上限就是并发口径。装配层把 YIBAN_WORKERS 同时用作
// 认领上限与计划的并发通道数，执行再串行就等于实际吞吐只有容量的 1/W
// （审计 P2-10：容量是按并行算的，执行却是串行）。
// 每账号至多一行在批内，故并行不破坏"同账号串行"（由认领 SQL 保证）。
//
// 全局暂停门（3a）最先判定：engine.paused 生效时本轮不回收租约、
// 不认领；唯一的例外是只读的轮末汇总——它每业务日一次，暂停期间
// 也要把上一日结果记下来（P3-22），否则跨日暂停会让汇总一直缺到恢复。
// 已到期的租约在恢复后仍会被回收（到期判据是绝对时刻，不依赖本轮执行）。
// 暂停查询故障原样上抛、本轮不认领：故障不是「未暂停」，
// 与 timepref「故障不是关闭」同口径（急停方向保守一致）。
//
// 两类失败要分清：
//   - 业务结论（成功/跳过/失败）由 settleOutcome 落状态，Step 返回 nil；
//   - 基础设施失败（库、网络、取消）上抛第一条；**该行若尚未提交签到
//     就退回队列**，否则它停在 running 上，该账号当天再也领不到新任务。
//     已提交的行不退回：可能已在平台侧生效。
func (s *Service) Step(ctx context.Context, limit int) (int, error) {
	var batchStart time.Time
	if s.deps.ObserveBatch != nil {
		// 只装观测端口时在入口取时钟起点，避免无端口时多读一次时钟。
		batchStart = s.deps.Clock.Now()
	}
	if limit < 1 {
		limit = 1
	}
	paused, err := s.deps.Paused(ctx)
	if err != nil {
		return 0, err
	}
	now := s.deps.Clock.Now()
	// 轮末汇总：进程跨业务日时把上一日的任务结果记成一行日志。
	// 只读、失败不改变 Step 与签到结论；暂停轮也照跑（P3-22）。
	s.summarizePreviousDay(ctx, now, paused)
	if paused {
		return 0, nil
	}
	today := now.In(s.deps.Location).Format(dayLayout)
	// 先回收租约过期的行：崩溃或收尾失败留下的 running 不得跨 tick 卡住账号。
	if reclaimed, err := s.deps.Store.ReclaimExpired(ctx, now, reclaimBatch); err != nil {
		// 运行期必须可见：回收失败会让认领永久不可达，进程却看着健康。
		s.log.Error("worker: reclaim expired leases failed", logfield.KeyError, err.Error())
		return 0, err
	} else if reclaimed > 0 {
		s.log.Warn("worker: reclaimed expired task leases", logfield.KeyCount, reclaimed)
	}
	tasks, err := s.deps.Store.ClaimDue(ctx, now, today, limit)
	if err != nil {
		return 0, err
	}
	if len(tasks) == 0 {
		return 0, nil
	}
	if s.deps.ObserveBatch != nil {
		full := len(tasks) == limit
		// 延后到本批结算完成（含错误返回）只记一笔；未认领到批次不记。
		defer func() {
			s.deps.ObserveBatch(s.deps.Clock.Now().Sub(batchStart), full)
		}()
	}
	// 结果按任务下标写：每个协程只碰自己那一格，不需要额外加锁。
	type outcome struct {
		submitted bool
		err       error
	}
	outcomes := make([]outcome, len(tasks))
	var group errgroup.Group
	for i := range tasks {
		i := i
		group.Go(func() error {
			outcomes[i].submitted, outcomes[i].err = s.execute(ctx, tasks[i])
			return nil
		})
	}
	// Wait 恒为 nil：每个协程自己收住错误，按行结算。
	_ = group.Wait()

	processed := 0
	var firstErr error
	for i, res := range outcomes {
		if res.err == nil {
			processed++
			continue
		}
		if firstErr == nil {
			firstErr = res.err
		}
		if !res.submitted {
			// 退回用 WithoutCancel：即使 ctx 已取消，队列也必须被修好，
			// 否则这一行停在 running 到重启。
			// 落点取 max(原 run_at, now+最小退避)：持续故障不得每 tick
			// 热循环重领同一行（P1-5）。
			releaseCtx := context.WithoutCancel(ctx)
			runAt := requeueRunAt(tasks[i].RunAt, s.deps.Clock.Now())
			if releaseErr := s.requeueWait(releaseCtx, tasks[i], runAt, waitBatchAborted, false); releaseErr != nil {
				// 退回失败优先上报：队列卡死比单次执行失败更严重。
				// 其后的未提交行不再逐行退回：它们停在 running，
				// 由租约到期后的回收器（ReclaimExpired）放回队列。
				return processed, releaseErr
			}
		}
		s.logSettlementError(res.err)
	}
	return processed, firstErr
}

// logSettlementError 让栅栏拒绝在运行期可见。
// 冲突表示本次认领已被回收或接线丢失；只记这一类，避免每 tick 刷日志。
func (s *Service) logSettlementError(err error) {
	if err == nil {
		return
	}
	if coreerrs.From(err).Code == coreerrs.CodeConflict {
		s.log.Error("worker: settlement rejected by the claim fence", logfield.KeyError, err.Error())
	}
}

// requeueRunAt 返回未提交失败退回队列的落点：max(原 run_at, now+最小退避)。
// 原落点更晚时保留原落点，不把已排定的等待提前。
func requeueRunAt(original, now time.Time) time.Time {
	next := now.Add(requeueBackoff)
	if next.After(original) {
		return next
	}
	return original
}

// execute 执行一个已认领任务。返回 error 仅表示基础设施失败。
//
// 顺序不是随意的：
//  1. 窗口判定最先——关窗后一个请求都不该发；
//  2. 出口与限速在凭据之前——拿不到额度就不必解密口令；
//  3. 凭据、发现、提交构成一次真实尝试，结论交给 settleOutcome。
//
// 未确认提交（submit_unconfirmed_at 非空）的认领进入对账模式：先发现核对，
// 已签即成功并清除；未签且冷却已过才重发一次（重发前再次落标记）；
// 冷却未到只按剩余冷却等待；发现失败/无法判断按 unknown 预算重试。
// 提交类请求（Sign）发出前一律先以 claim_seq 栅栏写入未确认标记；
// 写入失败不发送请求，按瞬时失败重试。
func (s *Service) execute(ctx context.Context, task corescheduleTask) (bool, error) {
	hadMarker := task.SubmitUnconfirmedAt != nil
	if hadMarker {
		s.logReconcile(ctx, task, eventReconcileEnter)
	}
	windowRecord, err := s.deps.Store.GetWindow(ctx, task.SchoolTaskID, task.Day)
	if err != nil {
		if isNotFound(err) {
			// 窗口尚未发现不是结论：10 分钟后再看。若当日始终没有窗口，
			// 行会保持 pending 到下一个业务日，由日切逻辑（P4-F）清理。
			return false, s.requeueWait(ctx, task, s.deps.Clock.Now().Add(windowMissingRetry), waitWindowMissing, false)
		}
		return false, err
	}
	win := corewindow.Window{Start: windowRecord.Start, End: windowRecord.End}
	now := s.deps.Clock.Now()

	if win.Closed(now) {
		// 关窗落终态：skipped 表示"有结论、今日不再动"，与 failed 区分。
		return false, s.finish(ctx, task, corestatus.TaskSkipped, "window_closed", false)
	}
	if !win.Open(now) {
		// 提前认领：退回窗口起点。等待不计业务尝试数。
		return false, s.requeueWait(ctx, task, win.Start, waitWindowOpen, false)
	}

	eg, err := s.deps.Egress.Assign(ctx, task.AccountID)
	if err != nil {
		// 出口面问题（无启用出口/分配失败）不是账号的错：短退避，不计数。
		return false, s.requeueWait(ctx, task, now.Add(time.Minute), waitEgress, false)
	}
	if !s.deps.Limiter.Admit(eg.ID, now) {
		wait := s.deps.Limiter.RetryAfter(eg.ID, now)
		if wait <= 0 {
			wait = time.Second // 桶拒绝但等待量为零：兜底 1s，防忙等
		}
		return false, s.requeueWait(ctx, task, now.Add(wait), waitRate, false)
	}

	cred, err := s.deps.Creds.Credential(ctx, task.AccountID)
	if err != nil {
		// 分类处理，别把一次库抖动写成当日业务失败：
		//   - 取消/超时：上抛，由上层决定整批重来；
		//   - 账号不可用（not_found/validation/forbidden/unauthorized）：
		//     当日确定性失败，落 failed；
		//   - 其余（DB、KEK 等）：基础设施错误，上抛。
		if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return false, err
		}
		switch coreerrs.From(err).Code {
		case coreerrs.CodeNotFound, coreerrs.CodeValidation,
			coreerrs.CodeForbidden, coreerrs.CodeUnauthorized:
			// 凭据读取即失败：还没进入计时阶段，duration_ms=0。
			s.observeSettle(contract.OutcomeCredentialBad, 0)
			return false, s.finishFailed(ctx, task, contract.OutcomeCredentialBad,
				"账号不可用（已删除或停用），凭据读取失败", 0, nil, s.deps.Clock.Now(), false)
		default:
			return false, err
		}
	}
	// 一次真实尝试从凭据就绪算起：发现与提交都在内，耗时能区分
	// "平台快速拒绝"与"网络超时"（后者通常秒级以上）。
	// 时间源走注入时钟：域内不直接读墙上时间（gate: clock.now）。
	attemptStart := s.deps.Clock.Now()
	// 一次尝试的总截止时间（YIBAN_ATTEMPT_BUDGET_SEC）：发现与提交共用一个预算。
	// 没有它，卡住的提供方会持住租约直到过期；回收器把行放回队列后，
	// 第二个执行体能在本执行体还活着时再认领同一账号——库层唯一索引只盖
	// state='running'，挡不住这条路径（回收已把旧行改成 pending）。
	// 预算还要受租约余量封顶：租约从认领时刻起算，预算从凭据就绪起算，
	// 中间的窗口/出口/限速/凭据读取会吃掉租约；只按配置值限长仍可能晚于回收器。
	// 零值不限尝试时长（装配层缺省非零）；租约余量护栏仍生效。
	budget, leaseSpent := effectiveAttemptBudget(s.deps.AttemptBudget, task.LeaseExpiresAt, attemptStart)
	if leaseSpent {
		// 前序（窗口/出口/限速/凭据）已把租约吃光：不能再发平台请求，
		// 也不能把这次"没发出去"记成账号失败一次。退回队列，不计数。
		// 不写 outcome 日志：这不是一次尝试，别把 attempt/task.attempts 指标带偏。
		// 冲突是良性的：走到这里时租约已过/将过，回收器可能已把行放回队列
		// 并换了 claim_seq。退回失败不代表数据丢了，别让它升级成整轮提前收尾。
		// 不另打日志：回收器侧已写 task.reclaim 审计，可作为这次冲突的旁证。
		err := s.requeueWait(ctx, task, requeueRunAt(task.RunAt, s.deps.Clock.Now()), waitLeaseSpent, false)
		if err != nil && coreerrs.From(err).Code != coreerrs.CodeConflict {
			return false, err
		}
		return false, nil
	}
	attemptCtx, cancelAttempt := attemptDeadline(ctx, budget)
	defer cancelAttempt()
	ref := contract.AccountRef{ID: task.AccountID, SchoolID: task.SchoolID, Platform: "yiban"}

	// 发现阶段可能直接给出业务结论（OutcomeError），例如 no_target、
	// credential_invalid、challenge。契约要求宿主用 errors.As 取回；
	// 把它当 transient 重试会让 challenge 被多打三次真实请求。
	targets, err := s.deps.Signer.DiscoverTargets(attemptCtx, contract.DiscoverRequest{
		Account: ref, Credential: cred,
	})
	if hadMarker {
		if err != nil {
			if outcome, reason, ok := outcomeOf(err); ok {
				if outcome == contract.OutcomeSuccess || outcome == contract.OutcomeAlreadyDone {
					s.logOutcome(ctx, task, stageDiscovery, outcome, reason)
					settleErr := s.settleOutcome(ctx, task, win, outcome, reason,
						s.deps.Clock.Now().Sub(attemptStart), contract.RetryAdvice{}, true)
					if settleErr == nil {
						s.logReconcile(ctx, task, eventReconcileCleared)
					}
					return false, settleErr
				}
				if ambiguousReconcileOutcome(outcome) {
					return false, s.settleSubmitUnknown(ctx, task, win, stageDiscovery, attemptStart)
				}
				s.logOutcome(ctx, task, stageDiscovery, outcome, reason)
				return false, s.settleOutcome(ctx, task, win, outcome, reason,
					s.deps.Clock.Now().Sub(attemptStart), contract.RetryAdvice{}, false)
			}
			// 传输/取消/解析不出结论：无法判断，按 unknown 预算重试。
			return false, s.settleSubmitUnknown(ctx, task, win, stageDiscovery, attemptStart)
		}
		if len(targets) == 0 {
			// 没放数据无法判断是否已签：按无法判断对待，不落入 wait_target 重扫。
			return false, s.settleSubmitUnknown(ctx, task, win, stageDiscovery, attemptStart)
		}
		// 平台显示未签：冷却期内只等待，不重发。
		now := s.deps.Clock.Now()
		if remaining := s.deps.SubmitReconcileCooldown - now.Sub(*task.SubmitUnconfirmedAt); remaining > 0 {
			return false, s.requeueWait(ctx, task, now.Add(remaining), waitSubmitConfirm, false)
		}
	}
	if err != nil {
		// 业务结论优先于预算判定：提供方已经给出 challenge/凭据错时，
		// 不能因为同一时刻预算到期就降级成 transient——那会把确定的
		// 当日结论重新打回可重试面，challenge 还会被多打三次。
		if outcome, reason, ok := outcomeOf(err); ok {
			s.logOutcome(ctx, task, stageDiscovery, outcome, reason)
			return false, s.settleOutcome(ctx, task, win, outcome, reason, s.deps.Clock.Now().Sub(attemptStart), contract.RetryAdvice{}, false)
		}
		if attemptBudgetExhausted(attemptCtx, ctx) {
			// 预算截断是一次失败的尝试：按 transient 计一次并把落点交给退避。
			// 不这么归会落进"其余（DB、KEK 等）：基础设施错误，上抛"那条路，
			// 行每 tick 重领、每 tick 再卡满一个预算。
			s.logOutcome(ctx, task, stageDiscovery, contract.OutcomeTransient, attemptBudgetReason)
			return false, s.settleOutcome(ctx, task, win, contract.OutcomeTransient, attemptBudgetReason, s.deps.Clock.Now().Sub(attemptStart), contract.RetryAdvice{}, false)
		}
		reason := mask.SafeErrorText(err)
		s.logOutcome(ctx, task, stageDiscovery, contract.OutcomeTransient, reason)
		return false, s.settleOutcome(ctx, task, win, contract.OutcomeTransient, reason, s.deps.Clock.Now().Sub(attemptStart), contract.RetryAdvice{}, false)
	}
	if len(targets) == 0 {
		// Position 空是「平台没放数据」：等待型重扫，不当当日结论。
		// 落点以发现结束时刻为基准：发现可能耗掉整个尝试预算，
		// 用入口 now 会把下一次重扫排进过去（与 settleOutcome 同口径）。
		return false, s.waitTarget(ctx, task, win, s.deps.Clock.Now(), false)
	}
	// 定位先于选点：固定点可能只落在部分候选围栏内。
	location := contract.Location{Mode: contract.LocationAuto}
	if s.deps.Locations != nil {
		location, err = s.deps.Locations.Resolve(ctx, task.AccountID)
		if err != nil {
			// 定位读取是库面依赖：失败不是账号结论，上抛退回队列。
			return false, err
		}
	}

	// 候选点按尝试序号轮转，并跳过固定点落不到的围栏。
	// 全部候选都不可用是一次确定性的当日结论，不发起登录、不消耗尝试数。
	target, ok := pickTarget(targets, task.Attempts, location)
	if !ok {
		return false, s.finish(ctx, task, corestatus.TaskSkipped, locationOutOfRange, false)
	}

	// auto 定位在围栏内取确定点：种子取本次尝试的幂等键，
	// 故同一尝试恒得同一点。采样不成立（无多边形/退化/用尽投点）时
	// 保持零坐标，提供方回退上游中心点。固定点由用户指定，不参与采样。
	if location.Mode != contract.LocationFixed {
		if point, ok := corelocation.SamplePoint(corePolygon(target.Polygon), attemptID(task)); ok {
			location.Lng, location.Lat = point.Lng, point.Lat
		}
	}

	// 图片注入：要求图片的目标必须拿到图。库空（picked=false）与
	// 端口未装配同等看待——不带图的提交注定失败，宁可当日跳过。
	// 属主取自杀到行：选图按账号所有者的图片库轮换。
	var image *contract.ImageRef
	if target.RequiresPhoto {
		picked := false
		var ref contract.ImageRef
		if s.deps.Photos != nil {
			var err error
			ref, picked, err = s.deps.Photos.PickForAttempt(ctx, task.OwnerUserID, attemptID(task))
			if err != nil {
				// 选图读库或 blob 失败：基础设施错误，上抛退回队列。
				return false, err
			}
		}
		if !picked {
			// 宿主自产 photo_missing（库空/未装配选图端口）与提供方结论
			// 同词落账：观测同词记账，否则该族比账本少计这一档。
			s.observeSettle(contract.OutcomePhotoMissing, s.deps.Clock.Now().Sub(attemptStart))
			return false, s.finish(ctx, task, corestatus.TaskSkipped, string(contract.OutcomePhotoMissing), false)
		}
		image = &ref
	}

	// 发现或本地准备可能耗尽预算。不能依赖提供方拒绝已取消的请求。
	if err := attemptCtx.Err(); err != nil {
		if !attemptBudgetExhausted(attemptCtx, ctx) {
			return false, err
		}
		s.logOutcome(ctx, task, stageDiscovery, contract.OutcomeTransient, attemptBudgetReason)
		return false, s.settleOutcome(ctx, task, win, contract.OutcomeTransient, attemptBudgetReason, s.deps.Clock.Now().Sub(attemptStart), contract.RetryAdvice{}, false)
	}

	// 提交前取一次当前时刻：窗口复核与未确认标记共用同一个时刻，
	// 一次尝试只多读一次时钟。
	markAt := s.deps.Clock.Now()
	// 发现/定位/选图可能耗时到窗口关闭：Sign 前用当前时刻再判一次，
	// 关窗后不再发任何平台请求（与入口关窗同口径）。复核放在落标记之前：
	// 没有发出请求，就不能给本次尝试留下"未确认提交"。
	// 带旧标记的对账行到此关窗，标记保留，终态结果词仍是未确认。
	if win.Closed(markAt) {
		return false, s.finish(ctx, task, corestatus.TaskSkipped, "window_closed", false)
	}

	// 提交类外部请求发出前先以 claim_seq 栅栏落未确认标记。
	// 写失败不发请求，按瞬时失败重试；冲突表示认领已丢（行已被回收），
	// 不再以旧 claim_seq 写任何东西，交给下一次认领处理。
	if err := s.deps.Store.MarkSubmitUnconfirmed(ctx, task.ID, task.ClaimSeq, markAt); err != nil {
		if coreerrs.From(err).Code == coreerrs.CodeConflict {
			return false, nil
		}
		const reason = "submit_marker_write_failed"
		s.logOutcome(ctx, task, stageSubmit, contract.OutcomeTransient, reason)
		return false, s.settleOutcome(ctx, task, win, contract.OutcomeTransient, reason,
			s.deps.Clock.Now().Sub(attemptStart), contract.RetryAdvice{}, false)
	}
	task.SubmitUnconfirmedAt = &markAt
	// 标记已落库才记录重发事件：日志说了就真的会发请求。
	if hadMarker {
		s.logReconcile(ctx, task, eventReconcileResend)
	}

	result, err := s.deps.Signer.Sign(attemptCtx, contract.SignRequest{
		AttemptID:  attemptID(task),
		Account:    ref,
		Credential: cred,
		Window: contract.Window{
			Start: windowRecord.Start, End: windowRecord.End,
			// 来源如实传递：fallback 窗口不得伪装成 platform。
			// 空来源只可能来自脏数据；兜底为 fallback 而不是 platform，
			// 让证据面显示"这不是实拍窗口"。
			Source: windowSource(windowRecord.Source),
		},
		Target:   target,
		Location: location,
		Image:    image,
	})
	if err != nil {
		if errors.Is(err, contract.ErrSubmitUnconfirmed) {
			// 只有提供方显式标记的实际 POST 结果不明才进入对账等待。
			return true, s.settleSubmitUnknown(ctx, task, win, stageSubmit, attemptStart)
		}
		if hadMarker {
			// 对账重发后拿不到确认：除成功/已签外都保留标记与待确认状态。
			if outcome, reason, ok := outcomeOf(err); ok {
				if outcome == contract.OutcomeSuccess || outcome == contract.OutcomeAlreadyDone {
					s.logOutcome(ctx, task, stageSubmit, outcome, reason)
					settleErr := s.settleOutcome(ctx, task, win, outcome, reason,
						s.deps.Clock.Now().Sub(attemptStart), contract.RetryAdvice{}, true)
					if settleErr == nil {
						s.logReconcile(ctx, task, eventReconcileCleared)
					}
					return true, settleErr
				}
				if ambiguousReconcileOutcome(outcome) {
					return true, s.settleSubmitUnknown(ctx, task, win, stageSubmit, attemptStart)
				}
				s.logOutcome(ctx, task, stageSubmit, outcome, reason)
				return true, s.settleOutcome(ctx, task, win, outcome, reason,
					s.deps.Clock.Now().Sub(attemptStart), contract.RetryAdvice{}, false)
			}
			return true, s.settleSubmitUnknown(ctx, task, win, stageSubmit, attemptStart)
		}
		// 非 ErrSubmitUnconfirmed 的 Sign 错误按契约是未写出请求体前的失败
		// 或明确结论，不构成未确认提交：清除本次新建的标记后按原路径结算。
		// 同发现面：业务结论优先，预算到期只兜没有结论的错误。
		if outcome, reason, ok := outcomeOf(err); ok {
			s.logOutcome(ctx, task, stageSubmit, outcome, reason)
			return true, s.settleOutcome(ctx, task, win, outcome, reason, s.deps.Clock.Now().Sub(attemptStart), contract.RetryAdvice{}, true)
		}
		if attemptBudgetExhausted(attemptCtx, ctx) {
			s.logOutcome(ctx, task, stageSubmit, contract.OutcomeTransient, attemptBudgetReason)
			return true, s.settleOutcome(ctx, task, win, contract.OutcomeTransient, attemptBudgetReason, s.deps.Clock.Now().Sub(attemptStart), contract.RetryAdvice{}, true)
		}
		reason := mask.SafeErrorText(err)
		s.logOutcome(ctx, task, stageSubmit, contract.OutcomeTransient, reason)
		return true, s.settleOutcome(ctx, task, win, contract.OutcomeTransient, reason, s.deps.Clock.Now().Sub(attemptStart), contract.RetryAdvice{}, true)
	}
	if result.Outcome == contract.OutcomeSuccess || result.Outcome == contract.OutcomeAlreadyDone {
		// 确认成功/已签到：无论是否处于对账，都清除标记。
		s.logOutcome(ctx, task, stageSubmit, result.Outcome, result.Message)
		settleErr := s.settleOutcome(ctx, task, win, result.Outcome, result.Message,
			s.deps.Clock.Now().Sub(attemptStart), result.Retry, true)
		if settleErr == nil && hadMarker {
			s.logReconcile(ctx, task, eventReconcileCleared)
		}
		return true, settleErr
	}
	if hadMarker {
		if ambiguousReconcileOutcome(result.Outcome) {
			return true, s.settleSubmitUnknown(ctx, task, win, stageSubmit, attemptStart)
		}
		s.logOutcome(ctx, task, stageSubmit, result.Outcome, result.Message)
		return true, s.settleOutcome(ctx, task, win, result.Outcome, result.Message,
			s.deps.Clock.Now().Sub(attemptStart), result.Retry, false)
	}
	// 普通行（认领时无标记）：提供方给出了明确分类或结论，本次新建的标记
	// 不再代表未确认提交，结算时清除，结果词保持原词。
	s.logOutcome(ctx, task, stageSubmit, result.Outcome, result.Message)
	return true, s.settleOutcome(ctx, task, win, result.Outcome, result.Message,
		s.deps.Clock.Now().Sub(attemptStart), result.Retry, true)
}

// logReconcile 记录对账生命周期事件（进入/重发/确认后清除）。
func (s *Service) logReconcile(ctx context.Context, task corescheduleTask, event string) {
	s.log.Log(ctx, slog.LevelInfo, "worker: submit reconciliation",
		logfield.KeyEvent, event,
		logfield.KeySchoolID, task.SchoolID,
		logfield.KeyAccountID, task.AccountID,
		logfield.KeyTaskID, task.SchoolTaskID,
		logfield.KeyDay, task.Day,
		logfield.KeyAttempt, task.Attempts+1,
	)
}

// settleSubmitUnknown 把未确认的提交（或其后的对账等待）按 unknown 结算。
// 原因留空：调用方错误可能含原生传输细节，不得写入日志。
func (s *Service) settleSubmitUnknown(ctx context.Context, task corescheduleTask, win corewindow.Window, stage string, attemptStart time.Time) error {
	s.logOutcome(ctx, task, stage, contract.OutcomeUnknown, "")
	return s.settleOutcome(ctx, task, win, contract.OutcomeUnknown, "", s.deps.Clock.Now().Sub(attemptStart), contract.RetryAdvice{}, false)
}

// ambiguousReconcileOutcome 报告发现面结论在提交对账期间是否应降为 unknown。
func ambiguousReconcileOutcome(outcome contract.Outcome) bool {
	switch outcome {
	case contract.OutcomeTransient, contract.OutcomePendingUpstream,
		contract.OutcomeUnknown, contract.OutcomeNoPosition:
		return true
	default:
		return false
	}
}

// observeSettle 把一次结算结论交给观测端口。未装配端口即返回：
// 埋点是旁路，任何情况下不得改变结算返回。
func (s *Service) observeSettle(outcome contract.Outcome, dur time.Duration) {
	if s.deps.Settle == nil {
		return
	}
	s.deps.Settle.ObserveSettle(string(outcome), dur)
}

// settleOutcome 按结论词表落终态或退避重排。
//
// 分档依据（与 core/retry.BudgetFor 一致）：
//   - 成功面：success、already_done → success；
//   - 有结论但不该告警：no_target、invalid_target、photo_missing、
//     challenge、device_unbound → skipped（当日不再动，且不算"失败"）；
//   - 平台没放数据：no_position（Position 空）→ 等待型重扫，不落终态
//     （见 wait_target.go；State 2 的明确结论 no_target 不在此列）；
//   - 确定性失败：rejected、photo_rejected、blocked → failed；
//   - 凭据错：credential_invalid → failed，并把账号移出排期；
//   - 可重试面：transient、pending_upstream、unknown → 预算内退避。
//
// advice 是提供方在 contract.Result.Retry 里给的重试建议（错误路径传零值：
// 拿不到平台结论时没有建议可听）。它只参与可重试面的两条判据：
// 尝试次数上限（更小者为准）与等待下限（NextDelayWithFloor）。
func (s *Service) settleOutcome(ctx context.Context, task corescheduleTask, win corewindow.Window, outcome contract.Outcome, reason string, dur time.Duration, advice contract.RetryAdvice, clearMarker bool) error {
	// 结算一律用"现在"，不用尝试开始时刻：一次尝试可能整段耗在预算里
	// （缺省 0.8×租约 = 96s）。拿开始时刻算退避会让 run_at 落进过去，
	// 下一次 tick 立刻重试（预算截断本来就会把尝试拖长）；
	// 关窗判定也会拿旧时刻比，把本该 failed 的行留成 pending 再去撞一次窗口。
	settleAt := s.deps.Clock.Now()
	// 终态带未确认标记且本次不具备清除依据时：结果词统一记 submit_unconfirmed
	// （优先于通用 unknown），标记保留为事实。观测面按同一结果词记账。
	override := task.SubmitUnconfirmedAt != nil && !clearMarker
	stored := string(outcome)
	if override {
		stored = submitUnconfirmedResult
	}
	// 观测面记账在进入分档之前：这里收到的是「结算结论词」的完整分布，
	// 含退避重试等非终态档——积压与耗时都要看得见重试面，不只终态。
	switch outcome {
	case contract.OutcomeSuccess, contract.OutcomeAlreadyDone:
		s.observeSettle(outcome, dur)
		return s.finish(ctx, task, corestatus.TaskSuccess, string(outcome), true)
	case contract.OutcomeNoPosition:
		s.observeSettle(outcome, dur)
		return s.waitTarget(ctx, task, win, settleAt, clearMarker)
	case contract.OutcomeNoTarget, contract.OutcomeInvalidTarget,
		contract.OutcomePhotoMissing, contract.OutcomeChallenge,
		contract.OutcomeDeviceUnbound:
		s.observeSettle(contract.Outcome(stored), dur)
		return s.finish(ctx, task, corestatus.TaskSkipped, stored, clearMarker)
	case contract.OutcomeRejected, contract.OutcomePhotoRejected,
		contract.OutcomeBlocked:
		s.observeSettle(contract.Outcome(stored), dur)
		return s.finishFailed(ctx, task, outcome, reason, dur, &win, settleAt, clearMarker)
	case contract.OutcomeCredentialBad:
		s.observeSettle(contract.Outcome(stored), dur)
		return s.finishCredentialInvalid(ctx, task, reason, dur, &win, settleAt, clearMarker)
	}
	// 重试面：预算耗尽或窗口放不下即落 failed。
	// 退避档位按"已发生的尝试序号"取：第 1 次失败取基础间隔，之后指数放大。
	// 抖动与放大由 core/retry 统一计算，本处只判预算与窗口。
	policy := advisePolicy(coreretry.BudgetFor(string(outcome)), advice)
	if task.Attempts+1 >= policy.MaxAttempts {
		s.observeSettle(contract.Outcome(stored), dur)
		return s.finishFailed(ctx, task, outcome, reason, dur, &win, settleAt, clearMarker)
	}
	delay, ok := coreretry.NextDelayWithFloor(policy, task.Attempts+1, coreretry.Window{End: win.End}, settleAt, advice.After)
	if !ok {
		s.observeSettle(contract.Outcome(stored), dur)
		return s.finishFailed(ctx, task, outcome, reason, dur, &win, settleAt, clearMarker)
	}
	s.observeSettle(outcome, dur)
	// 业务失败重排要计尝试数（与等待型 RequeueWait 区分）。
	return s.requeueRetry(ctx, task, settleAt.Add(delay), string(outcome), clearMarker)
}

// advisePolicy 用提供方的重试建议收口宿主的重试预算。
//
// 只做一件保守的事：建议次数（MaxAttempts >= 1）比宿主更小时压低 MaxAttempts。
// 提供方比宿主更了解平台（例如"这个瞬态错误重试一次就够"），但建议
// 不能把次数抬到宿主预算之上——宿主预算负责上限。
//
// **不看 Retryable**：它只服务 conformance 语义（transient 必须标 true，
// challenge 可选），不是宿主的开关。MaxAttempts=0 是"没有建议"，老提供方
// 不填 Retry 时照旧走宿主缺省；要表达"不重试"，正确写法是把上限写成 1
// （宿主第一次失败就落 failed）。次数与 Retryable 解耦后，限次建议对
// pending_upstream/unknown 同样合法——conformance 不允许它们标 Retryable，
// 但从不校验它们的 MaxAttempts（issue #413）。
//
// After 不在这里处理：它是等待下限，交给 NextDelayWithFloor 与窗口判据
// 一起算（见 core/retry）。
func advisePolicy(p coreretry.Policy, advice contract.RetryAdvice) coreretry.Policy {
	if advice.MaxAttempts >= 1 && advice.MaxAttempts < p.MaxAttempts {
		p.MaxAttempts = advice.MaxAttempts
	}
	return p
}

// finishFailed 先落放弃行，再落 failed 终态。
//
// 顺序有讲究：日志先写，库写失败时现场仍在日志里；
// 反过来会丢掉那条唯一能解释失败原因的行。
// 落库成功后才发用户失败邮件：投递不是结算的一部分，失败不影响返回。
func (s *Service) finishFailed(ctx context.Context, task corescheduleTask, outcome contract.Outcome, reason string, dur time.Duration, win *corewindow.Window, now time.Time, clearMarker bool) error {
	s.logGiveUp(ctx, task, outcome, reason, dur, win, now)
	stored := string(outcome)
	if task.SubmitUnconfirmedAt != nil && !clearMarker {
		stored = submitUnconfirmedResult
	}
	if err := s.finish(ctx, task, corestatus.TaskFailed, stored, clearMarker); err != nil {
		return err
	}
	s.alertUserFailure(ctx, task, stored, reason)
	return nil
}

// requeueWait 是等待型重排：成功后发 task.progress。
// attempt 口径 = 落库后的 sign_tasks.attempts；等待不计尝试。
// 带未确认标记且本次不确认清除时，result 统一保持 wait_submit_confirm：
// 等待不是新结论，不能被窗口/限速等待词覆盖掉待确认事实。
func (s *Service) requeueWait(ctx context.Context, task corescheduleTask, runAt time.Time, result string, clearMarker bool) error {
	if task.SubmitUnconfirmedAt != nil && !clearMarker {
		result = waitSubmitConfirm
	}
	ctx, cancel := settlementContext(ctx)
	defer cancel()
	if err := s.deps.Store.RequeueWait(ctx, task.ID, runAt, result, task.ClaimSeq, clearMarker); err != nil {
		return err
	}
	s.notifyProgress(ctx, task, task.Attempts)
	return nil
}

// requeueRetry 是业务退避重排：成功后发 task.progress。
// RequeueRetry 计一次尝试，故 attempt 为已消耗数加一。
// 标记处理同 requeueWait。
func (s *Service) requeueRetry(ctx context.Context, task corescheduleTask, runAt time.Time, result string, clearMarker bool) error {
	if task.SubmitUnconfirmedAt != nil && !clearMarker {
		result = waitSubmitConfirm
	}
	ctx, cancel := settlementContext(ctx)
	defer cancel()
	if err := s.deps.Store.RequeueRetry(ctx, task.ID, runAt, result, task.ClaimSeq, clearMarker); err != nil {
		return err
	}
	s.notifyProgress(ctx, task, task.Attempts+1)
	return nil
}

// notifyProgress 发布 task.progress。payload 只放 account_id 与 attempt。
// 发布不得阻塞或改变结算语义：实现失败只丢事件，panic 就地吞掉。
func (s *Service) notifyProgress(ctx context.Context, task corescheduleTask, attempt int) {
	if s.deps.Notifier == nil {
		return
	}
	defer func() { _ = recover() }() // 发布失败只丢事件
	s.deps.Notifier.TaskEvent(ctx, task.SchoolID, task.SchoolTaskID, task.Day,
		appevents.TypeTaskProgress, map[string]any{"account_id": task.AccountID, "attempt": attempt})
}

// settlementTimeout 是一次结算写入的上限。所有结算都套用它；
// 它只在停机取消之后才变成实际约束——正常路径的 ctx 还活着，仍受调用方约束。
//
// 必须小于 loop 的 drainSettle：停机时 Loop 只等这么久就返回，
// 调用方随即关连接池。上限大于等待窗口，声明就等于空话。
const settlementTimeout = 800 * time.Millisecond

// settlementContext 让终态与重排写入不受停机取消影响。
//
// 停机预算耗尽时 Loop 会取消在飞 Step 的 ctx；已提交的签到只剩这一次
// 落库机会——写不进去，行留在 running，租约到期后会被重新认领，
// 平台侧就收到第二次签到。未提交行的退回本来就用
// WithoutCancel，这里让结算走同一条纪律。
func settlementContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), settlementTimeout)
}

// attemptLeaseReserve 是租约终点前留给结算写入的余量。
// 结算本身有 800ms 上限（settlementTimeout）；再加 200ms 吸收时钟与调度抖动。
const attemptLeaseReserve = settlementTimeout + 200*time.Millisecond

// effectiveAttemptBudget 把配置的尝试预算压到租约余量之内。
//
// 租约从 ClaimDue 的 now 起算，而尝试预算从凭据就绪后的 attemptStart 起算。
// 窗口读取、出口分配、限速、凭据读取都在两者之间；显式配置即使小于租约，
// 加上这段前置时间也可能晚于 lease_expires_at，让回收器在持有者提交前放回行。
// 因此截止时刻取 min(配置预算, 租约终点-结算余量)。
//
// configured<=0 表示不限尝试时长，但仍受租约余量护栏；租约终点为空
// （测试/旧调用）时原样返回。第二个返回值 leaseSpent=true 表示前序已把
// 租约耗尽：调用方不得再发平台请求，也不得把这次尝试记成业务失败
// （见 execute 的 waitLeaseSpent 分支）。
func effectiveAttemptBudget(configured time.Duration, leaseExpiresAt, now time.Time) (time.Duration, bool) {
	if !leaseExpiresAt.IsZero() {
		remaining := leaseExpiresAt.Sub(now) - attemptLeaseReserve
		if remaining <= 0 {
			return 0, true
		}
		if configured > 0 && remaining < configured {
			return remaining, false
		}
	}
	return configured, false
}

// attemptDeadline 给一次真实尝试（发现＋提交）加总截止时间。
// budget<=0 返回原 ctx 与空取消函数：不设限，行为与引入预算前一致。
// 取消函数必须由调用方 defer——预算到期后继续持有一个已取消的 ctx，
// 后续结算读库会立刻失败（结算另走 settlementContext，不受影响）。
func attemptDeadline(ctx context.Context, budget time.Duration) (context.Context, context.CancelFunc) {
	if budget <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, budget)
}

// attemptBudgetExhausted 报告本次尝试是不是被自己的总预算截断。
//
// 两个条件缺一不可：
//   - 子 ctx 是 DeadlineExceeded：父 ctx 停机是 Canceled，那是"还要重来"；
//   - 父 ctx 仍然活着：调用方若自己传了更早的 deadline（本轮/本批截止），
//     到点该由调用方决定怎么算，不能拿父的截止冒充"提供方没及时答"，
//     否则一次请求会被白吃掉一次尝试预算。
func attemptBudgetExhausted(attemptCtx, parent context.Context) bool {
	return errors.Is(attemptCtx.Err(), context.DeadlineExceeded) && parent.Err() == nil
}

// finish 落终态。终态只认 core/status 的三值。
// 落库成功后发 task.concluded（payload：account_id、state、attempt）。
// 终态带未确认标记时：success 一律清除标记；其余终态由调用方决定清除，
// 保留时结果词已是 submit_unconfirmed（override 由调用方传入或本函数兜底）。
func (s *Service) finish(ctx context.Context, task corescheduleTask, state corestatus.TaskState, result string, clearMarker bool) error {
	if state == corestatus.TaskSuccess {
		// 确认成功/已签到是清除标记的唯一无条件依据。
		clearMarker = true
	} else if task.SubmitUnconfirmedAt != nil && !clearMarker {
		result = submitUnconfirmedResult
	}
	ctx, cancel := settlementContext(ctx)
	defer cancel()
	if err := s.deps.Store.Finish(ctx, task.AccountID, task.SchoolTaskID, task.Day, state, result, task.ClaimSeq, s.deps.Clock.Now(), clearMarker); err != nil {
		return err
	}
	s.notifyConcluded(ctx, task, state)
	return nil
}

// finishCredentialInvalid 落 failed(credential_invalid)，并由存储层
// 在同一事务里把账号移出排期。落库成功后同样发 task.concluded。
//
// 为什么不能复用 finish：账号状态是排期输入。只落任务不落账号，
// 次日仍会认领同一账号并再打一次失败登录（验收 3）。
// 带未确认标记且本次未确认清除时，任务 result 改记 submit_unconfirmed
// （标记保留为事实），账号仍按凭据错移出排期。
func (s *Service) finishCredentialInvalid(ctx context.Context, task corescheduleTask, reason string, dur time.Duration, win *corewindow.Window, now time.Time, clearMarker bool) error {
	s.logGiveUp(ctx, task, contract.OutcomeCredentialBad, reason, dur, win, now)
	stored := string(contract.OutcomeCredentialBad)
	if task.SubmitUnconfirmedAt != nil && !clearMarker {
		stored = submitUnconfirmedResult
	}
	ctx, cancel := settlementContext(ctx)
	defer cancel()
	if err := s.deps.Store.FinishCredentialInvalid(ctx, task.SchoolID, task.AccountID, task.SchoolTaskID, task.Day, stored, task.ClaimSeq, s.deps.Clock.Now(), clearMarker); err != nil {
		return err
	}
	s.notifyConcluded(ctx, task, corestatus.TaskFailed)
	// 凭据错是真实失败：管理员事件与用户本人失败邮件都发（后者是唯一路径）。
	s.alertCredentialInvalid(ctx, task)
	s.alertUserFailure(ctx, task, stored, reason)
	return nil
}

// alertTimeout 是一次通知投递的上限。
// 结算已经落库，投递不得拖住下一轮；2s 只够一次本地库写入。
const alertTimeout = 2 * time.Second

// alertContext 让投递不受停机取消与结算短截止影响：结算完成后
// ctx 可能已被取消或已临近截止，投递仍应有一次自己的机会。
func alertContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), alertTimeout)
}

// alertCredentialInvalid 发管理员凭据失效事件。
// 端口为 nil 时不投递；失败只记日志，panic 记一条不含 panic 值的警告。
func (s *Service) alertCredentialInvalid(ctx context.Context, task corescheduleTask) {
	if s.deps.Alerts == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			s.log.Warn("worker: notification dispatch panicked",
				logfield.KeyEvent, "notify.dispatch_panic",
				logfield.KeyAccountID, task.AccountID)
		}
	}()
	ctx, cancel := alertContext(ctx)
	defer cancel()
	if err := s.deps.Alerts.Dispatch(ctx, corenotify.Event{
		Category:  corenotify.CategoryCredentialInvalid,
		SchoolID:  task.SchoolID,
		AccountID: task.AccountID,
		// 同账号同业务日只落一行：重复结算被唯一键吸收。
		DedupeKey: "credential_invalid/" + task.AccountID + "/" + task.Day,
		Day:       task.Day,
	}); err != nil {
		s.log.Warn("worker: credential invalid alert dispatch failed",
			logfield.KeyEvent, "notify.dispatch_failed",
			logfield.KeyAccountID, task.AccountID,
			logfield.KeyError, err.Error())
	}
}

// alertUserFailure 发用户本人的签到失败邮件。
// 开关与收件人在投递端口内判定；失败只记日志，panic 记一条不含 panic 值的警告。
func (s *Service) alertUserFailure(ctx context.Context, task corescheduleTask, outcome, reason string) {
	if s.deps.Alerts == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			s.log.Warn("worker: notification dispatch panicked",
				logfield.KeyEvent, "notify.dispatch_panic",
				logfield.KeyAccountID, task.AccountID)
		}
	}()
	ctx, cancel := alertContext(ctx)
	defer cancel()
	if err := s.deps.Alerts.DispatchUserFailure(ctx, corenotify.UserFailure{
		SchoolID:  task.SchoolID,
		AccountID: task.AccountID,
		Day:       task.Day,
		Outcome:   outcome,
		Reason:    reason,
	}); err != nil {
		s.log.Warn("worker: sign failure mail dispatch failed",
			logfield.KeyEvent, "notify.dispatch_failed",
			logfield.KeyAccountID, task.AccountID,
			logfield.KeyError, err.Error())
	}
}

// notifyConcluded 发布 task.concluded。
// attempt 口径 = 落库后的 sign_tasks.attempts：两条落库路径都计一次尝试。
// 发布不得阻塞或改变结算语义：实现失败只丢事件，panic 就地吞掉。
func (s *Service) notifyConcluded(ctx context.Context, task corescheduleTask, state corestatus.TaskState) {
	if s.deps.Notifier == nil {
		return
	}
	defer func() { _ = recover() }() // 发布失败只丢事件
	s.deps.Notifier.TaskEvent(ctx, task.SchoolID, task.SchoolTaskID, task.Day,
		appevents.TypeTaskConcluded, map[string]any{
			"account_id": task.AccountID,
			"state":      string(state),
			"attempt":    task.Attempts + 1,
		})
}

// pickTarget 选出本次尝试的候选点。
//
// 起点按尝试序号轮转：第 1 次尝试取第 1 个，第 2 次取第 2 个，用完回到开头。
// 轮转不改变总尝试次数——尝试数由重试预算决定。
// 固定定位落在围栏外且无原因说明时，该候选不可用：从起点向后找第一个可用的。
// 全部不可用返回 false，由调用方落 location_out_of_range。
// 带原因说明的固定点不做围栏过滤（既有放行语义），按序号纯轮转。
// 负数只可能来自脏数据：回落到第一个候选，不 panic。
func pickTarget(targets []contract.Target, attempts int, loc contract.Location) (contract.Target, bool) {
	if len(targets) == 0 {
		return contract.Target{}, false
	}
	start := attempts % len(targets)
	if start < 0 {
		start = 0
	}
	if loc.Reason != "" {
		return targets[start], true
	}
	coreLoc := coreLocation(loc)
	for i := 0; i < len(targets); i++ {
		candidate := targets[(start+i)%len(targets)]
		if corelocation.Resolve(coreTarget(candidate), coreLoc) {
			return candidate, true
		}
	}
	return contract.Target{}, false
}

// corePolygon 把契约多边形裁成 core/location 的几何点。
// 转换只在调用侧：core 不依赖 signing 契约（boundary.core.contract）。
func corePolygon(points []contract.Point) []corelocation.Point {
	out := make([]corelocation.Point, len(points))
	for i, point := range points {
		out[i] = corelocation.Point{Lng: point.Lng, Lat: point.Lat}
	}
	return out
}

// coreTarget 把契约目标裁成围栏判定实际消费的字段子集。
func coreTarget(target contract.Target) corelocation.Target {
	return corelocation.Target{
		Polygon: corePolygon(target.Polygon),
		Center:  corelocation.Point{Lng: target.Center.Lng, Lat: target.Center.Lat},
		RadiusM: target.RadiusM,
	}
}

// coreLocation 把契约定位策略裁成围栏判定实际消费的字段子集。
// Reason 留在 app：它是"跳过围栏过滤"的用例判据，不是几何输入。
func coreLocation(loc contract.Location) corelocation.Location {
	return corelocation.Location{
		Mode: corelocation.LocationMode(loc.Mode),
		Lng:  loc.Lng,
		Lat:  loc.Lat,
	}
}

// attemptID 生成"一次认领周期一个"的幂等键。
//
// 为什么不能只用 task.ID：provider 按 (账号, AttemptID) 缓存结果（含
// transient）。若每次重试都送同一个 ID，"重试"只会读回首次结果、不发请求。
// 带上 attempts 后，业务重试（RequeueRetry 会 bump）每次都是新键。
//
// 为什么还要带 claim_seq：租约被回收后重跑是**另一次执行**，而回收刻意
// 不动 attempts（被回收不是一次结论尝试，见 ReclaimExpired）。只按
// attempts 拼键会让第二次认领沿用上一次的键，于是提供方的结果缓存与
// 同键串行锁会把"接管"折叠成"等旧调用"：要么直接读回旧结论、要么被
// 分片锁挡在旧调用后面，回收形同虚设。claim_seq 在每次认领时递增
// （pg.ScheduleRepo.ClaimDue 的 claim_seq = claim_seq + 1），故
// **一次租约一个键**；同一租约内重复调用仍是同一个键——这正是幂等
// 缓存要折叠的"同一尝试双发"。
//
// 等待型重扫不再额外拼重扫计数：重扫必经 RequeueWait → 重新认领 →
// claim_seq 前进，键自动换新（提交面 no_position 的缓存因此不会命中）。
func attemptID(task corescheduleTask) string {
	return fmt.Sprintf("%s#%d.%d", task.ID, task.Attempts, task.ClaimSeq)
}

// windowSource 归一窗口来源；空值兜底为 fallback（保守方向）。
func windowSource(raw string) contract.WindowSource {
	if raw == "" {
		return contract.WindowFallback
	}
	return contract.WindowSource(raw)
}

// outcomeOf 从契约错误里取业务结论与原因；不是 OutcomeError 返回 false。
// 原因进日志：sign_tasks.result 只存结论词，词表不得扩展。
func outcomeOf(err error) (contract.Outcome, string, bool) {
	var oe *contract.OutcomeError
	if errors.As(err, &oe) && oe.Outcome != "" {
		return oe.Outcome, oe.Message, true
	}
	return "", "", false
}

// 结论来源：区分发现面与提交面。
// 无 message 的结论靠 stage 定位来源（OCR L1）。
const (
	stageDiscovery = "discovery"
	stageSubmit    = "submit"
	// stageGiveUp 标记最终放弃行：与逐次尝试行区分，日志检索按 stage 分档。
	stageGiveUp = "giveup"
)

// logOutcome 记录一次结论的原因。
//
// result 列只存结论词（词表不许扩展），提供方给的 message 是唯一详情。
// 故每条结论都落一行结构化日志；unknown 即使没有原因也记，
// 让"提供方没给原因"这个缺口本身可见。
// 级别取 app.OutcomeLogLevel：正常结论 Info，需人处置的 Warn。
// reason 先过 mask.MaskText：日志与审计共用同一套掩码口径。
func (s *Service) logOutcome(ctx context.Context, task corescheduleTask, stage string, outcome contract.Outcome, reason string) {
	if reason == "" && outcome != contract.OutcomeUnknown {
		return
	}
	s.log.Log(ctx, appcore.OutcomeLogLevel(outcome), "signing outcome",
		logfield.KeyStage, stage,
		logfield.KeySchoolID, task.SchoolID,
		logfield.KeyAccountID, task.AccountID,
		logfield.KeyTaskID, task.SchoolTaskID,
		logfield.KeyDay, task.Day,
		logfield.KeyAttempt, task.Attempts+1,
		logfield.KeyOutcome, string(outcome),
		logfield.KeyReason, mask.MaskText(reason),
	)
}

// logGiveUp 记录最终放弃行。
//
// 与逐次尝试行用同一个 msg，靠 stage=giveup 区分：同一事实只在字段里出现一次，
// 不在消息文本里复述（消息拼句会让 code/reason/耗时各出现两遍）。
// 现场只给认证类：那条结论的风险最高，也最需要自证"我方解密没坏"；
// 其余类带全量现场只会刷屏，管理员看 outcome 与 reason 已足够。
//
// 历史查询失败不改结论：现场缺项显式写 history_available=false，缺口本身可见。
// 级别与逐次行同一口径（app.OutcomeLogLevel），不另立告警面。
func (s *Service) logGiveUp(ctx context.Context, task corescheduleTask, outcome contract.Outcome, reason string, dur time.Duration, win *corewindow.Window, now time.Time) {
	// 建议词取诊断面的封闭词表，不在这里另造一套"下一步做什么"。
	var diagWin *corediagnostic.WindowInfo
	if win != nil {
		diagWin = &corediagnostic.WindowInfo{Start: win.Start, End: win.End}
	}
	attrs := []any{
		logfield.KeyStage, stageGiveUp,
		logfield.KeySchoolID, task.SchoolID,
		logfield.KeyAccountID, task.AccountID,
		logfield.KeyTaskID, task.SchoolTaskID,
		logfield.KeyDay, task.Day,
		logfield.KeyAttempt, task.Attempts + 1,
		logfield.KeyOutcome, string(outcome),
		logfield.KeyReason, mask.MaskText(reason),
		logfield.KeySuggestion, corediagnostic.SuggestionFor(
			string(corestatus.TaskFailed), string(outcome), diagWin, now),
	}
	if outcome == contract.OutcomeCredentialBad {
		attrs = append(attrs, s.authScene(ctx, task, dur)...)
	}
	s.log.Log(ctx, appcore.OutcomeLogLevel(outcome), "signing outcome", attrs...)
}

// authScene 补齐认证类放弃行的现场字段。
//
// 命名跟着全仓日志口径：日期串用 *_day（与 day 同源），计数用过去分词 plural
// （与 rows_deleted 同形），布尔用形容词（与 retryable 同形）。
// 耗时取注入时钟差（域内不读墙上时间），整数毫秒：0 表示未进入计时阶段
// 或不足 1ms。历史只覆盖保留窗口（sign_tasks 保留 90 天）内、today 之前：
// 窗口内无成功写 last_success_day=never，不是"账号历史上从未成功"。
// 该值不写空串——空串会被读成"字段缺失"。failed_days 含本次。
// credential_kid 先于历史查询追加：历史查询失败只丢日期与天数，不连坐
// 凭据指纹。历史查询失败写 history_available=false，缺口显性但不编造日期。
func (s *Service) authScene(ctx context.Context, task corescheduleTask, dur time.Duration) []any {
	attrs := []any{logfield.KeyDurationMS, dur.Milliseconds()}
	// credential_kid 对应 credentials.kid 列：日志读者不查库，写全名才懂。
	if kid := s.deps.Creds.KID(); kid != "" {
		attrs = append(attrs, logfield.KeyCredentialKID, kid)
	}
	last, failedDays, err := s.deps.Store.AccountSignHistory(ctx, task.AccountID, task.Day)
	if err != nil {
		return append(attrs, logfield.KeyHistoryAvailable, false)
	}
	if last == "" {
		last = "never"
	}
	attrs = append(attrs, logfield.KeyLastSuccessDay, last, logfield.KeyFailedDays, failedDays+1)
	return attrs
}

// Request 是手动签到入口：解析当日的目标任务，确保任务行存在并返回行 ID。
//
// 任务解析先看当日 sign_tasks：计划已经把"今天该签哪些任务"定下来了。
// 当日无行时退回学校启用任务。
// 多候选时随机选一个：同一打卡的多个点位等价，任取其一即可（与旧线
// signPosition 多点位随机选点同口径；自动执行 ClaimDue 也只按 run_at 取一条）。
// 旧线在一次请求里按顺序试到成功即停；本实现每次请求只选一个点入队，
// 失败由用户重试或下一次自动执行兜底。随机源可注入，未注入时用缺省随机源。
//
// 结论语义（与入口层错误码一一对应）：
//   - 急停 → ErrPaused；属主停用或已软删 → ErrOwnerInactive（conflict，
//     先于任务解析与建行）；
//   - 关窗 → ErrWindowClosed；
//   - 已成功 → ErrAlreadySigned（同账号同日任一任务 success 即拦下，
//     先于 resolveTask，不为兄弟任务建行）；
//   - 正在执行 → ErrSignRunning；
//   - 当日 failed 或 skipped → 放回队列（Rearm）并写审计，这是用户
//     "再试一次"的正当动作；带未确认提交标记的失败行被手动重开后，
//     认领时先做发现对账，不会直接重发提交；
//   - 等待型重扫行（pending + wait_target:*）→ Rearm 立即生效：
//     退避清零、立刻重扫，并写同一份审计；
//   - 其余（新建或已 pending）→ 返回行 ID（幂等）。
func (s *Service) Request(ctx context.Context, accountID string, actor appaudit.Actor) (string, error) {
	if accountID == "" {
		return "", coreerrs.New(coreerrs.CodeValidation, "account is required")
	}
	// 急停门先于一切：paused 时手动签到不再静默排队（决策 D2）。
	// 查询故障上抛，不读成「未暂停」。
	paused, err := s.deps.Paused(ctx)
	if err != nil {
		return "", err
	}
	if paused {
		return "", ErrPaused
	}
	// 属主门先于任务解析与建行：判据与认领 SQL 的属主谓词同形
	// （users.status='active' 且未软删）。查询故障上抛，不读成「属主有效」。
	// 门是独立 SELECT：停用提交落在门与 EnsureTask 之间时仍可能建行，
	// 该行由 ClaimDue 的同一谓词拦住，直到属主重新启用（与认领侧窄窗同形）。
	ownerActive, err := s.deps.Store.AccountOwnerActive(ctx, accountID)
	if err != nil {
		return "", err
	}
	if !ownerActive {
		return "", ErrOwnerInactive
	}
	now := s.deps.Clock.Now()
	day := now.In(s.deps.Location).Format(dayLayout)
	// 决策 2A：同账号同日任一任务 success 即今日已签到，直接 already_signed。
	// 必须早于 resolveTask/EnsureTask：否则会先为兄弟任务建出一行，
	// 手动签到就把"今日已签到"变成了"又排了一个任务"。
	// 查询故障上抛，不得读成「未成功」。
	signed, err := s.deps.Store.HasSuccessOn(ctx, accountID, day)
	if err != nil {
		return "", err
	}
	if signed {
		return "", ErrAlreadySigned
	}
	schoolTaskID, err := s.resolveTask(ctx, accountID, day)
	if err != nil {
		return "", err
	}
	windowRecord, err := s.deps.Store.GetWindow(ctx, schoolTaskID, day)
	if err != nil {
		if isNotFound(err) {
			return "", coreerrs.New(coreerrs.CodeNotFound, "window is not discovered yet")
		}
		return "", err
	}
	win := corewindow.Window{Start: windowRecord.Start, End: windowRecord.End}
	if win.Closed(now) {
		return "", ErrWindowClosed
	}
	row, _, err := s.deps.Store.EnsureTask(ctx, accountID, schoolTaskID, day, now)
	if err != nil {
		return "", err
	}
	switch corestatus.TaskState(row.State) {
	case corestatus.TaskRunning:
		return "", ErrSignRunning
	case corestatus.TaskSuccess:
		// 兜底：前置 HasSuccessOn 之后、EnsureTask 之前并发落了 success。
		return "", ErrAlreadySigned
	case corestatus.TaskFailed, corestatus.TaskSkipped:
		if err := s.deps.Store.Rearm(ctx, row.ID, now, actor); err != nil {
			return "", err
		}
		return row.ID, nil
	}
	if waitTargetRescanCount(row.Result) > 0 {
		// 等待型重扫行：手动重开立即生效——落点提到现在（退避清零），
		// result 随重开清空（K 计数归零，新一轮等待周期）。
		if err := s.deps.Store.Rearm(ctx, row.ID, now, actor); err != nil {
			return "", err
		}
	}
	return row.ID, nil
}

// resolveTask 决定手动签到作用于哪个学校任务。
//
// 判据顺序：
//  1. 当日 sign_tasks 有行 → 先在「窗口未关」的行里随机选；
//     没有未关行时，有窗口未发现的行则优先选它（保留 404 语义），
//     全部已关才回 409 window_closed（P3-21：不再随机选中已关窗任务）。
//  2. 当日无行 → 学校启用任务恰好一条 → 就是它；
//  3. 学校启用任务多条 → 随机选一个；没有 → not_found。
func (s *Service) resolveTask(ctx context.Context, accountID, day string) (string, error) {
	dayTasks, err := s.deps.Store.DayTasks(ctx, accountID, day)
	if err != nil {
		return "", err
	}
	if len(dayTasks) > 0 {
		return s.pickOpenTask(ctx, dayTasks, day)
	}
	enabled, err := s.deps.Store.AccountEnabledTasks(ctx, accountID)
	if err != nil {
		return "", err
	}
	switch len(enabled) {
	case 1:
		return enabled[0], nil
	case 0:
		// 账号不可用或学校没有启用任务：是资源不存在，不是参数格式错。
		return "", coreerrs.New(coreerrs.CodeNotFound, "no enabled task for this account")
	default:
		return s.deps.Picker.Pick(enabled), nil
	}
}

// pickOpenTask 在当日任务行里优先选窗口未关的一个。
// 窗口未发现的行排在已关行之前：选中它由 Request 回 404（可重试），
// 比直接报 window_closed 更接近真实原因。
// 全部已关才回 ErrWindowClosed。
func (s *Service) pickOpenTask(ctx context.Context, taskIDs []string, day string) (string, error) {
	now := s.deps.Clock.Now()
	open := make([]string, 0, len(taskIDs))
	missing := make([]string, 0, len(taskIDs))
	for _, id := range taskIDs {
		rec, err := s.deps.Store.GetWindow(ctx, id, day)
		if err != nil {
			if isNotFound(err) {
				missing = append(missing, id)
				continue
			}
			return "", err
		}
		win := corewindow.Window{Start: rec.Start, End: rec.End}
		if !win.Closed(now) {
			open = append(open, id)
		}
	}
	switch {
	case len(open) > 0:
		return s.deps.Picker.Pick(open), nil
	case len(missing) > 0:
		return s.deps.Picker.Pick(missing), nil
	default:
		return "", ErrWindowClosed
	}
}

// corescheduleTask 是 TaskRow 的别名：worker 只依赖这些字段。
type corescheduleTask = coreschedule.TaskRow

func isNotFound(err error) bool {
	return err != nil && errors.Is(err, coreerrs.ErrNotFound)
}
