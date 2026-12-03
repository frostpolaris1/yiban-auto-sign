// Package audit 把审计只读列表、链巡检与 NDJSON 导出映射到 HTTP。
//
// 功能：GET /api/audit-logs（master/admin）、GET /api/admin/audit-status
// 与 GET /api/admin/audit/export（master）。
// 本包**不**写 SQL、**不**自己校验链、**不**自己收集导出行。
//
// 归属：entry/http 入口层。用例来自 app/audit；
// 角色是运行时门：列表只对 master/admin 开放，可见面由会话解析出的
// core/scope.Scope 决定——master 看全部；admin 只看绑定院校的行，
// school_id IS NULL 的行对 admin 不可见（空绑定即空页）；user 一律 403。
// 链巡检与导出是 master 专属：admin 与 user 都 403。
// 导出主体从会话构造（appaudit.NewActor），audit.export 由用例层落链。
//
// 口径：actor 过滤值按写入口径掩码；target 精确匹配目标 id；
// detail 已在用例出口脱敏。游标由仓储编解码，处理器只透传。
// 响应信封带 total（同过滤条件忽略游标）与 has_more（next_cursor 非空）。
// 巡检结论（含断链与锚点不符）一律 200：结论不是 HTTP 错误。

package audit

import (
	"context"
	"net/http"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/gin-gonic/gin"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/app"
	appaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/audit"
	coreauth "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/auth"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/errs"
	corescope "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/scope"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/oapi"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/respond"
)

// Reader 是审计列表用例端口。
type Reader interface {
	List(ctx context.Context, filter appaudit.ListFilter) (appaudit.LogPage, error)
}

// StatusReader 是审计链巡检用例端口。
type StatusReader interface {
	Status(ctx context.Context) (appaudit.ChainStatus, error)
}

// Exporter 是审计导出用例端口。收集、截断与 audit.export 落链都在用例层；
// 本层只做角色门、参数折叠与响应头。
type Exporter interface {
	Export(ctx context.Context, filter appaudit.ListFilter, actor appaudit.Actor) (appaudit.ExportResult, error)
}

// Authorizer 把已鉴权会话解析成可见面。入口层不复刻院校绑定判定，
// 只消费 app 层的授权结果。
type Authorizer interface {
	Authorize(ctx context.Context, user coreauth.User) (corescope.Scope, appaudit.Actor, error)
}

// Handler 处理审计只读列表、链巡检与导出端点。
// exportWriteBudget 是大导出的本连接写截止延长预算：正文最坏 ~41MB，
// 慢链路在 30s 全局值内写不完。只推后当前连接，不动全局配置。
const exportWriteBudget = 2 * time.Minute

type Handler struct {
	reader Reader
	status StatusReader
	export Exporter
	authz  Authorizer
	clk    clock.Clock
}

// NewHandler 构造审计处理器。authz 是必需依赖：缺失时两个端点都
// fail-closed 回 500，而不是退化成无可见面的读取。
func NewHandler(reader Reader, authz Authorizer) *Handler {
	return &Handler{reader: reader, authz: authz}
}

// WithStatus 挂上巡检用例。未挂时巡检端点回 501。
func (h *Handler) WithStatus(status StatusReader) *Handler {
	h.status = status
	return h
}

// WithExport 挂上导出用例与时钟。未挂时导出端点回 501。
// clk 用于推后本连接写截止（canonical 规则禁裸 time.Now，与照片门同口径）。
func (h *Handler) WithExport(export Exporter, clk clock.Clock) *Handler {
	h.export = export
	h.clk = clk
	return h
}

// AuditLogList 实现 GET /api/audit-logs。
func (h *Handler) AuditLogList(c *gin.Context, params oapi.AuditLogListParams) {
	if h.authz == nil || h.reader == nil {
		fail(c, errs.New(errs.CodeInternal, "audit handler is not configured"))
		return
	}
	scope, ok := authorize(c, h.authz)
	if !ok {
		return
	}
	limit, err := app.PageLimit(params.Limit)
	if err != nil {
		fail(c, err)
		return
	}
	filter := appaudit.ListFilter{
		Action:      deref(params.Action),
		Actor:       deref(params.Actor),
		ActorUserID: derefUUID(params.ActorUserId),
		Target:      deref(params.Target),
		From:        params.From,
		To:          params.To,
		Limit:       limit,
		Scope:       scope,
	}
	if params.Cursor != nil {
		filter.Cursor = *params.Cursor
	}
	page, err := h.reader.List(c.Request.Context(), filter)
	if err != nil {
		fail(c, err)
		return
	}
	items := make([]oapi.AuditLogItem, 0, len(page.Items))
	for _, row := range page.Items {
		items = append(items, oapi.AuditLogItem{
			Id:     row.ID,
			At:     row.TS,
			Action: row.Action,
			Actor:  row.ActorLabel,
			Target: row.Target,
			Detail: row.Detail,
		})
	}
	respond.JSON(c.Writer, http.StatusOK, oapi.AuditLogPage{
		Items:      items,
		NextCursor: page.NextCursor,
		Total:      page.Total,
		HasMore:    page.NextCursor != "",
	})
}

