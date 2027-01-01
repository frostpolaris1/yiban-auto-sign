// Package schedule 把计划、容量、自选时间片、任务检索与执行监控用例映射到 HTTP。
//
// # 功能
// 计划面七个端点：窗口列表、计划预览、计划落库、窗口覆盖、容量报告、
// 自选时间片读取与写入。任务检索面两个端点（UX-3）：任务列表与
// CSV 导出，见 tasks.go 的 TasksHandler。执行监控一个端点（UX-5）：
// 单进程快照，见 engine.go 的 EngineHandler。
// 本包**不**查库、**不**算几何、**不**决定窗口来源。
//
// # 归属
// entry/http 入口层。作用域由 Authorizer（app/schooladmin）解析；
// 计划、自选与任务检索分别由 app/schedule、app/timepref 提供。
//
// # 复用
// Handler、NewHandler、Config、Planner、TimePrefs、Authorizer。
//
// # 口径
// 计划管理面只给 master 与 admin；自选对任意已认证主体开放，
// 偏好行按会话 userID 归属，角色不参与判定。
// 跨校任务一律 404；响应不含凭据与手机号。
// 停用任务可预览，建计划与写覆盖回 409（k0y-6）。
// 窗口列表与容量默认只读缓存，refresh=true 才重新发现（k0y-4）。
package schedule

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/app"
	appaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/audit"
	appschedule "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/schedule"
	appstats "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/stats"
	apptimepref "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/timepref"
	coreaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/audit"
	coreauth "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/auth"
	coreclock "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/errs"
	logfield "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/logfield"
	coremask "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/mask"
	coreschedule "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/schedule"
	corescope "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/scope"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/oapi"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/respond"
)

// Planner 是计划用例端口（实现为 app/schedule.Service）。
type Planner interface {
	Preview(ctx context.Context, in appschedule.Input) (appschedule.Preview, error)
	// PreviewCached 只读缓存/覆盖/回退窗口，不发现平台（GET 路径）。
	PreviewCached(ctx context.Context, in appschedule.Input) (appschedule.Preview, error)
	Build(ctx context.Context, in appschedule.Input) (appschedule.Preview, error)
	Override(ctx context.Context, scope corescope.Scope, in appschedule.Input,
		start, end time.Time, reason string, actor coreaudit.Actor) (appschedule.Preview, error)
	Report(ctx context.Context, in appschedule.Input) (appschedule.Preview, error)
	Task(ctx context.Context, scope corescope.Scope, taskID string) (coreschedule.TaskInfo, error)
	ListWindows(ctx context.Context, scope corescope.Scope, day string, refresh bool) ([]coreschedule.WindowView, error)
	// SelfContext 解析用户自选读面的当日账号与任务；TaskID 不得下发。
	SelfContext(ctx context.Context, userID, day string) (coreschedule.SelfContext, error)
	// CachedWindow 只读缓存/覆盖/回退窗口，不发现平台、不构建计划。
	CachedWindow(ctx context.Context, in appschedule.Input) (coreschedule.WindowRecord, error)
}

// TimePrefs 是自选用例端口（实现为 app/timepref.Service）。
type TimePrefs interface {
	Get(ctx context.Context, userID string) (apptimepref.View, error)
	Set(ctx context.Context, userID string, offset *int, actor appaudit.Actor) (apptimepref.View, error)
}

// Stats 是看板聚合端口（实现为 app/stats.Service）。
// 拥挤度读取是可选能力：TaskStats 按选中任务过滤（生产实现），
// LegacyStats 保留全校口径（旧装配/测试替身）。两者都没有时回 500。
type Stats interface {
	SignStats(ctx context.Context, scope corescope.Scope, from, to string) (appstats.Report, error)
}

// TaskStats 是按选中任务与业务日读取拥挤度的端口（P2-13）。
type TaskStats interface {
	OffsetCountsForTask(ctx context.Context, schoolID, taskID, day string) (map[int]int, error)
}

// FailureStats 是按业务日与作用域读取失败归因分布的端口（任务 07）。
type FailureStats interface {
	Failures(ctx context.Context, scope corescope.Scope, filter coreschedule.SignFailureFilter) (appstats.FailureReport, error)
}

// LegacyStats 是全校口径的拥挤度端口：只服务未接任务过滤的旧装配与测试替身。
type LegacyStats interface {
	OffsetCounts(ctx context.Context, schoolID string) (map[int]int, error)
}

// Authorizer 把会话主体解析成作用域与审计主体。
type Authorizer interface {
	Authorize(ctx context.Context, user coreauth.User) (corescope.Scope, appaudit.Actor, error)
}

// ScheduleOverrides 是可写回部署键的每请求解析端口（settings 写回，批 sett2）。
// nil 时全部回 Config 静态值：装配未接写回层时行为与既有完全一致。
type ScheduleOverrides interface {
	// UsePrefs 解析自选偏好总开关（schedule.allow_time_pref，DB 覆盖 env）。
	UsePrefs(ctx context.Context) (bool, error)
	// Edges 解析窗口两端裁剪秒（schedule.edge_front_sec / edge_back_sec）。
	Edges(ctx context.Context) (front, back time.Duration, err error)
	// SignDist 解析铺点分布档（schedule.sign_dist，DB 覆盖缺省 front）。
	SignDist(ctx context.Context) (appschedule.SignDist, error)
	// WeekendSign 解析某业务日是否允许铺行（周日/周六门）。
	// 非周末恒真；周末键缺行=false（对齐日切构建）。
	WeekendSign(ctx context.Context, day time.Time) (bool, error)
}

