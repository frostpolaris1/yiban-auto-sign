package audit_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	appaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/audit"
	coreaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/audit"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/errs"
	corescope "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/scope"
)

// fakeLister 记录查询并返回固定页。
type fakeLister struct {
	rows        []coreaudit.LogRow
	next        string
	total       int64
	query       coreaudit.LogQuery
	countQ      coreaudit.LogQuery
	err         error
	countErr    error
	called      int
	countCalled int
}

func (f *fakeLister) ListLogs(_ context.Context, query coreaudit.LogQuery) ([]coreaudit.LogRow, string, error) {
	f.called++
	f.query = query
	if f.err != nil {
		return nil, "", f.err
	}
	return f.rows, f.next, nil
}

func (f *fakeLister) CountLogs(_ context.Context, query coreaudit.LogQuery) (int64, error) {
	f.countCalled++
	f.countQ = query
	if f.countErr != nil {
		return 0, f.countErr
	}
	return f.total, nil
}

func newReader(t *testing.T, lister *fakeLister) *appaudit.Reader {
	t.Helper()
	reader, err := appaudit.NewReader(lister)
	if err != nil {
		t.Fatalf("NewReader: %v", err)
	}
	return reader
}

// actor 过滤值按写入口径掩码：完整邮箱变成存储标签。
func TestListMasksActorFilter(t *testing.T) {
	cases := map[string]string{
		"alice@example.com":  "a***@example.com",
		"ALICE@example.com":  "a***@example.com",
		" a***@example.com ": "a***@example.com",
		"unknown":            "unknown",
		"":                   "",
	}
	for input, want := range cases {
		lister := &fakeLister{}
		_, err := newReader(t, lister).List(context.Background(), appaudit.ListFilter{Scope: corescope.Master(), Actor: input})
		if err != nil {
			t.Fatalf("List(%q): %v", input, err)
		}
		if lister.query.Actor != want {
			t.Fatalf("actor filter %q -> %q, want %q", input, lister.query.Actor, want)
		}
	}
}

// actor_user_id 过滤统一小写后下传；形状不符直接 400，不下发查询。
func TestListActorUserIDFilter(t *testing.T) {
	const want = "aa11bb22-cc33-4455-6677-889900aabbcc"
	lister := &fakeLister{}
	if _, err := newReader(t, lister).List(context.Background(), appaudit.ListFilter{
		Scope: corescope.Master(), ActorUserID: " " + strings.ToUpper(want) + " ",
	}); err != nil {
		t.Fatalf("List(valid uuid): %v", err)
	}
	if lister.query.ActorUserID != want || lister.countQ.ActorUserID != want {
		t.Fatalf("query id = %q / count id = %q, want %q", lister.query.ActorUserID, lister.countQ.ActorUserID, want)
	}
	for _, bad := range []string{"nope", want[:len(want)-1], "13800138000"} {
		lister := &fakeLister{}
		_, err := newReader(t, lister).List(context.Background(), appaudit.ListFilter{
			Scope: corescope.Master(), ActorUserID: bad,
		})
		var appErr *errs.Error
		if !errors.As(err, &appErr) || appErr.Code != errs.CodeValidation {
			t.Fatalf("List(%q) err = %v, want validation", bad, err)
		}
		if lister.called != 0 || lister.countCalled != 0 {
			t.Fatalf("List(%q) must not reach the repo", bad)
		}
	}
}

// detail 出口过掩码：手机号与邮箱不得原样回给客户端。
func TestListMasksDetail(t *testing.T) {
	lister := &fakeLister{rows: []coreaudit.LogRow{{
		ID: 1, TS: time.Date(2026, 11, 4, 8, 0, 0, 0, time.UTC), Action: "auth.login",
		ActorLabel: "a***@example.com",
		Detail:     `{"reason":"联系电话 13900139000 邮箱 alice@example.com"}`,
	}}}
	page, err := newReader(t, lister).List(context.Background(), appaudit.ListFilter{Scope: corescope.Master()})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	detail := page.Items[0].Detail
	if strings.Contains(detail, "13900139000") || strings.Contains(detail, "alice@example.com") {
		t.Fatalf("detail leaked PII: %q", detail)
	}
	if !strings.Contains(detail, "139****9000") || !strings.Contains(detail, "a***@example.com") {
		t.Fatalf("detail was not masked as expected: %q", detail)
	}
}

