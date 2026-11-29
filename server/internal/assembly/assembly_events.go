package assembly

import (
	"context"

	appevents "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/events"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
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
