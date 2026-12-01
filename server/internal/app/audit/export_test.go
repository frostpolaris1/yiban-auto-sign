package audit_test

// 导出用例单测：分页收集、上限截断、audit.export 落链口径与形状退化。
// 真库链路（掩码后的 detail、链写入）由 pg 与 cmd/server 的 e2e 咬合。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/app"
	appaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/audit"
	coreaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/audit"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/errs"
	corescope "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/scope"
)

// scriptPage 是导出循环消费的一页。
type scriptPage struct {
	rows []coreaudit.LogRow
	next string
}

// scriptedLister 按调用顺序返回预置页，并记录每一次查询。
// countCalls 钉住导出路径不做全量计数（每页一次 COUNT 是性能回归）。
type scriptedLister struct {
	pages      []scriptPage
	queries    []coreaudit.LogQuery
	countCalls int
	err        error
}

func (f *scriptedLister) ListLogs(_ context.Context, query coreaudit.LogQuery) ([]coreaudit.LogRow, string, error) {
	if f.err != nil {
		return nil, "", f.err
	}
	idx := len(f.queries)
	f.queries = append(f.queries, query)
	if idx >= len(f.pages) {
		return nil, "", errors.New("scriptedLister: script exhausted")
	}
	return f.pages[idx].rows, f.pages[idx].next, nil
}

func (f *scriptedLister) CountLogs(context.Context, coreaudit.LogQuery) (int64, error) {
	f.countCalls++
	return 0, nil
}

// recordingAppender 记下每一条追加；err 非空时失败。
type recordingAppender struct {
	entries []coreaudit.Entry
	err     error
}

func (a *recordingAppender) Append(_ context.Context, in coreaudit.Entry) (coreaudit.Row, error) {
	a.entries = append(a.entries, in)
	if a.err != nil {
		return coreaudit.Row{}, a.err
	}
	return coreaudit.Row{ID: 99, Action: string(in.Action)}, nil
}

// directTx 立即执行 fn：单测不模拟回滚，回滚由 pg e2e 保证。
type directTx struct{ calls int }

func (t *directTx) InTx(ctx context.Context, fn func(context.Context) error) error {
	t.calls++
	return fn(ctx)
}

func exportErrCode(t *testing.T, err error) errs.Code {
	t.Helper()
	var appErr *errs.Error
	if !errors.As(err, &appErr) {
		t.Fatalf("err is not an app error: %v", err)
	}
	return appErr.Code
}

func testActor() appaudit.Actor {
	return appaudit.Actor{
		UserID: "11111111-2222-3333-4444-555555555555",
		Role:   "master",
		Label:  "m***@example.com",
	}
}

