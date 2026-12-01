package pg_test

// 审计 actor_user_id 过滤 e2e：id 过滤只返回本人行、NULL 主体行不匹配任何
// id、计数与列表同口径；游标翻页与 id 过滤共存（占位符编号若错位，第二页
// 会直接漏行或报错）。真 uuid 之外的文本由 ::uuid cast 挡下。

import (
	"context"
	"testing"
	"time"

	coreaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/audit"
	corescope "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/scope"
)

const (
	filterActorA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	filterActorB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	filterActorC = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
)

// appendActorAudit 追加一行带主体 id 的审计；actorUserID 空串落 NULL。
func appendActorAudit(t *testing.T, e *testEnv, ts time.Time, actorUserID, label string) coreaudit.Row {
	t.Helper()
	var row coreaudit.Row
	err := e.db.InTx(e.ctx, func(ctx context.Context) error {
		var err error
		row, err = e.audits.Append(ctx, coreaudit.Entry{
			TS:          ts,
			ActorUserID: actorUserID,
			ActorRole:   "user",
			ActorLabel:  label,
			Action:      coreaudit.ActionAuthLogin,
			TargetType:  "user",
			TargetID:    actorUserID,
			Detail:      map[string]any{"field": "role"},
		})
		return err
	})
	if err != nil {
		t.Fatalf("append actor audit: %v", err)
	}
	return row
}