// Config 是计划参数的装配值。Clock 为空时用系统墙钟。
// SlotsPerSlice 由调用方按"一个 5 分钟片的原始吞吐"算好，
// 与容量公式同源（capacity.Capacity(SlotSpan, ..., util=1)）。
type Config struct {
	Location      *time.Location
	Clock         coreclock.Clock
	Workers       int
	Avg           time.Duration
	Rate          float64
	Util          float64
	SlotsPerSlice int
	// SignDist 是覆盖链未接线时的静态兜底档（零值=front）。
	// 接线后每请求经 Overrides.SignDist 解析，静态值不再生效。
	SignDist  appschedule.SignDist
	UsePrefs  bool
	EdgeFront time.Duration
	EdgeBack  time.Duration
	// Overrides 每请求解析可写回键（sett2）。nil 时用静态值。
	Overrides ScheduleOverrides
	// Logger 为空时用 slog.Default；用户自选读面的降级路径要留痕。
	Logger *slog.Logger
}

// Handler 处理 /api/schedule/*、/api/capacity 与 /api/me/time-pref。
type Handler struct {
	planner Planner
	prefs   TimePrefs
	stats   Stats
	authz   Authorizer
	cfg     Config
	log     *slog.Logger
	// legacyWarn 让「旧全校拥挤度回退」只告警一次，不刷屏。
	legacyWarn sync.Once
}

// NewHandler 构造处理器。缺少 Location 时按 UTC；服务层仍会校验。
func NewHandler(planner Planner, prefs TimePrefs, authz Authorizer, cfg Config) *Handler {
	if cfg.Location == nil {
		cfg.Location = time.UTC
	}
	if cfg.Clock == nil {
		cfg.Clock = coreclock.System{}
	}
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	return &Handler{planner: planner, prefs: prefs, authz: authz, cfg: cfg, log: log}
}

// WithStats 注入看板聚合。未注入时两个统计端点回 500。
func (h *Handler) WithStats(stats Stats) *Handler {
	h.stats = stats
	return h
}

// Windows 实现 GET /api/schedule/windows。
// GET 只读缓存：refresh 查询参数保留仅为线兼容，**不再**触发平台发现
// （F5 / D3：SameSite=Lax 顶层导航不得产生平台副作用）。
// 强制刷新走 POST /api/schedule/windows/refresh。
func (h *Handler) Windows(c *gin.Context, params oapi.ScheduleWindowsParams) {
	h.windows(c, params.Day, false)
}

// WindowsRefresh 实现 POST /api/schedule/windows/refresh。
// 强制发现全部任务的平台窗口并落缓存；响应体与 GET 同 schema。
func (h *Handler) WindowsRefresh(c *gin.Context, params oapi.ScheduleWindowsRefreshParams) {
	h.windows(c, params.Day, true)
}

// windows 是 GET 与 POST refresh 的共同实现：只有 refresh 决定是否问平台。
func (h *Handler) windows(c *gin.Context, dayParam *string, refresh bool) {
	scope, ok := h.principal(c)
	if !ok {
		return
	}
	day := ""
	if dayParam != nil {
		day = *dayParam
	}
	if day == "" {
		day = h.today()
	}
	views, err := h.planner.ListWindows(c.Request.Context(), scope, day, refresh)
	if err != nil {
		fail(c, err)
		return
	}
	items := make([]oapi.ScheduleWindow, len(views))
	for i, v := range views {
		items[i] = windowView(v)
	}
	respond.JSON(c.Writer, 200, oapi.ScheduleWindowList{Day: day, Items: items})
}

// Preview 实现 GET /api/schedule/preview。
// GET 只读缓存：有缓存/覆盖时零平台调用，无缓存时用回退窗口。
// 强制刷新走 POST /api/schedule/preview/refresh（F5 / D3）。
func (h *Handler) Preview(c *gin.Context, params oapi.SchedulePreviewParams) {
	h.preview(c, params.Day, string(params.SchoolId), string(params.TaskId), false)
}

// PreviewRefresh 实现 POST /api/schedule/preview/refresh。
// 重新发现平台窗口后预览；响应体与 GET 同 schema，仍不写库。
func (h *Handler) PreviewRefresh(c *gin.Context, params oapi.SchedulePreviewRefreshParams) {
	h.preview(c, params.Day, string(params.SchoolId), string(params.TaskId), true)
}

// preview 是 GET 与 POST refresh 的共同实现：refresh 决定是否问平台。
// GET 走 PreviewCached（零平台调用）；POST 走 Preview（实时发现）。
func (h *Handler) preview(c *gin.Context, day, schoolID, taskID string, refresh bool) {
	scope, ok := h.principal(c)
	if !ok {
		return
	}
	task, ok := h.authorizeTask(c, scope, schoolID, taskID)
	if !ok {
		return
	}
	in, err := h.input(c.Request.Context(), day, schoolID, taskID)
	if err != nil {
		fail(c, err)
		return
	}
	// 显式发现：POST refresh 先判急停；GET 只读不判。
	in.Explicit = refresh
	open, err := h.weekendOpen(c.Request.Context(), day)
	if err != nil {
		fail(c, err)
		return
	}
	in.WeekendClosed = !open
	var p appschedule.Preview
	if refresh {
		p, err = h.planner.Preview(c.Request.Context(), in)
	} else {
		p, err = h.planner.PreviewCached(c.Request.Context(), in)
	}
	if err != nil {
		fail(c, err)
		return
	}
	respond.JSON(c.Writer, 200, planResponse(p, task.Enabled))
}

