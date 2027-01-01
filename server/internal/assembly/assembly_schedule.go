package assembly

// 排期域装配：任务仓储、计划、自选时间片、统计与执行监控。
//
// # 功能
// buildScheduleStore 构造 worker 与计划共用的排期仓储，并登记队列积压族；
// buildSchedule 构造计划与自选用例、运行页检索、执行监控与日切 cron。
//
// # 归属
// 组合根的排期域，仅 Build 调用；仓储先于 worker 构造（worker 的 Store 是它）。
//
// # 口径
// 队列计数与到期判定取装配时钟与时区，与 EngineSnapshot 同源；
// 日切关闭预算 10s，与优雅关闭总预算分开。

import (
	"context"
	"fmt"
	"time"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/pg"
	appschedule "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/schedule"
	appsettings "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/settings"
	appstats "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/stats"
	apptimepref "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/timepref"
	appworker "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/worker"
	corecapacity "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/capacity"
	coreplan "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/plan"
	coreschedule "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/schedule"
	schedulehttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/schedule"
)

// buildScheduleStore 构造排期仓储并登记队列积压族。
// 回收冷却让慢提交先写完终态，避免回收行被下一个执行体立刻领走。
func (s *buildState) buildScheduleStore() {
	cfg, clk, db, audits, loc, mx := s.cfg, s.clk, s.db, s.audits, s.loc, s.mx
	// 排期仓储同时是 worker 的 Store：凭据错结算要写账号状态与引擎审计，
	// 故注入审计仓储。缺它时结算报错（不静默跳过审计）。
	scheduleRepo := pg.NewScheduleRepoWithAudit(db, audits).
		WithLease(cfg.TaskLease).
		// 回收冷却：租约到期不等于持有者已死。落点=now+grace 让慢提交
		// 先写完终态，否则回收来的行下一 tick 就被第二个执行体领走。
		WithReclaimGrace(cfg.ReclaimGrace)
	// 队列积压族：scrape 时读一次 sign_tasks 计数，无后台刷新。
	// 业务日与到期判定都取装配时钟与时区，与 EngineSnapshot 同源。
	mx.RegisterQueue(func(ctx context.Context) (coreschedule.QueueCounts, error) {
		now := clk.Now()
		return scheduleRepo.QueueCounts(ctx, now.In(loc).Format("2006-01-02"), now)
	})
	s.scheduleRepo = scheduleRepo
}