// 缺省 limit 是 50；显式越界 400。
func TestListLimit(t *testing.T) {
	lister := &fakeLister{}
	if _, err := newReader(t, lister).List(context.Background(), appaudit.ListFilter{Scope: corescope.Master()}); err != nil {
		t.Fatalf("List: %v", err)
	}
	if lister.query.Limit != 50 {
		t.Fatalf("limit = %d, want 50", lister.query.Limit)
	}
	for _, limit := range []int{-1, 201} {
		_, err := newReader(t, &fakeLister{}).List(context.Background(), appaudit.ListFilter{Scope: corescope.Master(), Limit: limit})
		var appErr *errs.Error
		if !errors.As(err, &appErr) || appErr.Code != errs.CodeValidation {
			t.Fatalf("limit %d err = %v, want validation_failed", limit, err)
		}
	}
}

// 负向：超长 action/actor 与倒置时间界都是 400，且不读仓储。
func TestListRejectsInvalidFilters(t *testing.T) {
	from := time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC)
	to := from.Add(-time.Hour)
	cases := map[string]appaudit.ListFilter{
		"long action": {Scope: corescope.Master(), Action: strings.Repeat("a", 129)},
		"long actor":  {Scope: corescope.Master(), Actor: strings.Repeat("a", 255)},
		"inverted":    {Scope: corescope.Master(), From: &from, To: &to},
	}
	for name, filter := range cases {
		t.Run(name, func(t *testing.T) {
			lister := &fakeLister{}
			_, err := newReader(t, lister).List(context.Background(), filter)
			var appErr *errs.Error
			if !errors.As(err, &appErr) || appErr.Code != errs.CodeValidation {
				t.Fatalf("err = %v, want validation_failed", err)
			}
			if lister.called != 0 {
				t.Fatal("invalid filter reached the repository")
			}
		})
	}
}

// 未知 action 不报错：返回空页。
func TestListUnknownActionIsEmpty(t *testing.T) {
	lister := &fakeLister{}
	page, err := newReader(t, lister).List(context.Background(), appaudit.ListFilter{Scope: corescope.Master(), Action: "auth.nope"})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(page.Items) != 0 || page.NextCursor != "" {
		t.Fatalf("page = %+v, want empty", page)
	}
	if lister.query.Action != "auth.nope" {
		t.Fatalf("action = %q", lister.query.Action)
	}
}

// 时间界、目标与游标原样透传，游标由仓储解释；计数忽略游标。
func TestListPassesBoundsAndCursor(t *testing.T) {
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	lister := &fakeLister{next: "next-cursor", total: 42}
	page, err := newReader(t, lister).List(context.Background(), appaudit.ListFilter{Scope: corescope.Master(),
		From: &from, To: &to, Target: "account-1", Cursor: "opaque", Limit: 10,
	})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if lister.query.From == nil || !lister.query.From.Equal(from) ||
		lister.query.To == nil || !lister.query.To.Equal(to) {
		t.Fatalf("bounds = %v/%v", lister.query.From, lister.query.To)
	}
	if lister.query.Cursor != "opaque" || page.NextCursor != "next-cursor" {
		t.Fatalf("cursor passthrough failed: query=%q next=%q", lister.query.Cursor, page.NextCursor)
	}
	if lister.query.Target != "account-1" {
		t.Fatalf("target = %q, want account-1", lister.query.Target)
	}
	if lister.countQ.Cursor != "" || lister.countQ.Target != "account-1" {
		t.Fatalf("count query = %+v, want the same filters without a cursor", lister.countQ)
	}
	if page.Total != 42 {
		t.Fatalf("total = %d, want 42", page.Total)
	}
}

// 超长 target 是 400，且不读仓储。
func TestListRejectsLongTarget(t *testing.T) {
	lister := &fakeLister{}
	_, err := newReader(t, lister).List(context.Background(), appaudit.ListFilter{Scope: corescope.Master(),
		Target: strings.Repeat("a", 129),
	})
	var appErr *errs.Error
	if !errors.As(err, &appErr) || appErr.Code != errs.CodeValidation {
		t.Fatalf("err = %v, want validation_failed", err)
	}
	if lister.called != 0 || lister.countCalled != 0 {
		t.Fatal("invalid target reached the repository")
	}
}