// Plan 实现 POST /api/schedule/plan。
func (h *Handler) Plan(c *gin.Context, _ oapi.SchedulePlanParams) {
	var body oapi.SchedulePlanRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		respond.BindError(c.Writer, c.Request, err)
		return
	}
	scope, user, ok := h.adminPrincipal(c)
	if !ok {
		return
	}
	// 任务归属与作用域先判：跨校任务在建计划前回 404。
	// 停用任务的 409 由用例层给出：判据只在一处（k0y-6）。
	task, ok := h.authorizeTask(c, scope, body.SchoolId, body.TaskId)
	if !ok {
		return
	}
	// 建计划只接受当前业务日：日切由服务端触发，客户端不得补建任意日期。
	if body.Day != h.today() {
		fail(c, errs.New(errs.CodeValidation, "plan day must be the current business day"))
		return
	}
	in, err := h.input(c.Request.Context(), body.Day, body.SchoolId, body.TaskId)
	if err != nil {
		fail(c, err)
		return
	}
	// 显式写库面：先判急停，再判周末门。
	in.Explicit = true
	// 审计主体来自入口会话：手动建计划在审计链上归因到操作者。
	in.Actor = appaudit.NewActor(user)
	// 周末门：与日切构建同源（settings 每请求读）。关闭时交给用例层：
	// 停用/参数校验先跑，之后回 0 行 + note，不写库、不 400。
	open, err := h.weekendOpen(c.Request.Context(), body.Day)
	if err != nil {
		fail(c, err)
		return
	}
	in.WeekendClosed = !open
	p, err := h.planner.Build(c.Request.Context(), in)
	if err != nil {
		fail(c, err)
		return
	}
	respond.JSON(c.Writer, 200, planResponse(p, task.Enabled))
}

// Override 实现 POST /api/schedule/override。
func (h *Handler) Override(c *gin.Context, _ oapi.ScheduleOverrideParams) {
	var body oapi.ScheduleOverrideRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		respond.BindError(c.Writer, c.Request, err)
		return
	}
	scope, user, ok := h.adminPrincipal(c)
	if !ok {
		return
	}
	in, err := h.input(c.Request.Context(), body.Day, body.SchoolId, body.TaskId)
	if err != nil {
		fail(c, err)
		return
	}
	// 显式写库面：先判急停，再判周末门。
	in.Explicit = true
	// 周末门：关闭时交给用例层；全部既有校验先跑，仅在写阶段跳过。
	open, err := h.weekendOpen(c.Request.Context(), body.Day)
	if err != nil {
		fail(c, err)
		return
	}
	in.WeekendClosed = !open
	// 审计主体来自入口会话：Label 已在 NewActor 内掩码，绝不下发邮箱原文。
	p, err := h.planner.Override(c.Request.Context(), scope, in,
		body.Start, body.End, body.Reason, appaudit.NewActor(user))
	if err != nil {
		fail(c, err)
		return
	}
	// 覆盖只在启用任务上成功：用例层守卫保证（k0y-6）。
	respond.JSON(c.Writer, 200, planResponse(p, true))
}

// CapacityReport 实现 GET /api/capacity。
// GET 只读缓存：refresh 查询参数保留仅为线兼容，**不再**触发平台发现
// （F5 / D3）。强制刷新走 POST /api/capacity/refresh。
func (h *Handler) CapacityReport(c *gin.Context, params oapi.CapacityGetParams) {
	h.capacity(c, params.Day, string(params.SchoolId), string(params.TaskId), false)
}

// CapacityRefresh 实现 POST /api/capacity/refresh。
// 重新发现平台窗口后报告容量；响应体与 GET 同 schema。
func (h *Handler) CapacityRefresh(c *gin.Context, params oapi.CapacityRefreshParams) {
	h.capacity(c, params.Day, string(params.SchoolId), string(params.TaskId), true)
}

// capacity 是 GET 与 POST refresh 的共同实现：refresh 决定是否问平台。
func (h *Handler) capacity(c *gin.Context, dayParam *string, schoolID, taskID string, refresh bool) {
	scope, ok := h.principal(c)
	if !ok {
		return
	}
	if _, ok := h.authorizeTask(c, scope, schoolID, taskID); !ok {
		return
	}
	day := ""
	if dayParam != nil {
		day = *dayParam
	}
	if day == "" {
		day = h.today()
	}
	in, err := h.input(c.Request.Context(), day, schoolID, taskID)
	if err != nil {
		fail(c, err)
		return
	}
	in.Refresh = refresh
	// 显式发现：POST refresh 先判急停；GET 只读不判。
	in.Explicit = refresh
	p, err := h.planner.Report(c.Request.Context(), in)
	if err != nil {
		fail(c, err)
		return
	}
	report := oapi.CapacityReport{
		SchoolId: in.SchoolID, TaskId: in.SchoolTaskID, Day: p.Day,
		Source:      oapi.ScheduleWindowSource(p.Source),
		WindowStart: p.WindowStart, WindowEnd: p.WindowEnd,
		Capacity: p.Capacity, Demand: p.Demand, Shortfall: p.Shortfall,
	}
	// 两个新字段可选：瓶颈恒有值；建议值 0 表示不给，契约里就不出现。
	if p.Binding != "" {
		binding := oapi.CapacityReportBinding(p.Binding)
		report.Binding = &binding
	}
	if p.SuggestedWorkers > 0 {
		suggested := p.SuggestedWorkers
		report.SuggestedWorkers = &suggested
	}
	respond.JSON(c.Writer, 200, report)
}