// buildSchedule 构造计划、自选、统计、运行页检索、执行监控与日切 cron。
func (s *buildState) buildSchedule() error {
	cfg, logger, clk, db, audits, loc := s.cfg, s.logger, s.clk, s.db, s.audits, s.loc
	settingsResolver := s.settingsResolver
	scheduleRepo := s.scheduleRepo
	broker, notificationDispatcher := s.broker, s.notificationDispatcher
	accountSvc, gated := s.accountSvc, s.gated
	adminSvc, authSvc := s.adminSvc, s.authSvc
	settingsSvc, pausedGate := s.settingsSvc, s.pausedGate

	prefRepo := pg.NewTimePrefRepo(db)
	// 标准窗口对的每请求解析（DB 覆盖行>core 常量；半对整对回退）。
	// **单一闭包**同时喂计划 fallback 与自选展示窗（3b 复审 F1：
	// 默认窗可写回后，两处必须同源，不得各持一份常量）。
	defaultWindowPair := func(ctx context.Context) (int, int, error) {
		return settingsResolver.ResolveSignWindow(ctx,
			coreschedule.DefaultSignWindowStartMinute, coreschedule.DefaultSignWindowEndMinute)
	}
	scheduleSvc, err := appschedule.NewService(appschedule.Deps{
		Windows:  scheduleRepo,
		Plans:    scheduleRepo,
		Accounts: scheduleRepo,
		Discover: scheduleDiscoverer{provider: gated, accounts: accountSvc, tasks: scheduleRepo, Logger: logger},
		Prefs:    prefRepo,
		// 用户自选读面的当日账号/任务解析：与计划仓储同源。
		Self: scheduleRepo,
		Tx:   db,
		// P2-3 注入面：人工窗口覆盖与审计链同事务。缺端口时写覆盖面
		// fail-closed 回内部错误（不得静默跳过审计）。
		Audit: audits,
		Clock: clk,
		// P6 注入面：计划事件发布。缺端口时不发事件。
		Notifier: ScheduleNotifier{Broker: broker, Clock: clk},
		// 0v8 B 注入面：容量缺口通知。缺端口时不投递。
		CapacityAlerts: notificationDispatcher,
		// 3b 注入面：fallback 窗口的全局默认值每请求解析
		//（DB 覆盖行>core 常量；半对整对回退）。缺端口时行为与常量一致。
		Defaults: defaultWindowPair,
		// 容量口径：已绑定且启用的出口行数。每个出口独立 GCRA 桶，
		// 合计吞吐 = YIBAN_EGRESS_RATE × N；每次预览/构建现读。
		// 零绑定的新行不计：粘性绑定下它不承载账号，提前计容会漏截行。
		EgressCount: pg.NewEgressRepo(db).CountUsable,
		// 显式手动面写库前判急停：与 worker/交互面同一闭包。
		Paused: pausedGate,
		// 窗口发现失败的原因进日志（OCR M1）。
		Logger: logger,
	})
	if err != nil {
		return fmt.Errorf("assembly: schedule service: %w", err)
	}
	prefSvc, err := apptimepref.NewService(apptimepref.Deps{
		Store: prefRepo, Clock: clk,
		Allow: func(ctx context.Context) (bool, error) {
			// sett2：自选开关每请求读 DB 覆盖行，行缺失回 env 值。
			return settingsResolver.ResolveBool(ctx, appsettings.KeyScheduleAllowTimePref, cfg.AllowTimePref)
		},
		// 3b F1：展示窗与计划 fallback 窗共用同一解析闭包（同源防漂移）。
		Window:   defaultWindowPair,
		Cooldown: cfg.TimePrefCooldown,
		Audit:    audits,
		Tx:       db,
	})
	if err != nil {
		return fmt.Errorf("assembly: time preference service: %w", err)
	}
	statsSvc, err := appstats.NewService(pg.NewStatsRepo(db))
	if err != nil {
		return fmt.Errorf("assembly: stats service: %w", err)
	}
	// 每片槽数取一个 5 分钟片的原始吞吐（util=1）。
	// 与容量公式同源：容量只是把全窗吞吐再乘利用系数。
	cycle := workerCycle(cfg.AvgAttempt)
	slots := corecapacity.Capacity(coreplan.SlotSpan, cfg.Workers, cycle, cfg.EgressRate, 1.0)
	if slots < 1 {
		slots = 1
	}
	planning := schedulehttp.NewHandler(scheduleSvc, prefSvc, adminSvc, schedulehttp.Config{
		Location: loc, Clock: clk, Workers: cfg.Workers, Avg: cycle,
		Rate: cfg.EgressRate, Util: corecapacity.UtilDefault,
		// SignDist 不再持静态副本：每请求经 Overrides 读 DB（缺行=front）。
		SlotsPerSlice: slots, UsePrefs: cfg.AllowTimePref,
		EdgeFront: cfg.EdgeFront, EdgeBack: cfg.EdgeBack,
		// sett2/3c：可写回键每请求解析（DB 覆盖 env）；静态值仍是 env 兜底。
		Overrides: settingsOverrides{resolver: settingsResolver, cfg: cfg},
		Logger:    logger,
	}).WithStats(statsSvc)
	s.planning = planning
	// 运行页任务检索：只读，与计划用例共用排期仓储。
	taskLib := schedulehttp.NewTasksHandler(
		appschedule.NewTaskQuery(scheduleRepo, clk, loc), adminSvc,
		schedulehttp.Config{Location: loc, Clock: clk})
	s.taskLib = taskLib
	// 执行监控：快照用例与循环进程时刻同一实例（UX-5）。
	// 3a：快照带全局暂停态（settings 行 engine.paused），写面挂二次口令
	// （暂停与恢复都仅 master；写与审计同事务在用例层）。
	engineState := appworker.NewEngineState()
	s.engineState = engineState
	engineLib := schedulehttp.NewEngineHandler(
		appschedule.NewEngineQuery(scheduleRepo, clk, loc), engineState, adminSvc).
		WithPauseGate(settingsSvc, authSvc)
	s.engineLib = engineLib
	// 日切构建：启动补建 + 业务日 00:10 定时。参数与 HTTP 建计划同源。
	daily, err := appschedule.NewDailyCron(&appschedule.DailyBuilder{
		Service: scheduleSvc, Tasks: scheduleRepo, Clock: clk, Location: loc,
		// P0-3：日切铺行后刷新 sign_tasks 统计（失败只 Warn）。
		Analyzer: scheduleRepo,
		Params: appschedule.BuildParams{
			Workers: cfg.Workers, Avg: cycle, Rate: cfg.EgressRate,
			Util: corecapacity.UtilDefault, SlotsPerSlice: slots, SignDist: appschedule.SignDistFront,
			UsePrefs: cfg.AllowTimePref, EdgeFront: cfg.EdgeFront, EdgeBack: cfg.EdgeBack,
		},
		// sett2：日切构建每次重读覆盖行；当日已铺行不回改，改值次日生效。
		Overrides: func(ctx context.Context) (appschedule.BuildOverrides, error) {
			return buildScheduleOverrides(ctx, settingsResolver, cfg)
		},
		// 3b：周末门关闭时如实记一行（不铺行不留日志就没有任何痕迹）。
		Logger: logger,
	}, logger)
	if err != nil {
		return fmt.Errorf("assembly: daily build cron: %w", err)
	}
	if err := daily.Start(); err != nil {
		return fmt.Errorf("assembly: start daily build cron: %w", err)
	}
	s.pushClose(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_ = daily.Stop(ctx)
		cancel()
	})
	return nil
}
