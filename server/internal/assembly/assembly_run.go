package assembly

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/config"
	appmetrics "github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/metrics"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/pg"
	appworker "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/worker"
	corecapacity "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/capacity"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/logfield"
	coreschedule "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/schedule"
)

// 进程生命周期与 HTTP 服务外壳。
//
// # 功能
// Run 装配一次并服务到 ctx 结束；NewServer 供测试装配但不启动。
// stopStack 并行收尾执行循环与 HTTP；newServerFromStack 定型超时预算；
// reportConfiguredCapacity 只写启动容量日志，不阻断启动。
//
// # 归属
// 组合根的进程外壳，只被 cmd 引用；Build 由同包 assembly.go 提供。
//
// # 口径
// 优雅关闭上限由 shutdownBudget 单点持有；执行循环只在有数据库时启动。

// Run 装配并服务到 ctx 结束。错误只来自装配失败与关闭失败。
//
// # 一次装配
// Run 只装配一次，并把同一份 Stack 交给 HTTP 与执行循环。
// 双装配会带来双连接池、双迁移与双 Recover；更严重的是
// 执行循环发布事件进第一份 broker，SSE 订阅第二份，
// 管理员永远收不到任务事件。故禁止调用 NewServer。
//
// 有数据库时同时启动执行循环：周期认领到期任务并结算。
// ctx 结束后并行做两件事：停执行循环的领取并等在飞结算、
// 停 HTTP 的在途请求。两者共享 shutdownBudget。
func Run(ctx context.Context, logger *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	stack, err := buildStack(cfg, logger)
	if err != nil {
		return err
	}
	srv := newServerFromStack(cfg, stack, false)

	// 执行循环只在有数据库（Worker 已装配）时启动；
	// 批量取 Workers：认领 SQL 每账号至多一行，批内并行度与之对齐。
	var loop loopHandle
	if stack.Worker != nil {
		loop = newLoop(stack, workerPollInterval, cfg.Workers)
		if err := loop.Start(); err != nil {
			// 循环没起来也要释放连接池：别把半个进程留给退出路径。
			stack.Close()
			return fmt.Errorf("server: start worker loop: %w", err)
		}
		logger.Info("worker: loop started", logfield.KeyPollInterval, workerPollInterval.String(), logfield.KeyBatch, cfg.Workers)
	}

	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()

	select {
	case <-ctx.Done():
		return stopStack(srv, stack, loop, logger)
	case err := <-errc:
		if errors.Is(err, http.ErrServerClosed) {
			return stopStack(srv, stack, loop, logger)
		}
		if loop != nil {
			bounded, cancel := context.WithTimeout(context.Background(), shutdownBudget)
			_, _ = loop.Stop(bounded)
			cancel()
		}
		stack.Close()
		return err
	}
}

// workerPollInterval 是每轮 Step 返回后的等待时间，满批时也会等待。
const workerPollInterval = 2 * time.Second

// stopStack 并行收尾执行循环与 HTTP，总预算 shutdownBudget。
//
// 顺序判据：先停 worker 领取，再等在飞结算，
// 最后打印在飞清零结果；HTTP 关闭与它并行，不互相等。
// 预算耗尽而循环未停时，残余 running 行的租约到期后由回收器回收；下次启动的 Recover 清无租约或已过期行。
func stopStack(srv *http.Server, stack *Stack, loop loopHandle, logger *slog.Logger) error {
	shutdown, cancel := context.WithTimeout(context.Background(), shutdownBudget)
	defer cancel()

	var wg sync.WaitGroup
	var remain int64
	var loopErr error
	if loop != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			remain, loopErr = loop.Stop(shutdown)
		}()
	}
	srvErr := srv.Shutdown(shutdown)
	wg.Wait()
	stack.Close()

	if loop != nil {
		switch {
		case errors.Is(loopErr, context.DeadlineExceeded):
			logger.Warn("worker: in-flight drain budget exhausted; remaining rows recover on next boot")
		case loopErr != nil:
			logger.Error("worker: drain bookkeeping failed", logfield.KeyError, loopErr.Error())
		default:
			logger.Info("worker: in-flight drained", logfield.KeyRemaining, remain)
		}
		if err := loop.Err(); err != nil {
			logger.Warn("worker: loop recorded a step error before shutdown", logfield.KeyError, err.Error())
		}
	}
	if srvErr != nil {
		return fmt.Errorf("assembly: http shutdown: %w", srvErr)
	}
	return nil
}

// Stack 是装配结果。Engine 已就绪；DB 在无数据库时为 nil。
type Stack struct {
	Engine http.Handler
	DB     *pg.DB
	// Worker 是执行循环用例。无数据库时为 nil。
	Worker *appworker.Service
	// EngineState 是执行循环的进程内时刻记录，与 HTTP 的执行监控端点
	// 共享同一实例。无数据库时为 nil。
	EngineState *appworker.EngineState
	// Metrics 是 /metrics 埋点集：与路由挂载共用同一实例。
	// 测试经它驱动观测面（假流）后抓取验证，生产写方只有四个埋点接线。
	Metrics *appmetrics.Metrics
	Close   func()
}

// buildStack 是 Build 的调用接缝。
// Run 与 NewServer 都经由它；装配次数由测试计数（见 assembly_test.go）。
var buildStack = Build

// loopHandle 是执行循环的启停面。Run 只依赖这三个方法；
// 测试注入假循环，断言启动块被真的执行。
type loopHandle interface {
	Start() error
	Stop(ctx context.Context) (int64, error)
	Err() error
}