// SignStats 实现 GET /api/sign-stats。
func (h *Handler) SignStats(c *gin.Context, params oapi.SignStatsParams) {
	scope, ok := h.principal(c)
	if !ok {
		return
	}
	if h.stats == nil {
		fail(c, errs.New(errs.CodeInternal, "stats service is not wired"))
		return
	}
	days := 30
	if params.Days != nil {
		days = *params.Days
	}
	to := h.cfg.Clock.Now().In(h.cfg.Location)
	toDate := time.Date(to.Year(), to.Month(), to.Day(), 0, 0, 0, 0, time.UTC)
	fromDate := toDate.AddDate(0, 0, -(days - 1))
	report, err := h.stats.SignStats(c.Request.Context(), scope,
		fromDate.Format("2006-01-02"), toDate.Format("2006-01-02"))
	if err != nil {
		fail(c, err)
		return
	}
	out := oapi.SignStatsReport{
		Total: report.Total,
		ByStatus: oapi.SignStatsCounts{
			Pending: report.ByStatus.Pending,
			Running: report.ByStatus.Running,
			Success: report.ByStatus.Success,
			Failed:  report.ByStatus.Failed,
			Skipped: report.ByStatus.Skipped,
		},
		Days:        make([]oapi.SignStatsDay, 0, len(report.Days)),
		DaysMissing: make([]openapi_types.Date, 0, len(report.DaysMissing)),
	}
	for _, day := range report.Days {
		parsed, err := time.Parse("2006-01-02", day.Day)
		if err != nil {
			fail(c, errs.New(errs.CodeInternal, "invalid statistics day"))
			return
		}
		out.Days = append(out.Days, oapi.SignStatsDay{
			Day:     openapi_types.Date{Time: parsed},
			Pending: day.Pending,
			Running: day.Running,
			Success: day.Success,
			Failed:  day.Failed,
			Skipped: day.Skipped,
		})
	}
	for _, day := range report.DaysMissing {
		parsed, err := time.Parse("2006-01-02", day)
		if err != nil {
			fail(c, errs.New(errs.CodeInternal, "invalid statistics day"))
			return
		}
		out.DaysMissing = append(out.DaysMissing, openapi_types.Date{Time: parsed})
	}
	respond.JSON(c.Writer, 200, out)
}

// SignStatsFailures 实现 GET /api/sign-stats/failures。
func (h *Handler) SignStatsFailures(c *gin.Context, params oapi.SignStatsFailuresParams) {
	scope, ok := h.principal(c)
	if !ok {
		return
	}
	if h.stats == nil {
		fail(c, errs.New(errs.CodeInternal, "stats service is not wired"))
		return
	}
	failures, ok := h.stats.(FailureStats)
	if !ok {
		fail(c, errs.New(errs.CodeInternal, "stats service has no failure counts"))
		return
	}
	day := h.today()
	if params.Day != nil && *params.Day != "" {
		day = *params.Day
	}
	filter := coreschedule.SignFailureFilter{Day: day}
	if params.SchoolId != nil {
		filter.SchoolID = *params.SchoolId
	}
	if params.TaskId != nil {
		filter.TaskID = *params.TaskId
	}
	report, err := failures.Failures(c.Request.Context(), scope, filter)
	if err != nil {
		fail(c, err)
		return
	}
	parsedDay, err := time.Parse("2006-01-02", report.Day)
	if err != nil {
		fail(c, errs.New(errs.CodeInternal, "invalid statistics day"))
		return
	}
	items := make([]oapi.SignFailureBucket, len(report.Items))
	for i, item := range report.Items {
		items[i] = oapi.SignFailureBucket{Result: item.Result, Count: item.Count}
	}
	var outScope oapi.SignFailuresScope
	if report.SchoolID != "" {
		schoolID := report.SchoolID
		outScope.SchoolId = &schoolID
	}
	if report.TaskID != "" {
		taskID := report.TaskID
		outScope.TaskId = &taskID
	}
	respond.JSON(c.Writer, 200, oapi.SignFailuresReport{
		Day:   openapi_types.Date{Time: parsedDay},
		Scope: outScope,
		Items: items,
		Total: report.Total,
	})
}

