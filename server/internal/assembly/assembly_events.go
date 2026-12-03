package assembly

import (
	"context"
	"fmt"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/pg"
	appcalendar "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/calendar"
	appdiagnostic "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/diagnostic"
	appevents "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/events"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/auth"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	calendarhttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/calendar"
	eventshttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/events"
)

// 进程内事件总线的发布适配。
//
// # 功能
// WorkerNotifier 与 ScheduleNotifier 把执行循环与计划事件转成总线事件。
//
// # 归属
// 组合根适配；字段导出供 e2e 直接构造同形适配器。
//
// # 口径
// Publish 永不阻塞；失败只丢事件；At 取进程时钟。

// WorkerNotifier 把执行循环的任务事件转成总线事件。
// 组合根适配：只做执行循环事件 → 进程内总线的形状转换。
// Publish 永不阻塞；失败只丢事件。At 取进程时钟。
// 字段导出：e2e 直接构造同形适配器（w2c 套件）。
type WorkerNotifier struct {
	Broker *appevents.Broker
	Clock  clock.Clock
}

// TaskEvent 实现 appworker.Notifier。
func (n WorkerNotifier) TaskEvent(_ context.Context, schoolID, taskID, day, kind string, payload map[string]any) {
	n.Broker.Publish([]string{schoolID}, appevents.Event{
		Type: kind, SchoolID: schoolID, TaskID: taskID, Day: day,
		At: n.Clock.Now(), Payload: payload,
	})
}

// ScheduleNotifier 把计划事件转成总线事件。
// 组合根适配：只做计划事件 → 进程内总线的形状转换。
type ScheduleNotifier struct {
	Broker *appevents.Broker
	Clock  clock.Clock
}

// PlanEvent 实现 appschedule.Notifier。
func (n ScheduleNotifier) PlanEvent(_ context.Context, schoolID, taskID, day, kind string, payload map[string]any) {
	n.Broker.Publish([]string{schoolID}, appevents.Event{
		Type: kind, SchoolID: schoolID, TaskID: taskID, Day: day,
		At: n.Clock.Now(), Payload: payload,
	})
}

// buildEventsSurface 装配事件流、诊断轮询与签到日历端点。
// 事件总线本身在 Build 中先行创建：worker 与计划同时向它发布。
func (s *buildState) buildEventsSurface() error {
	cfg, clk, db, loc := s.cfg, s.clk, s.db, s.loc
	accountSvc, adminSvc := s.accountSvc, s.adminSvc
	broker, issuer := s.broker, s.issuer
	diagSvc, err := appdiagnostic.NewService(appdiagnostic.Deps{
		Accounts: accountSvc,
		Store:    pg.NewDiagnosticRepo(db),
		Clock:    clk,
		Location: loc,
	})
	if err != nil {
		return fmt.Errorf("assembly: diagnostic service: %w", err)
	}
	cookieName := auth.CookieName
	if cfg.InsecureCookies {
		cookieName = auth.InsecureCookieName
	}
	eventLib := eventshttp.NewHandler(broker, diagSvc, adminSvc, clk, nil).
		WithSessionResolver(issuer, cookieName)
	s.eventLib = eventLib
	calendarSvc, err := appcalendar.NewService(appcalendar.Deps{
		Store:    pg.NewCalendarRepo(db),
		Clock:    clk,
		Location: loc,
	})
	if err != nil {
		return fmt.Errorf("assembly: sign calendar service: %w", err)
	}
	calendarLib := calendarhttp.NewHandler(calendarSvc, adminSvc)
	s.calendarLib = calendarLib
	return nil
}
