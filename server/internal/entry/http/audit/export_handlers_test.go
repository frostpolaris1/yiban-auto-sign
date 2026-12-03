package audit_test

// 导出端点的入口测试：角色门、参数折入 filter、主体取自会话、
// NDJSON 响应头与截断头；真库导出链路另在 cmd/server e2e 咬合。

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	appaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/audit"
	coreauth "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/auth"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/errs"
	corescope "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/scope"
	audithttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/audit"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/oapi"
)

// fakeExporter 记录收到的 filter 与 actor，返回预置结果。
type fakeExporter struct {
	result appaudit.ExportResult
	err    error
	filter appaudit.ListFilter
	actor  appaudit.Actor
	called int
}

func (f *fakeExporter) Export(_ context.Context, filter appaudit.ListFilter, actor appaudit.Actor) (appaudit.ExportResult, error) {
	f.called++
	f.filter = filter
	f.actor = actor
	return f.result, f.err
}

func exportParams(t *testing.T) oapi.AuditExportParams {
	t.Helper()
	id := uuid.MustParse("aa11bb22-cc33-4455-6677-889900aabbcc")
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	action := "auth.login"
	actor := "alice@example.com"
	target := "account-1"
	return oapi.AuditExportParams{
		Action: &action, Actor: &actor, ActorUserId: &id,
		Target: &target, From: &from, To: &to,
	}
}

// 未配置导出器：500，且不触达任何读取端口。
func TestAuditExportNotConfigured(t *testing.T) {
	reader := &fakeReader{}
	handler := audithttp.NewHandler(reader, &roleAuthorizer{})
	c, rec := newContext(http.MethodGet, "/api/admin/audit/export", coreauth.RoleMaster)
	handler.AuditExport(c, exportParams(t))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body=%q", rec.Code, rec.Body.String())
	}
	if code := errorCode(t, rec); code != "internal_error" {
		t.Fatalf("code = %q, want internal_error", code)
	}
	if reader.called != 0 {
		t.Fatal("unconfigured export must not read logs")
	}
}

// 角色门：匿名 401，user 与 admin 403，导出器零调用。
func TestAuditExportRoleGate(t *testing.T) {
	exporter := &fakeExporter{}
	handler := audithttp.NewHandler(&fakeReader{}, &roleAuthorizer{}).WithExport(exporter, clock.System{})
	for _, tc := range []struct {
		role coreauth.Role
		want int
		code string
	}{
		{"", http.StatusUnauthorized, "unauthorized"},
		{coreauth.RoleUser, http.StatusForbidden, "forbidden"},
		{coreauth.RoleAdmin, http.StatusForbidden, "forbidden"},
	} {
		c, rec := newContext(http.MethodGet, "/api/admin/audit/export", tc.role)
		handler.AuditExport(c, exportParams(t))
		if rec.Code != tc.want {
			t.Fatalf("role %q status = %d, want %d; body=%q", tc.role, rec.Code, tc.want, rec.Body.String())
		}
		if code := errorCode(t, rec); code != tc.code {
			t.Fatalf("role %q code = %q, want %q", tc.role, code, tc.code)
		}
	}
	if exporter.called != 0 {
		t.Fatalf("export called %d times for non-master roles", exporter.called)
	}
}

// master 成功：参数折入 filter、主体来自会话、响应头与正文原样透传。
func TestAuditExportMasterSuccess(t *testing.T) {
	exporter := &fakeExporter{result: appaudit.ExportResult{
		Body: []byte("{\"id\":2}\n{\"id\":1}\n"), Rows: 2, Truncated: true,
	}}
	handler := audithttp.NewHandler(&fakeReader{}, &roleAuthorizer{}).WithExport(exporter, clock.System{})
	c, rec := newContext(http.MethodGet, "/api/admin/audit/export", coreauth.RoleMaster)
	handler.AuditExport(c, exportParams(t))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-Export-Truncated") != "true" {
		t.Fatalf("truncated header = %q", rec.Header().Get("X-Export-Truncated"))
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/x-ndjson" {
		t.Fatalf("content-type = %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); cd != `attachment; filename="audit-logs.ndjson"` {
		t.Fatalf("content-disposition = %q", cd)
	}
	if rec.Body.String() != "{\"id\":2}\n{\"id\":1}\n" {
		t.Fatalf("body = %q", rec.Body.String())
	}
	f := exporter.filter
	if f.Scope.Kind() != corescope.KindMaster {
		t.Fatalf("scope = %v, want master", f.Scope.Kind())
	}
	if f.Action != "auth.login" || f.Actor != "alice@example.com" || f.Target != "account-1" {
		t.Fatalf("filter = %+v", f)
	}
	if f.ActorUserID != "aa11bb22-cc33-4455-6677-889900aabbcc" {
		t.Fatalf("actor_user_id = %q", f.ActorUserID)
	}
	if f.From == nil || !f.From.Equal(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("from = %v", f.From)
	}
	if f.To == nil || !f.To.Equal(time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("to = %v", f.To)
	}
	a := exporter.actor
	if a.UserID != "11111111-1111-1111-1111-111111111111" || a.Role != coreauth.RoleMaster {
		t.Fatalf("actor = %+v", a)
	}
	// 会话邮箱 admin@example.com 按写入口径掩码后进审计。
	if a.Label != "a***@example.com" {
		t.Fatalf("actor label = %q, want masked", a.Label)
	}
}

// 未截断时不得出现截断头；用例错误按错误码映射响应。
func TestAuditExportHeadersAndError(t *testing.T) {
	exporter := &fakeExporter{result: appaudit.ExportResult{Body: []byte("{}\n"), Rows: 1}}
	handler := audithttp.NewHandler(&fakeReader{}, &roleAuthorizer{}).WithExport(exporter, clock.System{})
	c, rec := newContext(http.MethodGet, "/api/admin/audit/export", coreauth.RoleMaster)
	handler.AuditExport(c, oapi.AuditExportParams{})
	if rec.Header().Get("X-Export-Truncated") != "" {
		t.Fatal("truncated header must be absent below the cap")
	}
	failing := &fakeExporter{err: errs.New(errs.CodeValidation, "actor_user_id is not a uuid")}
	handler = audithttp.NewHandler(&fakeReader{}, &roleAuthorizer{}).WithExport(failing, clock.System{})
	c, rec = newContext(http.MethodGet, "/api/admin/audit/export", coreauth.RoleMaster)
	handler.AuditExport(c, oapi.AuditExportParams{})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%q", rec.Code, rec.Body.String())
	}
	if code := errorCode(t, rec); code != "validation_failed" {
		t.Fatalf("code = %q, want validation_failed", code)
	}
}
