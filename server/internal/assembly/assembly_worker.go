package assembly

import (
	"context"
	"log/slog"
	"time"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/config"
	appaccount "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/account"
	appworker "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/worker"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	corerate "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/rate"
	corescope "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/scope"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/signing/contract"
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
	// attemptBudget 是一次尝试的总截止（0=不设限）。
	// 由 workerAttemptBudget 从配置派生后注入，不在这里再算一遍：
	// 派生规则只有一处，镜像判据只校验搬运（OCR C2 P3 口径）。
	attemptBudget time.Duration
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
		Store:         d.store,
		Creds:         d.creds,
		Signer:        d.signer,
		Egress:        d.egress,
		Limiter:       limiter,
		Settle:        d.settle,
		Clock:         d.clock,
		Location:      d.location,
		Locations:     d.locations,
		Photos:        d.photos,
		Notifier:      d.notifier,
		Alerts:        d.alerts,
		Picker:        d.picker,
		Logger:        d.logger,
		Paused:        d.paused,
		AttemptBudget: d.attemptBudget,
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