// newLoop 是执行循环的构造接缝。删除 Run 的启动块时测试必红：
// 假循环收不到 Start/Stop。
var newLoop = func(stack *Stack, interval time.Duration, limit int) loopHandle {
	return appworker.NewLoop(stack.Worker, stack.Worker, clock.System{},
		stack.EngineState, interval, limit)
}

// NewServer 装配进程但不启动它。
// 测试通过返回的 server 绑定临时端口。
// 每次调用都完整装配一次；生产路径 Run 不调用它（见 Run 的「一次装配」）。
func NewServer(cfg *config.Config, logger *slog.Logger) (*http.Server, error) {
	if logger == nil {
		logger = slog.Default()
	}
	stack, err := buildStack(cfg, logger)
	if err != nil {
		return nil, err
	}
	return newServerFromStack(cfg, stack, true), nil
}

// HTTP 服务器超时预算。
// 写超时是 SSE 清本次连接截止时间前的上限，也是慢客户端被切断的时刻；
// 数值只在常量里出现一次，独立校验见 timeouts_test.go。
const (
	httpReadHeaderTimeout = 5 * time.Second
	httpReadTimeout       = 15 * time.Second
	httpWriteTimeout      = 30 * time.Second
	httpIdleTimeout       = 60 * time.Second
)

// newServerFromStack 用已装配好的 Stack 构造未启动的 server。
//
// closeOnShutdown 决定 HTTP 关闭是否释放连接池：
//   - NewServer 传 true：调用方没有显式收尾，Shutdown 必须释放池。
//   - Run 传 false：池只在 worker 在飞结算完成后由 stopStack 关闭。
//     Shutdown 提前关池会让 loop.Stop 的 CountRunning 报 closed pool，
//     在飞清零失败（2026-10-28 部署 e2e 实测抓到）。
func newServerFromStack(cfg *config.Config, stack *Stack, closeOnShutdown bool) *http.Server {
	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           stack.Engine,
		ReadHeaderTimeout: httpReadHeaderTimeout,
		ReadTimeout:       httpReadTimeout,
		WriteTimeout:      httpWriteTimeout,
		IdleTimeout:       httpIdleTimeout,
	}
	if closeOnShutdown {
		srv.RegisterOnShutdown(stack.Close)
	}
	return srv
}

const (
	// startupCapacityWindow 是启动容量报告的评估窗口：默认签到窗口
	// 06:30-07:50。窗口可被 DB 设置覆盖，启动阶段只报默认窗口口径；
	// 真实容量在每次计划 Build 时按生效窗口计算。
	startupCapacityWindow = time.Duration(
		coreschedule.DefaultSignWindowEndMinute-coreschedule.DefaultSignWindowStartMinute,
	) * time.Minute
	// 并发数严格超过出口拐点的两倍时告警。
	rateKneeSlack = 2.0
)

// workerCycle 用平均尝试耗时估算整批执行时间。并发通道共享一次轮询等待。
func workerCycle(avg time.Duration) time.Duration {
	if avg <= 0 {
		return 0
	}
	return avg + workerPollInterval
}

// reportConfiguredCapacity 在启动时记录默认签到窗口的配置容量，并在
// worker 明显超过出口拐点时告警。只写日志，不阻断启动，不读取凭据。
func reportConfiguredCapacity(log *slog.Logger, cfg *config.Config) {
	// 真实计划会按 EdgeFront/EdgeBack 从窗口两端各让出一段，启动报告
	// 也扣掉这两段，避免和日切 capacity_shortfall 的口径相差一分钟以上。
	// DB 覆盖仍只在计划构建时生效，启动阶段只报默认参数口径。
	window := startupCapacityWindow - cfg.EdgeFront - cfg.EdgeBack
	if window <= 0 {
		window = startupCapacityWindow
	}
	cycle := workerCycle(cfg.AvgAttempt)
	util := corecapacity.UtilDefault
	capacity := corecapacity.Capacity(window, cfg.Workers, cycle, cfg.EgressRate, util)
	binding := corecapacity.BindingOf(window, cfg.Workers, cycle, cfg.EgressRate, util)
	log.Info("configured sign-window schedule capacity",
		logfield.KeyEvent, "assembly.capacity_configured",
		logfield.KeyWorkers, cfg.Workers,
		logfield.KeyDurationMS, cfg.AvgAttempt.Milliseconds(),
		logfield.KeyRate, cfg.EgressRate,
		logfield.KeyUtil, util,
		logfield.KeyWindowSeconds, int(window.Seconds()),
		logfield.KeyCapacity, capacity,
		logfield.KeyBinding, string(binding),
	)
	if cfg.AvgAttempt > 0 && cfg.EgressRate > 0 {
		knee := cfg.EgressRate * cycle.Seconds()
		if float64(cfg.Workers) > rateKneeSlack*knee {
			log.Warn("workers are above the egress-rate knee; extra workers add latency headroom, not sign-window capacity",
				logfield.KeyEvent, "assembly.capacity_rate_bound",
				logfield.KeyWorkers, cfg.Workers,
				logfield.KeyDurationMS, cfg.AvgAttempt.Milliseconds(),
				logfield.KeyRate, cfg.EgressRate,
				logfield.KeyCapacity, capacity,
				logfield.KeyBinding, string(binding),
			)
		}
	}
}

// shutdownBudget 是优雅关闭的总预算：停执行循环与停 HTTP 并行，
// 各自在预算内收尾，超时不再等。
const shutdownBudget = 10 * time.Second