// TimePrefStats 实现 GET /api/time-prefs/stats。
// 窗口来自与容量同一份报告；人数只数该校有活跃账号的用户。
func (h *Handler) TimePrefStats(c *gin.Context, params oapi.TimePrefStatsParams) {
	scope, ok := h.principal(c)
	if !ok {
		return
	}
	if h.stats == nil {
		fail(c, errs.New(errs.CodeInternal, "stats service is not wired"))
		return
	}
	schoolID, taskID := string(params.SchoolId), string(params.TaskId)
	if _, ok := h.authorizeTask(c, scope, schoolID, taskID); !ok {
		return
	}
	day := h.today()
	if params.Day != nil && *params.Day != "" {
		day = *params.Day
	}
	in, err := h.input(c.Request.Context(), day, schoolID, taskID)
	if err != nil {
		fail(c, err)
		return
	}
	window, err := h.planner.Report(c.Request.Context(), in)
	if err != nil {
		fail(c, err)
		return
	}
	counts, err := h.offsetCounts(c.Request.Context(), schoolID, taskID, day)
	if err != nil {
		fail(c, err)
		return
	}
	// 槽数与计划同源：只算整 5 分钟片（floor），最多两小时 24 片。
	// 用 ceil 会多出计划永远用不到的尾槽（placePrefs 对越界偏移自动铺点）。
	// 用户自选读面与这里共用 slotFrames：同一窗口必得同一 offset/label/count。
	// admin stats 契约原有「至多两小时 24 片」上限，保持不动。
	frames := h.slotFrames(window.WindowStart, window.WindowEnd, counts, 24)
	slots := make([]oapi.PrefStatsSlot, len(frames))
	for i, frame := range frames {
		slots[i] = oapi.PrefStatsSlot{
			OffsetMin: frame.OffsetMin,
			Label:     frame.Label,
			Count:     frame.Count,
			Cap:       h.cfg.SlotsPerSlice,
		}
	}
	respond.JSON(c.Writer, 200, oapi.PrefStatsReport{
		SchoolId:    schoolID,
		TaskId:      taskID,
		Day:         window.Day,
		WindowStart: window.WindowStart,
		WindowEnd:   window.WindowEnd,
		Slots:       slots,
	})
}

// offsetCounts 读拥挤度：优先任务级端口（P2-13），回退旧全校端口。
// 回退保留给旧装配与测试替身；只告警一次，避免每请求刷屏。
// 两者都没有是装配错误，回 500，不把空 map 当「没人选」。
func (h *Handler) offsetCounts(ctx context.Context, schoolID, taskID, day string) (map[int]int, error) {
	if stats, ok := h.stats.(TaskStats); ok {
		return stats.OffsetCountsForTask(ctx, schoolID, taskID, day)
	}
	if stats, ok := h.stats.(LegacyStats); ok {
		h.legacyWarn.Do(func() {
			h.log.Warn("schedule: stats service has no task-scoped crowding; using school-wide fallback",
				logfield.KeyEvent, "stats.legacy_offset_counts")
		})
		return stats.OffsetCounts(ctx, schoolID)
	}
	return nil, errs.New(errs.CodeInternal, "stats service has no offset counts")
}

// prefSlotFrame 是一个 5 分钟槽的传输前形状：管理端统计与用户读面共用。
// 两处必须由同一函数产出，拥挤度的 offset/label/count 才不会各算一套。
type prefSlotFrame struct {
	OffsetMin int
	Label     string
	Count     int
}

// slotFrames 把窗口切成整 5 分钟片（floor，不足一片夹到 1 片）。
// 与计划同源：ceil 会多出计划永远用不到的尾槽；不足一片时计划也落 offset 0。
// limit > 0 时为既有 admin stats 的两小时上限；用户读面传 0，按计划实际片数，
// 长窗口不会在用户面丢掉后段拥挤度。
func (h *Handler) slotFrames(start, end time.Time, counts map[int]int, limit int) []prefSlotFrame {
	slices := int(end.Sub(start) / (5 * time.Minute))
	if limit > 0 && slices > limit {
		slices = limit
	}
	if slices < 1 {
		slices = 1
	}
	frames := make([]prefSlotFrame, 0, slices)
	for index := 0; index < slices; index++ {
		offset := index * 5
		at := start.Add(time.Duration(offset) * time.Minute)
		frames = append(frames, prefSlotFrame{
			OffsetMin: offset,
			Label:     at.In(h.cfg.Location).Format("15:04"),
			Count:     counts[offset],
		})
	}
	return frames
}

// TimePrefGet 实现 GET /api/me/time-pref。
func (h *Handler) TimePrefGet(c *gin.Context) {
	user, ok := h.sessionUser(c)
	if !ok {
		return
	}
	view, err := h.prefs.Get(c.Request.Context(), user.ID)
	if err != nil {
		fail(c, err)
		return
	}
	out, _, err := h.timePrefResponse(c, view, user.ID)
	if err != nil {
		fail(c, err)
		return
	}
	respond.JSON(c.Writer, 200, out)
}

