package assembly

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/config"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/pg"
	appaccount "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/account"
	appegress "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/egress"
	appworker "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/worker"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/logfield"
	corerate "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/rate"
	corescope "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/scope"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/signing/contract"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/signing/providers/yiban"
)

// 执行循环装配：依赖形状、限速派生与凭据适配。
//
// # 功能
// workerDeps 单列除限速器之外的依赖；buildWorkerDeps 装配执行循环；
// workerAttemptBudget 派生一次尝试总截止；workerCredentials 适配凭据。
//
// # 归属
// 组合根的 worker 域：限速器与计划容量公式取同一字段（OCR C2 P1）。
//
// # 口径
// 预算 0=按 0.8×租约派生；凭据适配只此一处，app/account 不依赖 signing 契约。

// egressBurst 是每出口令牌桶的突发深度（账号尝试数）。
// 它只吸收短时抖动，不改长期速率：长期速率由 YIBAN_EGRESS_RATE 决定。
const egressBurst = 6

// workerDeps 是执行循环除限速器之外的依赖。
// 单列出来是为了让 buildWorkerDeps 可以脱离装配被测试：
// 限速器的速率必须与计划容量公式同源，判据要咬住接线那一行。
// limiter 是可选共享实例：装配层传入交互面同款限速器（同闸同预算）；
// 为空时 buildWorkerDeps 按配置派生，保持单测可独立构造。
type workerDeps struct {
	store     appworker.Store
	creds     appworker.Credentials
	signer    appworker.Signer
	egress    appworker.Egress
	clock     clock.Clock
	location  *time.Location
	locations appworker.LocationSource
	photos    appworker.PhotoSource
	notifier  appworker.Notifier
	alerts    appworker.Alerts
	picker    appworker.TaskPicker
	logger    *slog.Logger
	paused    func(ctx context.Context) (bool, error)
	// limiter 是出口令牌桶端口。装配传入交互面同款限速器包上埋点装饰的
	// 实例（appworker.RateGate 的窄形状，同闸同预算）；为空时
	// buildWorkerDeps 按配置派生裸桶，保持单测可独立构造。
	limiter appworker.RateGate
	settle  appworker.SettleObserver
	// observeBatch 记录单批 Step 耗时与满批标记（mx.ObserveBatch）。
	observeBatch func(time.Duration, bool)
	// attemptBudget 是一次尝试的总截止（0=不设限）。
	// 由 workerAttemptBudget 从配置派生后注入，不在这里再算一遍：
	// 派生规则只有一处，镜像判据只校验搬运（OCR C2 P3 口径）。
	attemptBudget time.Duration
	// submitReconcileCooldown 是未确认提交的对账冷却（原样搬运配置值）。
	submitReconcileCooldown time.Duration
}

// buildWorkerDeps 装配执行循环的依赖，限速器默认由 buildEgressGate 派生。
//
// 速率必须与计划容量公式取**同一字段**：两处不同源时，缺口门会用
// 调大的 YIBAN_EGRESS_RATE 放行一份执行面跑不完的计划（OCR C2 P1）。
func buildWorkerDeps(cfg *config.Config, d workerDeps) appworker.Deps {
	limiter := d.limiter
	if limiter == nil {
		limiter = buildEgressGate(cfg)
	}
	return appworker.Deps{
		Store:                   d.store,
		Creds:                   d.creds,
		Signer:                  d.signer,
		Egress:                  d.egress,
		Limiter:                 limiter,
		Settle:                  d.settle,
		ObserveBatch:            d.observeBatch,
		Clock:                   d.clock,
		Location:                d.location,
		Locations:               d.locations,
		Photos:                  d.photos,
		Notifier:                d.notifier,
		Alerts:                  d.alerts,
		Picker:                  d.picker,
		Logger:                  d.logger,
		Paused:                  d.paused,
		AttemptBudget:           d.attemptBudget,
		SubmitReconcileCooldown: d.submitReconcileCooldown,
	}
}