func TestAuditLogListActorFilterE2E(t *testing.T) {
	e := newEnv(t)
	base := time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)

	a1 := appendActorAudit(t, e, base, filterActorA, "a***@example.com")
	b1 := appendActorAudit(t, e, base.Add(time.Minute), filterActorB, "b***@example.com")
	a2 := appendActorAudit(t, e, base.Add(2*time.Minute), filterActorA, "a***@example.com")
	a3 := appendActorAudit(t, e, base.Add(3*time.Minute), filterActorA, "a***@example.com")
	n1 := appendActorAudit(t, e, base.Add(4*time.Minute), "", "s***@example.com")

	master := corescope.Master()
	// 基线：无 id 过滤看得到全部五行（含 NULL 主体行）。
	all, _, err := e.audits.ListLogs(e.ctx, coreaudit.LogQuery{Scope: master, Limit: 50})
	if err != nil {
		t.Fatalf("unfiltered ListLogs: %v", err)
	}
	if len(all) != 5 {
		t.Fatalf("unfiltered rows = %d, want 5", len(all))
	}

	// id 过滤只返回本人行，且按时间倒序。
	rows, _, err := e.audits.ListLogs(e.ctx, coreaudit.LogQuery{Scope: master, Limit: 50, ActorUserID: filterActorA})
	if err != nil {
		t.Fatalf("actor A ListLogs: %v", err)
	}
	if len(rows) != 3 || rows[0].ID != a3.ID || rows[1].ID != a2.ID || rows[2].ID != a1.ID {
		t.Fatalf("actor A rows = %v, want a3,a2,a1", idsOf(rows))
	}
	ids := map[int64]bool{b1.ID: false, n1.ID: false}
	for _, row := range rows {
		delete(ids, row.ID)
	}
	if len(ids) != 2 {
		t.Fatal("actor filter leaked foreign or NULL-actor rows")
	}
	if total, err := e.audits.CountLogs(e.ctx, coreaudit.LogQuery{Scope: master, ActorUserID: filterActorA}); err != nil || total != 3 {
		t.Fatalf("actor A CountLogs = (%d, %v), want (3, nil)", total, err)
	}
	if total, err := e.audits.CountLogs(e.ctx, coreaudit.LogQuery{Scope: master}); err != nil || total != 5 {
		t.Fatalf("unfiltered CountLogs = (%d, %v), want (5, nil)", total, err)
	}
	// 从未出现的 id 是空结果，而不是全量。
	none, _, err := e.audits.ListLogs(e.ctx, coreaudit.LogQuery{Scope: master, Limit: 50, ActorUserID: filterActorC})
	if err != nil || len(none) != 0 {
		t.Fatalf("unknown actor rows = (%d, %v), want (0, nil)", len(none), err)
	}

	// 组合过滤：id + 时间界，计数同口径。
	from := base.Add(90 * time.Second)
	rows, _, err = e.audits.ListLogs(e.ctx, coreaudit.LogQuery{Scope: master, Limit: 50, ActorUserID: filterActorA, From: &from})
	if err != nil {
		t.Fatalf("actor A + from ListLogs: %v", err)
	}
	if len(rows) != 2 || rows[0].ID != a3.ID || rows[1].ID != a2.ID {
		t.Fatalf("actor A windowed rows = %v, want a3,a2", idsOf(rows))
	}
	if total, err := e.audits.CountLogs(e.ctx, coreaudit.LogQuery{Scope: master, ActorUserID: filterActorA, From: &from}); err != nil || total != 2 {
		t.Fatalf("actor A windowed CountLogs = (%d, %v), want (2, nil)", total, err)
	}

	// 翻页 × id 过滤：每页一行也要始终只见本人。
	page1, cursor, err := e.audits.ListLogs(e.ctx, coreaudit.LogQuery{Scope: master, Limit: 1, ActorUserID: filterActorA})
	if err != nil {
		t.Fatalf("actor A page 1: %v", err)
	}
	if len(page1) != 1 || page1[0].ID != a3.ID || cursor == "" {
		t.Fatalf("actor A page 1 = %v cursor=%q, want a3 with cursor", idsOf(page1), cursor)
	}
	page2, cursor2, err := e.audits.ListLogs(e.ctx, coreaudit.LogQuery{Scope: master, Limit: 1, ActorUserID: filterActorA, Cursor: cursor})
	if err != nil {
		t.Fatalf("actor A page 2: %v", err)
	}
	if len(page2) != 1 || page2[0].ID != a2.ID {
		t.Fatalf("actor A page 2 = %v, want a2 (cursor/placeholder interplay)", idsOf(page2))
	}
	page3, cursor3, err := e.audits.ListLogs(e.ctx, coreaudit.LogQuery{Scope: master, Limit: 1, ActorUserID: filterActorA, Cursor: cursor2})
	if err != nil {
		t.Fatalf("actor A page 3: %v", err)
	}
	if len(page3) != 1 || page3[0].ID != a1.ID || cursor3 != "" {
		t.Fatalf("actor A page 3 = %v cursor=%q, want a1 without cursor", idsOf(page3), cursor3)
	}

	// 过滤词精确匹配、大小写敏感：大写形态查不到小写写入的行。
	// 与导出审计"记原值或 unmatched、不改写"的口径配对（单测侧钉审计）。
	caps, _, err := e.audits.ListLogs(e.ctx, coreaudit.LogQuery{Scope: master, Limit: 50, Action: "AUTH.LOGIN"})
	if err != nil {
		t.Fatalf("uppercase action ListLogs: %v", err)
	}
	if len(caps) != 0 {
		t.Fatalf("uppercase action rows = %v, want none (case-sensitive WHERE)", idsOf(caps))
	}
	if total, err := e.audits.CountLogs(e.ctx, coreaudit.LogQuery{Scope: master, Action: "AUTH.LOGIN"}); err != nil || total != 0 {
		t.Fatalf("uppercase action CountLogs = (%d, %v), want (0, nil)", total, err)
	}

	// 非 uuid 文本在仓储层也被 cast 挡下，不会退化成全量。
	if _, _, err := e.audits.ListLogs(e.ctx, coreaudit.LogQuery{Scope: master, Limit: 50, ActorUserID: "TRUE OR 1=1"}); err == nil {
		t.Fatal("non-uuid actor_user_id must fail at the repo")
	}
}

func idsOf(rows []coreaudit.LogRow) []int64 {
	ids := make([]int64, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	return ids
}