// TimePrefSet 实现 PUT /api/me/time-pref。
// offset_min 是必填键：缺键回 400；显式 null 才表示清除。
// 键存在性只能在解码原始 JSON 时判定，故这里不用 ShouldBindJSON。
func (h *Handler) TimePrefSet(c *gin.Context, _ oapi.TimePrefSetParams) {
	raw, err := io.ReadAll(c.Request.Body)
	if err != nil {
		// 超过入口上界时是 *http.MaxBytesError；BindError 把它转成 413。
		respond.BindError(c.Writer, c.Request, err)
		return
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		fail(c, errs.New(errs.CodeValidation, "invalid request body"))
		return
	}
	if _, ok := fields["offset_min"]; !ok {
		fail(c, errs.New(errs.CodeValidation, "offset_min is required"))
		return
	}
	var body oapi.TimePrefUpdate
	if err := json.Unmarshal(raw, &body); err != nil {
		fail(c, errs.New(errs.CodeValidation, "invalid request body"))
		return
	}
	user, ok := h.sessionUser(c)
	if !ok {
		return
	}
	view, err := h.prefs.Set(c.Request.Context(), user.ID, body.OffsetMin, appaudit.NewActor(user))
	if err != nil {
		fail(c, err)
		return
	}
	out, self, err := h.timePrefResponse(c, view, user.ID)
	if err != nil {
		// 写入已经成功：响应组装失败（窗口/拥挤度读面）不得报成写入失败。
		// 回基础视图并留结构化日志；estimated 若已取到则保留。客户端可再 GET 补全。
		args := []any{
			logfield.KeyEvent, "time_pref.enrich_failed",
			logfield.KeyUserID, user.ID,
			logfield.KeyError, coremask.SafeErrorText(err),
		}
		if self.TaskID != "" {
			args = append(args, logfield.KeySchoolTaskID, self.TaskID)
		}
		h.log.WarnContext(c.Request.Context(), "time preference response enrichment failed", args...)
		respond.JSON(c.Writer, 200, out)
		return
	}
	respond.JSON(c.Writer, 200, out)
}

// timePrefResponse 在基础自选视图上补齐账号任务窗口、拥挤度与台账预计时段。
//
// 窗口只走缓存只读路径（CachedWindow：覆盖 > 缓存 > 标准回退，不发现平台）；
// 拥挤度走 OffsetCounts，与 admin time-prefs/stats 的 count/cap 同源；
// slotFrames 与 admin 端点共用。用户读面因此零平台调用，也不构建全量计划。
// 用户不传 task_id，响应也不回 task_id、school_id 或 account_id。
// 无生效账号、无启用任务时保持基础视图：window 是标准窗口，
// 无计划行故不裁剪边距，slots 沿用标准窗口、pct 记 0，estimated=null；
// 有任务但无缓存/覆盖时 CachedWindow 回退标准窗并按边距裁剪。
func (h *Handler) timePrefResponse(c *gin.Context, view apptimepref.View, userID string) (oapi.TimePref, coreschedule.SelfContext, error) {
	out := timePrefView(view)
	// 装配判空前置：缺 stats 时不再读账号/窗口，错误来源单一。
	if h.stats == nil {
		return out, coreschedule.SelfContext{}, errs.New(errs.CodeInternal, "stats service is not wired")
	}
	self, err := h.planner.SelfContext(c.Request.Context(), userID, h.today())
	if err != nil {
		return out, self, err
	}
	if self.RunAt != nil {
		estimated := self.RunAt.In(h.cfg.Location).Format("15:04")
		out.Estimated = &estimated
		out.EstimateNote = "（今日计划，非承诺）"
	}
	if !self.HasTask {
		return out, self, nil
	}
	ov, err := h.resolveOverrides(c.Request.Context())
	if err != nil {
		return out, self, err
	}
	window, err := h.planner.CachedWindow(c.Request.Context(),
		h.inputWith(ov, h.today(), self.SchoolID, self.TaskID))
	if err != nil {
		return out, self, err
	}
	counts, err := h.offsetCounts(c.Request.Context(), self.SchoolID, self.TaskID, h.today())
	if err != nil {
		return out, self, err
	}
	out.Window = oapi.TimePrefWindow{
		Start: window.Start.In(h.cfg.Location).Format("15:04"),
		End:   window.End.In(h.cfg.Location).Format("15:04"),
	}
	slots := h.crowdedSlots(window.Start, window.End, counts, view.Allowed, ov.front, ov.back)
	out.Slots = &slots
	return out, self, nil
}

// crowdedSlots 把同一份 slotFrames 转成用户读面：pct 是 10% 档拥挤度，
// 与 admin time-prefs/stats 的 count/cap 同源。
// 用户面不限两小时：按计划实际片数，长窗口后段同样可见。
// disabled 只随部署开关；edge_note 只在首/尾片且部署保留边距时出现。
func (h *Handler) crowdedSlots(start, end time.Time, counts map[int]int, allowed bool,
	edgeFront, edgeBack time.Duration) []oapi.TimePrefSlot {
	frames := h.slotFrames(start, end, counts, 0)
	slots := make([]oapi.TimePrefSlot, len(frames))
	for i, frame := range frames {
		slot := oapi.TimePrefSlot{
			OffsetMin: frame.OffsetMin,
			Label:     frame.Label,
			Pct:       crowdPct(frame.Count, h.cfg.SlotsPerSlice),
		}
		if !allowed {
			slot.Disabled = true
			reason := "time preference is disabled"
			slot.Reason = &reason
		}
		if slot.Disabled {
			slots[i] = slot
			continue
		}
		switch {
		case i == 0 && edgeFront > 0:
			slot.EdgeNote = "开头 " + durationMinutes(edgeFront) + " 分钟保留"
		case i == len(frames)-1 && i != 0 && edgeBack > 0:
			slot.EdgeNote = "结尾 " + durationMinutes(edgeBack) + " 分钟保留"
		}
		slots[i] = slot
	}
	return slots
}