// SkipTotal 只省计数：行与游标照常返回，Total 归零，计数端口零调用。
func TestListSkipTotal(t *testing.T) {
	row := coreaudit.LogRow{ID: 7, TS: time.Date(2026, 11, 4, 8, 0, 0, 0, time.UTC), Action: "auth.login"}
	lister := &fakeLister{rows: []coreaudit.LogRow{row}, next: "c-2", total: 99}
	page, err := newReader(t, lister).List(context.Background(), appaudit.ListFilter{
		Scope: corescope.Master(), SkipTotal: true,
	})
	if err != nil {
		t.Fatalf("List(SkipTotal): %v", err)
	}
	if lister.countCalled != 0 {
		t.Fatalf("CountLogs called %d times with SkipTotal, want 0", lister.countCalled)
	}
	if page.Total != 0 || len(page.Items) != 1 || page.Items[0].ID != 7 || page.NextCursor != "c-2" {
		t.Fatalf("page = %+v, want row + cursor with zero total", page)
	}
	// 对照组：默认口径仍然计数。
	lister = &fakeLister{rows: []coreaudit.LogRow{row}, total: 99}
	if _, err := newReader(t, lister).List(context.Background(), appaudit.ListFilter{Scope: corescope.Master()}); err != nil {
		t.Fatalf("List(default): %v", err)
	}
	if lister.countCalled != 1 || lister.query.Cursor != "" {
		t.Fatalf("default path must still count once with a cursor-free query, got %d", lister.countCalled)
	}
}

// 计数错误原样上抛。
func TestListPropagatesCountError(t *testing.T) {
	boom := errors.New("count failed")
	_, err := newReader(t, &fakeLister{countErr: boom}).List(context.Background(), appaudit.ListFilter{Scope: corescope.Master()})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want count error", err)
	}
}

// 仓储错误原样上抛。
func TestListPropagatesRepoError(t *testing.T) {
	boom := errors.New("boom")
	_, err := newReader(t, &fakeLister{err: boom}).List(context.Background(), appaudit.ListFilter{Scope: corescope.Master()})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
}

// admin 作用域原样进入列表与计数查询：绑定校一字不动。
func TestListPassesAdminScope(t *testing.T) {
	lister := &fakeLister{}
	if _, err := newReader(t, lister).List(context.Background(), appaudit.ListFilter{
		Scope: corescope.Admin([]string{"school-a", "school-b"}),
	}); err != nil {
		t.Fatalf("List: %v", err)
	}
	if kind := lister.query.Scope.Kind(); kind != corescope.KindAdmin {
		t.Fatalf("kind = %v, want admin", kind)
	}
	if got := lister.query.Scope.SchoolIDs(); len(got) != 2 || got[0] != "school-a" || got[1] != "school-b" {
		t.Fatalf("schools = %v, want [school-a school-b]", got)
	}
	if kind := lister.countQ.Scope.Kind(); kind != corescope.KindAdmin {
		t.Fatalf("count kind = %v, want admin", kind)
	}
	if got := lister.countQ.Scope.SchoolIDs(); len(got) != 2 || got[0] != "school-a" {
		t.Fatalf("count schools = %v, want the same binding", got)
	}
}

// master 作用域原样进入查询。
func TestListPassesMasterScope(t *testing.T) {
	lister := &fakeLister{}
	if _, err := newReader(t, lister).List(context.Background(), appaudit.ListFilter{
		Scope: corescope.Master(),
	}); err != nil {
		t.Fatalf("List: %v", err)
	}
	if lister.query.Scope.Kind() != corescope.KindMaster || lister.countQ.Scope.Kind() != corescope.KindMaster {
		t.Fatalf("scope = %v, want master", lister.query.Scope.Kind())
	}
}

// user 作用域不开放：403 且仓储零调用（列表与计数都没有）。
func TestListRejectsUserScope(t *testing.T) {
	lister := &fakeLister{}
	_, err := newReader(t, lister).List(context.Background(), appaudit.ListFilter{
		Scope: corescope.User("11111111-1111-1111-1111-111111111111"),
	})
	var appErr *errs.Error
	if !errors.As(err, &appErr) || appErr.Code != errs.CodeForbidden {
		t.Fatalf("err = %v, want forbidden", err)
	}
	if !strings.Contains(err.Error(), "audit logs are scoped to master and admin") {
		t.Fatalf("err = %v, want the scope message", err)
	}
	if lister.called != 0 || lister.countCalled != 0 {
		t.Fatal("user scope reached the repository")
	}
}

// 零值作用域是 500：没解析出作用域不能被当成 master 全量。
func TestListRejectsInvalidScope(t *testing.T) {
	lister := &fakeLister{}
	_, err := newReader(t, lister).List(context.Background(), appaudit.ListFilter{})
	var appErr *errs.Error
	if !errors.As(err, &appErr) || appErr.Code != errs.CodeInternal {
		t.Fatalf("err = %v, want internal_error", err)
	}
	if strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v", err)
	}
	if lister.called != 0 || lister.countCalled != 0 {
		t.Fatal("invalid scope reached the repository")
	}
}