// workerAttemptBudget 返回一次真实尝试的总截止时间。
//
// 配置为 0 时按租约派生：0.8×租约，留 20% 给结算与调度抖动。
// 派生值恒小于租约；显式值另由 config 校验必须小于租约。两条路径
// 都还不足以完全避免"回收器先于持有者"：预算从凭据就绪起算，租约从
// 认领起算，中间的窗口/出口/限速/凭据读取会吃掉租约。运行面因此再用
// 租约余量封顶（worker.effectiveAttemptBudget），保证预算先于回收触发。
func workerAttemptBudget(cfg *config.Config) time.Duration {
	if cfg.AttemptBudget > 0 {
		return cfg.AttemptBudget
	}
	return cfg.TaskLease * 8 / 10
}

// buildEgressGate 构造执行面的每出口限速器。
func buildEgressGate(cfg *config.Config) *corerate.Limiter {
	return corerate.NewLimiter(cfg.EgressRate, egressBurst)
}

// workerCredentials 把账号用例的明文凭据适配成 signing 契约的形状。
//
// 组合根适配：只做 app/account 明文凭据 → signing 契约的形状转换。
// 适配只在此一处：app/account 不依赖 signing 契约，worker 也不直接读库。
// 作用域用 master：执行循环是系统动作，不属于任何管理员的可见面。
type workerCredentials struct {
	svc *appaccount.Service
	kid string
}

// Credential 取一次调用内有效的账号凭据。
func (w workerCredentials) Credential(ctx context.Context, accountID string) (contract.Credential, error) {
	c, err := w.svc.SigningCredential(ctx, corescope.Master(), accountID)
	if err != nil {
		return contract.Credential{}, err
	}
	return contract.Credential{
		Phone:      c.Phone,
		Password:   c.Password,
		DeviceCode: c.DeviceCode,
		PhoneModel: c.PhoneModel,
	}, nil
}

// KID 报告当前凭据密钥的单向指纹，供 worker 的放弃行自证"我方解密正常"。
// 只暴露指纹，不是密钥材料：由 Cipher 派生，sha256/HMAC 前 8 字节。
func (w workerCredentials) KID() string { return w.kid }

// buildPlatformGate 构造交互面的急停门与出口闸，并定型 gated provider。
// 埋点装饰只包一层：worker 与交互面共用同一实例，拒绝计数与放行判定同源。
func (s *buildState) buildPlatformGate() error {
	cfg, clk, db, mx := s.cfg, s.clk, s.db, s.mx
	settingsResolver := s.settingsResolver
	// 一个 provider 同时服务"凭据校验"、"设备刷新"与"执行循环"：
	// 三者必须走同一六请求链实现，避免校验用一套、签到用另一套的漂移。
	provider := yiban.NewProvider(yiban.New(yiban.Config{Clock: clk}))
	// 出口分配与限速器先于交互面装配：worker 与交互面共用同一实例，
	// 交互端点因此与执行循环同闸同预算（批 abs R1 / F2）。
	egressSvc, err := appegress.NewService(appegress.Deps{
		Store: pg.NewEgressRepo(db), Clock: clk,
	})
	if err != nil {
		return fmt.Errorf("assembly: egress service: %w", err)
	}
	egressLimiter := buildEgressGate(cfg)
	// 埋点装饰只包一层：worker 与交互面共用同一装饰实例，
	// 拒绝计数因此与放行判定同源（同闸同预算口径不变）。
	gatedLimiter := mx.WrapRate(egressLimiter)
	// 急停门只此一个闭包：worker Step 与交互面平台调用读同一口径。
	// 坏行 fail-closed（视为暂停），见 appsettings.Resolver.ResolveEnginePaused。
	pausedGate := func(ctx context.Context) (bool, error) {
		return settingsResolver.ResolveEnginePaused(ctx)
	}
	platformGate := newEgressGate(egressSvc, gatedLimiter, clk, pausedGate)
	if platformGate == nil {
		return errors.New("assembly: platform egress gate is not wired")
	}
	// 交互面 provider：detect/verify/person-name/device-refresh/
	// auto-approve/窗口发现都经它，先过急停与出口闸再发平台请求。
	// worker 仍收裸 provider：它有自己的 Step 门与限速，避免双重排队。
	gated := gatedProvider{inner: provider, gate: platformGate}
	s.provider, s.egressSvc, s.gatedLimiter = provider, egressSvc, gatedLimiter
	s.pausedGate, s.gated = pausedGate, gated
	return nil
}

