package schedule_test

// 计划构建的审计链（T10）：Build 成功落库必须与计划写同事务追加一条
// schedule.plan_build；操作者来自 Input.Actor，零值是系统引擎；
// 审计失败整批失败（fail-closed）。

import (
	"context"
	"errors"
	"testing"

	coreaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/audit"
)

func TestBuildAppendsPlanBuildAudit(t *testing.T) {
	w := &fakeWindowStore{task: enabledTask()}
	p := &fakePlanStore{}
	d := &fakeDiscover{window: platformWindow(6, 30, 7, 50)}
	svc, audit := newServiceWithAudit(t, w, p, fakeAccounts{ids: []string{"a1"}}, d)
	in := baseInput()
	actor := testActor("user-9")
	in.Actor = actor

	built, err := svc.Build(context.Background(), in)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(audit.entries) != 1 {
		t.Fatalf("审计行数 = %d, want 1", len(audit.entries))
	}
	if audit.outsideTx != 0 {
		t.Fatalf("Append 发生在事务外 %d 次：审计必须是事务最后一条语句", audit.outsideTx)
	}
	got := audit.entries[0]
	if got.Action != coreaudit.ActionSchedulePlanBuild {
		t.Fatalf("action = %q, want %q", got.Action, coreaudit.ActionSchedulePlanBuild)
	}
	if got.SchoolID != "school-1" || got.TargetType != "school_task" || got.TargetID != "task-1" {
		t.Fatalf("目标 = school %q type %q id %q", got.SchoolID, got.TargetType, got.TargetID)
	}
	if got.ActorUserID != actor.UserID || got.ActorRole != actor.Role || got.ActorLabel != actor.Label {
		t.Fatalf("主体 = %+v, want %+v", got, actor)
	}
	if got.Detail["field"] != "plan" || got.Detail["count"] != int64(len(built.Rows)) {
		t.Fatalf("detail = %#v, want field=plan count=%d", got.Detail, len(built.Rows))
	}
	if got.TS.IsZero() {
		t.Fatal("审计时间戳不得为零值")
	}
}

func TestBuildAuditUsesEngineActorWhenAbsent(t *testing.T) {
	w := &fakeWindowStore{task: enabledTask()}
	svc, audit := newServiceWithAudit(t, w, &fakePlanStore{},
		fakeAccounts{ids: []string{"a1"}}, &fakeDiscover{window: platformWindow(6, 30, 7, 50)})
	if _, err := svc.Build(context.Background(), baseInput()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(audit.entries) != 1 {
		t.Fatalf("审计行数 = %d, want 1", len(audit.entries))
	}
	got := audit.entries[0]
	if got.ActorLabel != "engine" || got.ActorUserID != "" || got.ActorRole != "" {
		t.Fatalf("主体 = user %q role %q label %q, want engine", got.ActorUserID, got.ActorRole, got.ActorLabel)
	}
}

func TestBuildFailsClosedWhenAuditAppendFails(t *testing.T) {
	w := &fakeWindowStore{task: enabledTask()}
	svc, audit := newServiceWithAudit(t, w, &fakePlanStore{},
		fakeAccounts{ids: []string{"a1"}}, &fakeDiscover{window: platformWindow(6, 30, 7, 50)})
	audit.appendErr = errors.New("audit chain unavailable")
	if _, err := svc.Build(context.Background(), baseInput()); err == nil {
		t.Fatal("审计失败必须上抛，不得返回成功预览")
	}
	if len(audit.entries) != 1 {
		t.Fatalf("Append 尝试次数 = %d, want 1", len(audit.entries))
	}
	if got := audit.entries[0].TS; got.IsZero() {
		t.Fatal("审计时间戳不得为零值")
	}
}