// crowdPct 复刻旧线用户端口径：10% 一档，满员恰好 100，未满封顶 90；
// 有 1 人至少 10，0 人 0。分母与 admin stats 的 cap 同源（SlotsPerSlice）。
// 粗粒度是防调研：精确百分比加已知容量可反推人数。
func crowdPct(count, capacity int) int {
	if capacity < 1 {
		capacity = 1
	}
	if count >= capacity {
		return 100
	}
	if count <= 0 {
		return 0
	}
	pct := int(math.RoundToEven(float64(count*10)/float64(capacity))) * 10
	if pct < 10 {
		return 10
	}
	if pct > 90 {
		return 90
	}
	return pct
}

// durationMinutes 把边距时长写成旧线文案里的分钟数：1、0.5、2。
// 旧线用 Python 的 %g（6 位有效数字），这里保持同一精度。
func durationMinutes(d time.Duration) string {
	return strconv.FormatFloat(float64(d)/float64(time.Minute), 'g', 6, 64)
}

// authorizeTask 判任务在作用域内且属于声明的学校，并返回任务元数据。
// 跨校任务回 404（不区分"没有"与"不给你看"）；
// 同校但 school_id 与 task_id 不配套是参数错误，回 400。
func (h *Handler) authorizeTask(c *gin.Context, scope corescope.Scope, schoolID, taskID string) (coreschedule.TaskInfo, bool) {
	task, err := h.planner.Task(c.Request.Context(), scope, taskID)
	if err != nil {
		fail(c, err)
		return coreschedule.TaskInfo{}, false
	}
	if task.SchoolID != schoolID {
		fail(c, errs.New(errs.CodeValidation, "task does not belong to the school"))
		return coreschedule.TaskInfo{}, false
	}
	return task, true
}

// resolvedOverrides 是一次请求解析后的可写回参数。
type resolvedOverrides struct {
	usePrefs bool
	front    time.Duration
	back     time.Duration
	signDist appschedule.SignDist
}

// resolveOverrides 是一次请求解析后的可写回参数。
// 未接写回层时返回 Config 静态值；解析失败原样上抛（故障不是配置状态）。
func (h *Handler) resolveOverrides(ctx context.Context) (resolvedOverrides, error) {
	out := resolvedOverrides{
		usePrefs: h.cfg.UsePrefs, front: h.cfg.EdgeFront, back: h.cfg.EdgeBack,
		signDist: h.cfg.SignDist,
	}
	if h.cfg.Overrides == nil {
		return out, nil
	}
	var err error
	if out.usePrefs, err = h.cfg.Overrides.UsePrefs(ctx); err != nil {
		return resolvedOverrides{}, err
	}
	if out.front, out.back, err = h.cfg.Overrides.Edges(ctx); err != nil {
		return resolvedOverrides{}, err
	}
	if out.signDist, err = h.cfg.Overrides.SignDist(ctx); err != nil {
		return resolvedOverrides{}, err
	}
	return out, nil
}

// input 组装计划输入。day 为空由调用方决定是否补今天。
// 可写回键每请求解析：DB 覆盖 env（sett2）。
func (h *Handler) input(ctx context.Context, day, schoolID, taskID string) (appschedule.Input, error) {
	ov, err := h.resolveOverrides(ctx)
	if err != nil {
		return appschedule.Input{}, err
	}
	return h.inputWith(ov, day, schoolID, taskID), nil
}

// inputWith 用已解析的覆盖值组装计划输入。
func (h *Handler) inputWith(ov resolvedOverrides, day, schoolID, taskID string) appschedule.Input {
	return appschedule.Input{
		SchoolID:      schoolID,
		SchoolTaskID:  taskID,
		Day:           day,
		Location:      h.cfg.Location,
		Workers:       h.cfg.Workers,
		Avg:           h.cfg.Avg,
		Rate:          h.cfg.Rate,
		Util:          h.cfg.Util,
		SlotsPerSlice: h.cfg.SlotsPerSlice,
		SignDist:      ov.signDist,
		UsePrefs:      ov.usePrefs,
		EdgeFront:     ov.front,
		EdgeBack:      ov.back,
	}
}

// weekendOpen 报告请求日是否允许铺行。
// 未接写回层时恒真（与既有行为一致）；周末键缺行=false（对齐日切构建）。
// 非周末不读库：只有周六/周日才解析对应键。
func (h *Handler) weekendOpen(ctx context.Context, day string) (bool, error) {
	if h.cfg.Overrides == nil {
		return true, nil
	}
	d, err := time.ParseInLocation("2006-01-02", day, h.cfg.Location)
	if err != nil {
		return false, errs.New(errs.CodeValidation, "day must be YYYY-MM-DD")
	}
	return h.cfg.Overrides.WeekendSign(ctx, d)
}

// today 返回配置时区的业务日。
func (h *Handler) today() string {
	return h.cfg.Clock.Now().In(h.cfg.Location).Format("2006-01-02")
}

// principal 解析作用域；计划管理面只给 master 与 admin。
func (h *Handler) principal(c *gin.Context) (corescope.Scope, bool) {
	scope, _, ok := h.adminPrincipal(c)
	return scope, ok
}