// buildWorker 装配执行循环并回收启动前的孤儿 running 行。
// 手动签到入队与进程启动回收都落在这里；出口服务与限速器复用交互面实例。
func (s *buildState) buildWorker() error {
	cfg, logger, clk, loc := s.cfg, s.logger, s.clk, s.loc
	accountSvc, cipher := s.accountSvc, s.cipher
	provider, egressSvc := s.provider, s.egressSvc
	scheduleRepo, locationSvc, photoSvc := s.scheduleRepo, s.locationSvc, s.photoSvc
	broker, notificationDispatcher := s.broker, s.notificationDispatcher
	pausedGate, gatedLimiter, mx := s.pausedGate, s.gatedLimiter, s.mx
	workerSvc, err := appworker.NewService(buildWorkerDeps(cfg, workerDeps{
		store:    scheduleRepo,
		creds:    workerCredentials{svc: accountSvc, kid: cipher.KID()},
		signer:   provider,
		egress:   egressSvc,
		clock:    clk,
		location: loc,
		// P5-C 注入面：定位策略与选图。缺端口时对应面退回现行为。
		locations: locationSvc,
		photos:    photoSvc,
		// P6 注入面：任务事件发布。缺端口时不发事件。
		notifier: WorkerNotifier{Broker: broker, Clock: clk},
		// 0v8 B 注入面：结算后的通知投递。缺端口时不投递。
		alerts: notificationDispatcher,
		// 手动签到多候选任务随机选点。
		picker: appworker.NewRandomTaskPicker(),
		// 结论原因进日志（OCR M1）。
		logger: logger,
		// 3a 全局暂停门：每轮 Step 前查 settings 行 engine.paused 的
		// 覆盖链生效值（DB>缺行 false，坏行 fail-closed）。
		// 与交互面 gated provider 共用同一闭包。
		paused: pausedGate,
		// 与交互面共用同一限速器实例：同闸同预算（批 abs R1 / F2）。
		// 传入的是埋点装饰后的同一实例，拒绝计数与放行判定同源。
		limiter: gatedLimiter,
		// /metrics 结算观测：结论词×耗时。未装配时 worker 行为不变。
		settle: mx.Settle(),
		// /metrics 批次观测：单批 Step 耗时×满批标记。
		observeBatch: mx.ObserveBatch,
		// 一次尝试的总截止：配置显式值优先，否则派生 0.8×租约。
		// 必须早于租约到期，否则回收器会在持有者还在提交时把它放回去。
		attemptBudget: workerAttemptBudget(cfg),
		// 未确认提交的对账冷却：发现未签后至少等待这么久才允许重发。
		submitReconcileCooldown: cfg.SubmitReconcileCooldown,
	}))
	if err != nil {
		return fmt.Errorf("assembly: worker service: %w", err)
	}
	s.workerSvc = workerSvc
	recoverCtx, cancelRecover := context.WithTimeout(context.Background(), startupRecoverBudget)
	defer cancelRecover()
	if n, recErr := workerSvc.Recover(recoverCtx); recErr != nil {
		return fmt.Errorf("assembly: recover orphan tasks: %w", recErr)
	} else if n > 0 {
		logger.Info("worker: recovered orphan running rows", logfield.KeyCount, n)
	}
	return nil
}