func newExporter(t *testing.T, lister *scriptedLister, appender *recordingAppender) (*appaudit.Exporter, *directTx) {
	t.Helper()
	reader, err := appaudit.NewReader(lister)
	if err != nil {
		t.Fatalf("NewReader: %v", err)
	}
	tx := &directTx{}
	exporter, err := appaudit.NewExporter(reader, appender, tx, clock.Fixed{T: time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatalf("NewExporter: %v", err)
	}
	return exporter, tx
}

func exportRow(id int64, ts time.Time) coreaudit.LogRow {
	return coreaudit.LogRow{
		ID: id, TS: ts, Action: "auth.login",
		ActorLabel: "a***@example.com", Target: "user-1", Detail: `{"field":"role"}`,
	}
}

// NewExporter 缺任一依赖都失败。
func TestExporterNilDeps(t *testing.T) {
	reader, _ := appaudit.NewReader(&fakeLister{})
	tx := &directTx{}
	clk := clock.Fixed{}
	cases := []struct {
		name string
		r    *appaudit.Reader
		a    appaudit.Appender
		tx   app.TxManager
		c    clock.Clock
	}{
		{"reader", nil, &recordingAppender{}, tx, clk},
		{"appender", reader, nil, tx, clk},
		{"tx", reader, &recordingAppender{}, nil, clk},
		{"clock", reader, &recordingAppender{}, tx, nil},
	}
	for _, tc := range cases {
		if _, err := appaudit.NewExporter(tc.r, tc.a, tc.tx, tc.c); err == nil {
			t.Fatalf("NewExporter without %s must fail", tc.name)
		}
	}
}

// 非 master 可见面与空主体都不触达任何端口。
func TestExportGuardsBeforeRead(t *testing.T) {
	lister := &scriptedLister{}
	appender := &recordingAppender{}
	exporter, tx := newExporter(t, lister, appender)
	_, err := exporter.Export(context.Background(),
		appaudit.ListFilter{Scope: corescope.Admin([]string{"school-1"})}, testActor())
	if exportErrCode(t, err) != errs.CodeForbidden {
		t.Fatalf("admin scope err = %v, want forbidden", err)
	}
	_, err = exporter.Export(context.Background(), appaudit.ListFilter{Scope: corescope.Master()},
		appaudit.Actor{UserID: "u", Label: " "})
	if err == nil {
		t.Fatal("blank actor label must fail")
	}
	if lister.queries != nil || len(appender.entries) != 0 || tx.calls != 0 {
		t.Fatal("guards must not reach lister, appender or tx")
	}
}

// 非法 actor_user_id 在读第一页之前 400。
func TestExportRejectsMalformedActorUserID(t *testing.T) {
	lister := &scriptedLister{}
	exporter, _ := newExporter(t, lister, &recordingAppender{})
	_, err := exporter.Export(context.Background(), appaudit.ListFilter{
		Scope: corescope.Master(), ActorUserID: "nope",
	}, testActor())
	if exportErrCode(t, err) != errs.CodeValidation {
		t.Fatalf("err = %v, want validation", err)
	}
	if lister.queries != nil {
		t.Fatal("malformed id must not reach the lister")
	}
}

// 两页收集：正文行数、NDJSON 形状与翻页游标衔接。
func TestExportPagesAndEmitsNDJSON(t *testing.T) {
	base := time.Date(2026, 11, 4, 8, 0, 0, 0, time.UTC)
	lister := &scriptedLister{pages: []scriptPage{
		{rows: []coreaudit.LogRow{exportRow(3, base), exportRow(2, base.Add(-time.Minute))}, next: "cur-2"},
		{rows: []coreaudit.LogRow{exportRow(1, base.Add(-2*time.Minute))}, next: ""},
	}}
	appender := &recordingAppender{}
	exporter, tx := newExporter(t, lister, appender)
	result, err := exporter.Export(context.Background(), appaudit.ListFilter{Scope: corescope.Master()}, testActor())
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if result.Rows != 3 || result.Truncated {
		t.Fatalf("rows/truncated = %d/%v, want 3/false", result.Rows, result.Truncated)
	}
	lines := bytes.Split(bytes.TrimRight(result.Body, "\n"), []byte("\n"))
	if len(lines) != 3 {
		t.Fatalf("body has %d lines, want 3", len(lines))
	}
	var first struct {
		ID     int64  `json:"id"`
		At     string `json:"at"`
		Action string `json:"action"`
		Actor  string `json:"actor"`
		Target string `json:"target"`
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(lines[0], &first); err != nil {
		t.Fatalf("line 1 is not JSON: %v", err)
	}
	if first.ID != 3 || first.Action != "auth.login" || first.Actor != "a***@example.com" ||
		first.Target != "user-1" || first.Detail != `{"field":"role"}` {
		t.Fatalf("line 1 = %+v", first)
	}
	if !strings.HasSuffix(first.At, "Z") {
		t.Fatalf("at must be UTC RFC3339: %q", first.At)
	}
	if lister.queries[0].Cursor != "" || lister.queries[1].Cursor != "cur-2" {
		t.Fatalf("cursors = %q then %q, want \"\" then cur-2", lister.queries[0].Cursor, lister.queries[1].Cursor)
	}
	if tx.calls != 1 || len(appender.entries) != 1 {
		t.Fatalf("tx calls/entries = %d/%d, want 1/1", tx.calls, len(appender.entries))
	}
	if lister.countCalls != 0 {
		t.Fatalf("export ran %d COUNT queries, want 0", lister.countCalls)
	}
}

// audit.export 行只记过滤条件与行数；过滤词按列表同款口径掩码。
func TestExportAuditRowRecordsFilters(t *testing.T) {
	base := time.Date(2026, 11, 4, 8, 0, 0, 0, time.UTC)
	lister := &scriptedLister{pages: []scriptPage{{rows: []coreaudit.LogRow{exportRow(1, base)}}}}
	appender := &recordingAppender{}
	exporter, _ := newExporter(t, lister, appender)
	from := base.Add(-24 * time.Hour)
	to := base
	if _, err := exporter.Export(context.Background(), appaudit.ListFilter{
		Scope:       corescope.Master(),
		Action:      "auth.login",
		Actor:       "alice@example.com",
		ActorUserID: "11111111-2222-3333-4444-555555555555",
		Target:      "account-1",
		From:        &from,
		To:          &to,
	}, testActor()); err != nil {
		t.Fatalf("Export: %v", err)
	}
	entry := appender.entries[0]
	if entry.Action != coreaudit.ActionAuditExport {
		t.Fatalf("action = %q, want audit.export", entry.Action)
	}
	if entry.TargetType != "audit" || entry.TargetID != "export" {
		t.Fatalf("target = %q/%q", entry.TargetType, entry.TargetID)
	}
	if entry.ActorLabel != "m***@example.com" || entry.ActorUserID != testActor().UserID {
		t.Fatalf("actor = %+v", entry)
	}
	if !entry.TS.Equal(time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("ts = %v, want fixed clock", entry.TS)
	}
	want := map[string]any{
		"count":         int64(1),
		"action_filter": "auth.login",
		"actor_filter":  "a***@example.com",
		"actor_user_id": "11111111-2222-3333-4444-555555555555",
		"target_filter": "account-1",
		"from_ts":       "2026-11-03T08:00:00Z",
		"to_ts":         "2026-11-04T08:00:00Z",
	}
	for key, value := range want {
		if entry.Detail[key] != value {
			t.Fatalf("detail[%q] = %v, want %v", key, entry.Detail[key], value)
		}
	}
	if len(entry.Detail) != len(want) {
		t.Fatalf("detail = %v", entry.Detail)
	}
	// 编码后的 detail 不得携带完整邮箱。
	text, err := coreaudit.EncodeDetail(entry.Detail)
	if err != nil {
		t.Fatalf("EncodeDetail(export detail): %v", err)
	}
	if strings.Contains(text, "alice@") {
		t.Fatalf("detail carries an unmasked actor: %s", text)
	}
}

// 形状不符或带 PII 形状的过滤词退化为占位词，而不是让审计写入失败。
func TestExportUnsafeWordsDegradeToPlaceholder(t *testing.T) {
	lister2 := &scriptedLister{pages: []scriptPage{{rows: nil}}}
	appender2 := &recordingAppender{}
	exporter2, _ := newExporter(t, lister2, appender2)
	if _, err := exporter2.Export(context.Background(), appaudit.ListFilter{
		Scope:  corescope.Master(),
		Action: "Bad Action",
		Actor:  "alice@example.com",
		Target: "13800138000",
	}, testActor()); err != nil {
		t.Fatalf("Export: %v", err)
	}
	detail := appender2.entries[0].Detail
	// action 带空格与大写：形状不符 → 占位词。
	if detail["action_filter"] != "unmatched" {
		t.Fatalf("action_filter = %v, want unmatched", detail["action_filter"])
	}
	// actor 走列表掩码口径后是合法掩码标签，不是占位词。
	if detail["actor_filter"] != "a***@example.com" {
		t.Fatalf("actor_filter = %v, want masked label", detail["actor_filter"])
	}
	// target 是手机号形状 → 占位词。
	if detail["target_filter"] != "unmatched" {
		t.Fatalf("target_filter = %v, want unmatched", detail["target_filter"])
	}
}

// 达到上限即截断：行数封顶、Truncated 显式、翻页提前停。
func TestExportCapTruncates(t *testing.T) {
	base := time.Date(2026, 11, 4, 8, 0, 0, 0, time.UTC)
	var pages []scriptPage
	id := int64(0)
	for i := 0; i < 60; i++ {
		rows := make([]coreaudit.LogRow, 0, 200)
		for j := 0; j < 200; j++ {
			id++
			rows = append(rows, exportRow(id, base.Add(-time.Duration(id)*time.Second)))
		}
		pages = append(pages, scriptPage{rows: rows, next: "cur"})
	}
	lister := &scriptedLister{pages: pages}
	appender := &recordingAppender{}
	exporter, _ := newExporter(t, lister, appender)
	result, err := exporter.Export(context.Background(), appaudit.ListFilter{Scope: corescope.Master()}, testActor())
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if result.Rows != appaudit.ExportCap || !result.Truncated {
		t.Fatalf("rows/truncated = %d/%v, want %d/true", result.Rows, result.Truncated, appaudit.ExportCap)
	}
	if lines := bytes.Count(result.Body, []byte("\n")); lines != appaudit.ExportCap {
		t.Fatalf("body lines = %d, want %d", lines, appaudit.ExportCap)
	}
	if int64(len(lister.queries)) != appaudit.ExportCap/200 {
		t.Fatalf("queries = %d, want %d", len(lister.queries), appaudit.ExportCap/200)
	}
	if lister.countCalls != 0 {
		t.Fatalf("capped export ran %d COUNT queries, want 0", lister.countCalls)
	}
	if appender.entries[0].Detail["count"] != int64(appaudit.ExportCap) {
		t.Fatalf("count = %v", appender.entries[0].Detail["count"])
	}
}

// 审计只记生效过滤词：大小写敏感的查询侧不改写，记不下的原值退化为占位词。
// 查询侧的精确匹配（0 行）由 pg e2e 钉住，两侧合起来防伪记。
func TestExportAuditNeverRewritesFilterWords(t *testing.T) {
	lister := &scriptedLister{pages: []scriptPage{{rows: nil}}}
	appender := &recordingAppender{}
	exporter, _ := newExporter(t, lister, appender)
	if _, err := exporter.Export(context.Background(), appaudit.ListFilter{
		Scope:  corescope.Master(),
		Action: "AUTH.LOGIN",
		Target: "USER-1",
		Actor:  " BOB@Example.com ",
	}, testActor()); err != nil {
		t.Fatalf("Export: %v", err)
	}
	// 查询侧原样（去首尾空白）进 WHERE：不得被折成小写。
	if q := lister.queries[0]; q.Action != "AUTH.LOGIN" || q.Target != "USER-1" {
		t.Fatalf("query filters = %q/%q, want raw values", q.Action, q.Target)
	}
	detail := appender.entries[0].Detail
	// 大写值形状容不下 → 占位词，而不是改写后的 "auth.login"。
	if detail["action_filter"] != "unmatched" || detail["target_filter"] != "unmatched" {
		t.Fatalf("detail = %v, want unmatched for raw uppercase", detail)
	}
	// actor 走列表同款掩码口径：与真正生效的 WHERE 一致。
	if detail["actor_filter"] != "b***@example.com" {
		t.Fatalf("actor_filter = %v, want masked effective label", detail["actor_filter"])
	}
}

// 审计追加失败 → 整个导出失败，正文不外泄"成功的导出"。
func TestExportFailsWhenAuditAppendFails(t *testing.T) {
	rowTS := time.Date(2026, 11, 4, 8, 0, 0, 0, time.UTC)
	lister := &scriptedLister{pages: []scriptPage{{rows: []coreaudit.LogRow{exportRow(1, rowTS)}}}}
	appender := &recordingAppender{err: errors.New("chain busy")}
	exporter, _ := newExporter(t, lister, appender)
	result, err := exporter.Export(context.Background(), appaudit.ListFilter{Scope: corescope.Master()}, testActor())
	if err == nil {
		t.Fatal("append failure must fail the export")
	}
	if result.Body != nil || result.Rows != 0 {
		t.Fatalf("result must be empty on failure, got %+v", result)
	}
}