// AuditStatus 实现 GET /api/admin/audit-status。
// 链完好、断链与空链都答 200：三态是巡检结论，不是 HTTP 错误。
func (h *Handler) AuditStatus(c *gin.Context) {
	if h.authz == nil {
		fail(c, errs.New(errs.CodeInternal, "audit handler is not configured"))
		return
	}
	if !requireMaster(c) {
		return
	}
	if h.status == nil {
		respond.NotImplemented(c.Writer, c.Request)
		return
	}
	status, err := h.status.Status(c.Request.Context())
	if err != nil {
		fail(c, err)
		return
	}
	report := oapi.AuditStatusReport{
		Ok:          status.OK,
		Empty:       status.Empty,
		CheckedRows: status.CheckedRows,
		LastHash:    status.LastHash,
		BrokenAt:    status.BrokenAt,
		CheckedAt:   status.CheckedAt,
	}
	anchorStatus := oapi.AuditStatusReportAnchorStatus(status.AnchorStatus)
	if !anchorStatus.Valid() {
		anchorStatus = oapi.AuditStatusReportAnchorStatusDisabled
	}
	report.AnchorStatus = &anchorStatus
	anchorOK := status.AnchorOK
	report.AnchorOk = &anchorOK
	if status.AnchorReason != "" {
		report.AnchorReason = &status.AnchorReason
	}
	if status.AnchorSeq > 0 {
		report.AnchorSeq = &status.AnchorSeq
	}
	if status.AnchorCount > 0 {
		report.AnchorCount = &status.AnchorCount
	}
	respond.JSON(c.Writer, http.StatusOK, report)
}

// AuditExport 实现 GET /api/admin/audit/export。
// 收集与 audit.export 落链都在用例层：导出正文先拼完、审计先落链，
// 本方法成功返回时链上必然已有这次导出。截断以响应头显式标记，
// 正文只含被保留的行，不夹说明行。
func (h *Handler) AuditExport(c *gin.Context, params oapi.AuditExportParams) {
	if h.export == nil {
		fail(c, errs.New(errs.CodeInternal, "audit handler is not configured"))
		return
	}
	if !requireMaster(c) {
		return
	}
	session, ok := coreauth.FromContext(c.Request.Context())
	if !ok {
		// requireMaster 已挡下无会话；这里只为拿主体构造 actor，
		// 二次检查是纵深防御，不是新门。
		fail(c, errs.New(errs.CodeUnauthorized, "authentication required"))
		return
	}
	filter := appaudit.ListFilter{
		Action:      deref(params.Action),
		Actor:       deref(params.Actor),
		ActorUserID: derefUUID(params.ActorUserId),
		Target:      deref(params.Target),
		From:        params.From,
		To:          params.To,
		Scope:       corescope.Master(),
	}
	result, err := h.export.Export(c.Request.Context(), filter, appaudit.NewActor(session.User))
	if err != nil {
		fail(c, err)
		return
	}
	// 导出正文最坏 ~41MB（10000 行×4KB），慢链路会撞全局 30s 写截止：
	// 连接被切时 audit.export 已落链、客户端却拿半截文件。沿用照片/SSE
	// 先例只推后本连接写截止，不放宽全局值；扩展失败保持旧行为
	// （本包无 logger，失败即按全局 30s 兜底，不新增风险）。
	if h.clk != nil {
		// 与照片门同款：预算常量 + 注入时钟；扩展失败保持旧行为。
		if ctrl := http.NewResponseController(c.Writer); ctrl != nil {
			_ = ctrl.SetWriteDeadline(h.clk.Now().Add(exportWriteBudget))
		}
	}
	if result.Truncated {
		c.Writer.Header().Set("X-Export-Truncated", "true")
	}
	c.Writer.Header().Set("Content-Type", "application/x-ndjson")
	c.Writer.Header().Set("Content-Disposition", `attachment; filename="audit-logs.ndjson"`)
	c.Writer.WriteHeader(http.StatusOK)
	_, _ = c.Writer.Write(result.Body)
}

// authorize 解析会话可见面，并只放行 master/admin 两种可见面。
// user 与非 active 会话都在这里被挡下；授权失败不触达读取端口。
func authorize(c *gin.Context, authz Authorizer) (corescope.Scope, bool) {
	session, ok := coreauth.FromContext(c.Request.Context())
	if !ok || session.User.Status != coreauth.StatusActive {
		fail(c, errs.New(errs.CodeUnauthorized, "authentication required"))
		return corescope.Scope{}, false
	}
	scope, _, err := authz.Authorize(c.Request.Context(), session.User)
	if err != nil {
		fail(c, err)
		return corescope.Scope{}, false
	}
	if scope.Kind() != corescope.KindMaster && scope.Kind() != corescope.KindAdmin {
		fail(c, errs.New(errs.CodeForbidden, "master or admin role is required"))
		return corescope.Scope{}, false
	}
	return scope, true
}

// requireMaster 是链巡检的角色门：只放行有效会话的 master。
func requireMaster(c *gin.Context) bool {
	session, ok := coreauth.FromContext(c.Request.Context())
	if !ok || session.User.Status != coreauth.StatusActive {
		fail(c, errs.New(errs.CodeUnauthorized, "authentication required"))
		return false
	}
	if session.User.Role != coreauth.RoleMaster {
		fail(c, errs.New(errs.CodeForbidden, "master role is required"))
		return false
	}
	return true
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// derefUUID 把契约的 format:uuid 参数折成小写字符串。
// 绑定层已拒绝非 UUID（400），这里只处理缺省。
func derefUUID(value *openapi_types.UUID) string {
	if value == nil {
		return ""
	}
	return value.String()
}

func fail(c *gin.Context, err error) {
	respond.Error(c.Writer, c.Request, err)
}