// adminPrincipal 解析作用域与会话主体，并限定 master/admin。
// 角色判据只此一处：预览/计划/容量/覆盖共用。
func (h *Handler) adminPrincipal(c *gin.Context) (corescope.Scope, coreauth.User, bool) {
	return resolveAdminPrincipal(h.authz, c)
}

// resolveAdminPrincipal 是包级判据：计划管理面与任务检索面共用。
// 角色判据只此一处：本包任何 Handler 不得另写一份。
func resolveAdminPrincipal(authz Authorizer, c *gin.Context) (corescope.Scope, coreauth.User, bool) {
	scope, user, ok := resolvePrincipalUser(authz, c)
	if !ok {
		return corescope.Scope{}, coreauth.User{}, false
	}
	if err := app.RequireScope(scope); err != nil {
		fail(c, err)
		return corescope.Scope{}, coreauth.User{}, false
	}
	if kind := scope.Kind(); kind != corescope.KindMaster && kind != corescope.KindAdmin {
		fail(c, errs.New(errs.CodeForbidden, "role cannot manage schedules"))
		return corescope.Scope{}, coreauth.User{}, false
	}
	return scope, user, true
}

// principalUser 解析作用域与会话主体。
func (h *Handler) principalUser(c *gin.Context) (corescope.Scope, coreauth.User, bool) {
	return resolvePrincipalUser(h.authz, c)
}

// resolvePrincipalUser 是包级判据：解析会话并把主体映射成作用域。
func resolvePrincipalUser(authz Authorizer, c *gin.Context) (corescope.Scope, coreauth.User, bool) {
	session, ok := coreauth.FromContext(c.Request.Context())
	if !ok {
		fail(c, errs.New(errs.CodeUnauthorized, "authentication required"))
		return corescope.Scope{}, coreauth.User{}, false
	}
	scope, _, err := authz.Authorize(c.Request.Context(), session.User)
	if err != nil {
		fail(c, err)
		return corescope.Scope{}, coreauth.User{}, false
	}
	return scope, session.User, true
}

// sessionUser 取会话主体。/api/me/time-pref 对任意已认证主体开放：
// 偏好行按会话 userID 归属，角色不参与判定。
func (h *Handler) sessionUser(c *gin.Context) (coreauth.User, bool) {
	_, user, ok := h.principalUser(c)
	if !ok {
		return coreauth.User{}, false
	}
	return user, true
}

// windowView 把领域视图转成传输形状。
func windowView(v coreschedule.WindowView) oapi.ScheduleWindow {
	out := oapi.ScheduleWindow{
		SchoolId: v.SchoolID, SchoolName: v.SchoolName,
		TaskId: v.TaskID, TaskName: v.TaskName, Enabled: v.Enabled,
	}
	day := v.Day
	out.Day = &day
	if v.Cached {
		start, end := v.Start, v.End
		source := v.Source
		version := v.Version
		out.Start, out.End = &start, &end
		out.Source, out.Version = &source, &version
	}
	return out
}

// planResponse 把预览转成传输形状。
// enabled 来自任务元数据：停用任务只可预览，计划响应必须能辨识（k0y-6）。
func planResponse(p appschedule.Preview, enabled bool) oapi.SchedulePlan {
	rows := make([]oapi.ScheduleRow, len(p.Rows))
	for i, r := range p.Rows {
		rows[i] = oapi.ScheduleRow{AccountId: r.AccountID, RunAt: r.RunAt}
	}
	hist := make(map[string]int, len(p.Histogram))
	for k, v := range p.Histogram {
		hist[strconv.Itoa(k)] = v
	}
	out := oapi.SchedulePlan{
		Day: p.Day, Enabled: enabled, Source: oapi.ScheduleWindowSource(p.Source),
		WindowStart: p.WindowStart, WindowEnd: p.WindowEnd, Version: p.Version,
		Capacity: p.Capacity, Demand: p.Demand, Shortfall: p.Shortfall,
		Histogram: hist, Rows: rows,
	}
	if p.Note != "" {
		note := p.Note
		out.Note = &note
	}
	return out
}

// timePrefView 把自选读数转成基础传输形状。
// slots 始终由服务端生成：窗口为空时省略整个键，而不是给空数组。
// 基础形状没有账号上下文：pct 记 0（无拥挤度数据），edge_note 空，
// estimated=null 且 estimate_note=待生成；入口层取到任务后再覆写这些字段。
func timePrefView(v apptimepref.View) oapi.TimePref {
	out := oapi.TimePref{
		OffsetMin:    v.OffsetMin,
		Allowed:      v.Allowed,
		EstimateNote: "待生成",
		Window: oapi.TimePrefWindow{
			Start: v.Window.Start,
			End:   v.Window.End,
		},
	}
	if len(v.Slots) > 0 {
		slots := make([]oapi.TimePrefSlot, len(v.Slots))
		for i, slot := range v.Slots {
			slots[i] = oapi.TimePrefSlot{
				OffsetMin: slot.OffsetMin,
				Label:     slot.Label,
				Disabled:  slot.Disabled,
				Pct:       0,
				EdgeNote:  "",
			}
			if slot.Reason != "" {
				reason := slot.Reason
				slots[i].Reason = &reason
			}
		}
		out.Slots = &slots
	}
	return out
}

// fail 写标准错误信封。
func fail(c *gin.Context, err error) {
	respond.Error(c.Writer, c.Request, err)
}
