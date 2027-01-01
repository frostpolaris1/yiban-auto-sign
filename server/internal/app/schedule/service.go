// Package schedule 实现计划构建与预览用例（P4-C）。
//
// # 功能
// 解析当日窗口（平台 > 缓存 > 回退），构建账号落点计划，
// 幂等落库并在窗口版本变化时重排未执行的计划行。
// Preview 与 Build 共用同一个构建函数：预览就是计划本身，不是另一套估算。
// 本包**不**发 HTTP 请求、**不**写 SQL、**不**实现入口端点。
//
// # 归属
// app 层用例。端口见 repo.go：存储类接 adapters/pg，
// Discoverer 由 P4-F 用 signing provider 接线（本批无实现）。
//
// # 复用
// Service、Input、Preview、Row；端口 WindowStore、PlanStore、Accounts、Discoverer。
//
// # 口径
// 业务日按 Input.Location 解析；窗口来源取 contract.WindowSource 三值。
// 建计划、写覆盖与 POST refresh 预览用实时窗口（先问平台）；
// GET 预览与只读报告只读缓存，显式 Refresh 才重新发现
// （k0y-4 / F5：GET 路径无平台副作用）。
// 停用任务可预览，不可建计划与写覆盖：回 conflict（k0y-6）。
package schedule

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	appcore "github.com/frostpolaris1/yiban-auto-sign/server/internal/app"
	appevents "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/events"
	coreaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/audit"
	corecapacity "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/capacity"
	coreclock "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	coreerrs "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/errs"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/logfield"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/mask"
	corenotify "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/notify"
	coreplan "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/plan"
	coreschedule "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/schedule"
	corescope "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/scope"
	corewindow "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/window"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/signing/contract"
)

// SignDist 是铺点分布档（批 3c）。零值＝SignDistFront＝现行默认档。
// 字符串词表（front/uniform）单源在 app/settings；本包不感知配置，
// 只按装配层映射后的枚举分发铺点（app 目录之间不互相 import）。
type SignDist int

const (
	// SignDistFront 顺序装满前段（现行默认档：既有 Front=true）。
	SignDistFront SignDist = iota
	// SignDistUniform 全窗分层（摊薄峰值：既有 Front=false）。
	SignDistUniform
)

// Input 是一次计划构建的输入。
type Input struct {
	SchoolID     string
	SchoolTaskID string
	Day          string // YYYY-MM-DD 业务日
	Location     *time.Location
	// Workers 是并发通道数；Avg 是单账号尝试耗时。
	Workers int
	Avg     time.Duration
	// Rate 是出口速率（attempt/s）；Util 是容量利用系数。
	Rate float64
	Util float64
	// SlotsPerSlice 是每个 5 分钟片的账号槽数。
	SlotsPerSlice int
	// SignDist 是铺点分布档；零值=SignDistFront（现行默认档）。
	// 3c：日切构建从 settings 写回解析后代入；HTTP 手动面用装配静态档。
	SignDist SignDist
	// UsePrefs 为真时读取并应用用户自选偏移。
	// 它是部署开关：关掉后已存偏好不再影响计划。
	UsePrefs bool
	// EdgeFront / EdgeBack 是有效窗口两端让出的时长；0 表示不裁剪。
	EdgeFront time.Duration
	EdgeBack  time.Duration
	// Refresh 要求重新发现平台窗口（k0y-4）。
	// 只对只读报告与预览生效：入口按 refresh 查询参数置位。
	// Build 与 Override 恒查平台，忽略本字段。
	Refresh bool
	// WeekendClosed 表示请求日的周末门关闭：既有校验照跑，
	// 写阶段跳过，回执 0 行 + note，来源 weekend_closed。
	WeekendClosed bool
	// Explicit 表示显式发现/写库的 HTTP 手动面：
	// POST refresh、POST plan、POST override。GET 只读路径为 false。
	// 显式路径在写库/发现前先判急停（PausedError → 入口 503）；
	// 日切与自动兜底（Explicit=false）保持容忍回退。
	Explicit bool
	// override 是 Override 用例内部注入的待写覆盖：预览按它算，
	// 不读库内旧覆盖，落库与覆盖行同事务。入口层不可设置（未导出）。
	override *coreschedule.WindowOverride
	// Actor 是 Build 审计的操作者；零值表示系统引擎（日切/启动补建）。
	// 手动建计划由入口层传入会话主体，审计据此归因。
	Actor coreaudit.Actor
}

// Row 是一行计划落点。
type Row struct {
	AccountID string
	RunAt     time.Time
}

// Preview 是计划的可预览结果：同一构建函数产出，Build 落库的就是这些行。
type Preview struct {
	Day         string
	Source      contract.WindowSource
	WindowStart time.Time
	WindowEnd   time.Time
	// Version 在 Preview 里是当前缓存版本；Build 返回的是落库后版本。
	Version   int
	Capacity  int
	Demand    int
	Shortfall int
	// Binding 是容量瓶颈归属（workers 或 egress_rate）。
	Binding corecapacity.Binding
	// SuggestedWorkers 是建议的总并发通道数；0 表示不给建议。
	SuggestedWorkers int
	// Histogram 是 5 分钟片的落点计数，键为片号（相对有效窗口起点）。
	Histogram map[int]int
	Rows      []Row
	// Note 是可选的人类可读回执（如周末门关闭导致 0 行）。
	// 空串表示无附加说明；入口层据此决定响应是否带 note。
	Note string
}

// Service 是计划用例服务。
type Service struct {
	deps Deps
	log  *slog.Logger
}

// Notifier 是计划事件的发布端口（实现为 app/events.Broker 的适配器）。
// kind 取 app/events 的 Type 词表。为 nil 时不发布，现行为不变。
// 实现必须不阻塞；实现 panic 视为发布失败，只丢事件（见 publish）。
type Notifier interface {
	PlanEvent(ctx context.Context, schoolID, taskID, day string, kind string, payload map[string]any)
}

// NewService 构造服务。缺依赖即失败。
func NewService(deps Deps) (*Service, error) {
	if deps.Windows == nil {
		return nil, errors.New("schedule: nil window store")
	}
	if deps.Plans == nil {
		return nil, errors.New("schedule: nil plan store")
	}
	if deps.Accounts == nil {
		return nil, errors.New("schedule: nil account source")
	}
	if deps.Discover == nil {
		return nil, errors.New("schedule: nil window discoverer")
	}
	if deps.Tx == nil {
		return nil, errors.New("schedule: nil transaction manager")
	}
	if deps.Clock == nil {
		deps.Clock = coreclock.System{}
	}
	log := deps.Logger
	if log == nil {
		log = slog.Default()
	}
	return &Service{deps: deps, log: log}, nil
}

// Preview 只算不写：返回窗口解析结果与完整计划行。
// 与 Build 同一解析口径（预览就是计划），故不节流；Refresh 不影响本方法。
// **有平台发现**：入口只在 POST /api/schedule/preview/refresh 调用它。
// 显式路径先判急停：paused 优先于周末门与既有覆盖，回 503。
// 周末门关闭时校验照跑，回执 0 行 + note（不发现平台）。
// 停用任务同样可预览（k0y-6）。
func (s *Service) Preview(ctx context.Context, in Input) (Preview, error) {
	if err := validateInput(in); err != nil {
		return Preview{}, err
	}
	if in.Explicit {
		if err := s.requireNotPaused(ctx); err != nil {
			return Preview{}, err
		}
	}
	if in.WeekendClosed {
		return s.closedPreview(ctx, in)
	}
	p, _, err := s.previewWithWindow(ctx, in, policyLive)
	return p, err
}

// PreviewCached 是 GET /api/schedule/preview 的只读路径（F5 / D3）：
// 覆盖 > 缓存 > 回退，**不**发现平台、不写库。无缓存时用回退窗口。
// 强制刷新走 Preview（POST /api/schedule/preview/refresh）。
func (s *Service) PreviewCached(ctx context.Context, in Input) (Preview, error) {
	if err := validateInput(in); err != nil {
		return Preview{}, err
	}
	in.Refresh = false
	if in.WeekendClosed {
		return s.closedPreview(ctx, in)
	}
	p, _, err := s.previewWithWindow(ctx, in, policyCached)
	return p, err
}

// Report 计算容量报告所需的计划指标（k0y-4）。
//
// 窗口解析默认只读缓存：有当日缓存时零平台调用；无缓存时用回退窗口，
// **不**自动发现。Refresh 为真时才做一次平台发现并落缓存
// （POST /api/capacity/refresh）。
// 存在合法覆盖时不写缓存（见 storeFresh）：缓存窗口保持覆盖行。
// 报告采用的窗口仍以覆盖优先；与计划同一口径。
// 停用任务同样可报告容量（k0y-6）。
func (s *Service) Report(ctx context.Context, in Input) (Preview, error) {
	p, res, err := s.previewWithWindow(ctx, in, policyCached)
	if err != nil {
		return Preview{}, err
	}
	version, err := s.storeFresh(ctx, res)
	if err != nil {
		return Preview{}, err
	}
	p.Version = version
	return p, nil
}

// storeFresh 把本次新发现的平台窗口写进当日缓存，返回生效版本。
// 只写 fresh：回退窗口不是发现结果，覆盖不是本路径的写入对象。
// 存在合法覆盖时不写库：缓存行是 worker 的窗口判据（只读缓存），
// 改写它会让覆盖失效，pending 行可能被按平台窗口判终态。
// 与缓存同值同源时不写库：刷新是幂等的，不推版本。
// 版本竞争（ErrWindowStale）不算失败：并发写者已写入平台窗口，
// 本次以读到的缓存版本为准。
func (s *Service) storeFresh(ctx context.Context, res windowResolution) (int, error) {
	version := res.version()
	if !res.freshOK || res.overrideOK {
		return version, nil
	}
	if res.cacheOK && res.cached.Source == res.fresh.Source &&
		res.cached.Start.Equal(res.fresh.Start) && res.cached.End.Equal(res.fresh.End) {
		return version, nil
	}
	saved, err := s.deps.Windows.PutWindow(ctx, res.fresh, version)
	if errors.Is(err, coreschedule.ErrWindowStale) {
		return version, nil
	}
	if err != nil {
		return version, err
	}
	return saved, nil
}

// Build 构建计划并落库：窗口变化时同事务内写窗口、重排 pending、补插。
// 版本竞争（ErrWindowStale）时整体重试一次；仍失败即上抛。
// 事务由本方法自开：入口层不得再包一层事务（提交时点会随之改变）。
// 成功且窗口真实变化后发 window.changed。
// 容量缺口自然降级：按可用容量落库并照常成功，不做运行期自适应；
// 缺口事件与管理员通知在落库后发出（见 publishCapacity）。
// 停用任务拒建计划（k0y-6）：回 conflict，且在发现平台窗口之前拒绝。
// 周末门关闭：停用/参数校验先跑，之后回 0 行 + note，不写库。
func (s *Service) Build(ctx context.Context, in Input) (Preview, error) {
	if err := validateInput(in); err != nil {
		return Preview{}, err
	}
	if err := s.requireEnabled(ctx, in.SchoolTaskID); err != nil {
		return Preview{}, err
	}
	if in.Explicit {
		if err := s.requireNotPaused(ctx); err != nil {
			return Preview{}, err
		}
	}
	if in.WeekendClosed {
		return s.closedPreview(ctx, in)
	}
	p, changed, err := s.buildOnce(ctx, in)
	if errors.Is(err, coreschedule.ErrWindowStale) {
		// 并发写者先进：重读缓存后整体重试一次。
		p, changed, err = s.buildOnce(ctx, in)
	}
	if err != nil {
		return Preview{}, err
	}
	s.publishWindow(ctx, in, p, changed)
	s.publishCapacity(ctx, in, p)
	return p, nil
}

// requireNotPaused 在显式手动面写库前判急停：暂停时零写入并回 PausedError。
// 未接暂停端口（测试/旧装配）时不判；查询故障原样上抛（故障不是未暂停）。
func (s *Service) requireNotPaused(ctx context.Context) error {
	if s.deps.Paused == nil {
		return nil
	}
	paused, err := s.deps.Paused(ctx)
	if err != nil {
		return err
	}
	if paused {
		return coreerrs.NewPaused()
	}
	return nil
}

// requireEnabled 读任务并拒绝停用任务。
// 任务不存在时 ErrNotFound 原样上抛：入口层已先判作用域。
func (s *Service) requireEnabled(ctx context.Context, taskID string) error {
	task, err := s.deps.Windows.Task(ctx, taskID)
	if err != nil {
		return err
	}
	return checkEnabled(task)
}

// checkEnabled 是停用判据的唯一实现：建计划与写覆盖共用（k0y-6）。
// 停用是"任务存在但不可操作"，故回 conflict，不回 not_found；
// 后者留给跨校与不存在，两者口径必须分开。
func checkEnabled(task coreschedule.TaskInfo) error {
	if task.Enabled {
		return nil
	}
	return coreerrs.New(coreerrs.CodeConflict, "任务已停用")
}

// Task 按作用域读任务元数据。
// 跨校与不存在一律 404：不区分"没有"与"不给你看"。
// 停用不影响读取：Enabled 原样下发给调用方；拒绝对停用任务的操作见 checkEnabled。
func (s *Service) Task(ctx context.Context, scope corescope.Scope, taskID string) (coreschedule.TaskInfo, error) {
	if err := requireScheduleScope(scope); err != nil {
		return coreschedule.TaskInfo{}, err
	}
	if taskID == "" {
		return coreschedule.TaskInfo{}, validation("task is required")
	}
	task, err := s.deps.Windows.Task(ctx, taskID)
	if err != nil {
		return coreschedule.TaskInfo{}, err
	}
	if !scopeAllowsSchool(scope, task.SchoolID) {
		return coreschedule.TaskInfo{}, coreerrs.New(coreerrs.CodeNotFound, "school task not found")
	}
	return task, nil
}

// CachedWindow 返回某任务某业务日的有效窗口，只读缓存与人工覆盖。
//
// 口径：覆盖 > 当日缓存 > 标准窗口回退；三者都按 EdgeFront/EdgeBack 裁剪。
// 本方法**不**发现平台窗口、**不**读账号、**不**构建计划行：
// 用户读面不得因任意注册用户请求触发平台登录（P1）。
// 无缓存或无覆盖时直接回退标准窗口；窗口不可用时返回校验错误。
func (s *Service) CachedWindow(ctx context.Context, in Input) (coreschedule.WindowRecord, error) {
	if err := validateInput(in); err != nil {
		return coreschedule.WindowRecord{}, err
	}
	loc := in.Location
	dayDate, err := time.ParseInLocation("2006-01-02", in.Day, loc)
	if err != nil {
		return coreschedule.WindowRecord{}, validation("day must be YYYY-MM-DD")
	}
	// 惰性解析默认窗（3b 复审 F2）：override 或缓存命中时根本不用 fallback 值，
	// settings 读故障不得把可用的读面变红——与 resolveWindow 的 default 分支同形。
	var raw coreschedule.WindowRecord
	hit := false
	cached, cacheErr := s.deps.Windows.GetWindow(ctx, in.SchoolTaskID, in.Day)
	if cacheErr != nil && !isNotFound(cacheErr) {
		return coreschedule.WindowRecord{}, cacheErr
	}
	if cacheErr == nil && corewindow.Validate(corewindow.Window{Start: cached.Start, End: cached.End}) == nil {
		raw, hit = cached, true
	}
	override, ovErr := s.deps.Windows.GetOverride(ctx, in.SchoolTaskID, in.Day)
	if ovErr != nil && !isNotFound(ovErr) {
		return coreschedule.WindowRecord{}, ovErr
	}
	if ovErr == nil && corewindow.Validate(corewindow.Window{Start: override.Start, End: override.End}) == nil {
		raw = coreschedule.WindowRecord{
			SchoolTaskID: in.SchoolTaskID,
			Day:          in.Day,
			Start:        override.Start,
			End:          override.End,
			Source:       string(contract.WindowOverride),
		}
		hit = true
	}
	if !hit {
		startMin, endMin, err := s.defaultWindow(ctx)
		if err != nil {
			return coreschedule.WindowRecord{}, err
		}
		raw = coreschedule.WindowRecord{
			SchoolTaskID: in.SchoolTaskID,
			Day:          in.Day,
			Start:        fallbackAt(dayDate, loc, startMin),
			End:          fallbackAt(dayDate, loc, endMin),
			Source:       string(contract.WindowFallback),
		}
	}
	eff, _ := corewindow.Window{Start: raw.Start, End: raw.End}.
		Effective(in.EdgeFront, in.EdgeBack)
	if err := corewindow.Validate(eff); err != nil {
		return coreschedule.WindowRecord{}, validation("window has no positive span: " + err.Error())
	}
	raw.Start, raw.End = eff.Start, eff.End
	return raw, nil
}

// SelfContext 解析用户自选读面的当日账号与任务上下文。
//
// 取法（读面必须稳定：同一用户同一业务日多次读取得到同一任务）：
//  1. 用户名下生效账号（一人一号；没有则 HasAccount=false）；
//  2. 该账号当日任务行按"未了结优先、run_at、任务名、任务 ID"排序，
//     取第一行——即最早要执行的那一个；多任务时不让窗口与拥挤度随机跳变；
//  3. 当日没有任务行（通常业务日 00:10 建计划之前）时，取学校启用任务按
//     任务名、任务 ID 排序的第一条；没有启用任务则 HasTask=false。
//
// TaskID 只在本层与入口层组装窗口/拥挤度时使用，任何用户响应都不得带出。
// Self 未装配时返回零值：调用方保持既有标准窗口行为。
func (s *Service) SelfContext(ctx context.Context, userID, day string) (coreschedule.SelfContext, error) {
	if userID == "" {
		return coreschedule.SelfContext{}, coreerrs.New(coreerrs.CodeInternal,
			"self context requires a user")
	}
	if !validDay(day) {
		return coreschedule.SelfContext{}, validation("day must be YYYY-MM-DD")
	}
	if s.deps.Self == nil {
		return coreschedule.SelfContext{}, nil
	}
	account, err := s.deps.Self.ActiveAccountByOwner(ctx, userID)
	if err != nil {
		if isNotFound(err) {
			return coreschedule.SelfContext{}, nil
		}
		return coreschedule.SelfContext{}, err
	}
	out := coreschedule.SelfContext{
		HasAccount: true,
		AccountID:  account.ID,
		SchoolID:   account.SchoolID,
	}
	rows, err := s.deps.Self.DayTaskRows(ctx, account.ID, day)
	if err != nil {
		return coreschedule.SelfContext{}, err
	}
	if len(rows) > 0 {
		runAt := rows[0].RunAt
		out.HasTask = true
		out.TaskID = rows[0].SchoolTaskID
		out.RunAt = &runAt
		return out, nil
	}
	tasks, err := s.deps.Self.AccountEnabledTasks(ctx, account.ID)
	if err != nil {
		return coreschedule.SelfContext{}, err
	}
	if len(tasks) > 0 {
		out.HasTask = true
		out.TaskID = tasks[0]
	}
	return out, nil
}

// ListWindows 返回作用域内各任务当日的窗口。
// 没有缓存的任务也返回一行（Cached=false）：管理面要看到"未发现"。
// 默认只读缓存（k0y-4 / F5）：GET 路径零平台调用。
// refresh 为真时全部重新发现（POST /api/schedule/windows/refresh）。
func (s *Service) ListWindows(ctx context.Context, scope corescope.Scope, day string, refresh bool) ([]coreschedule.WindowView, error) {
	if err := requireScheduleScope(scope); err != nil {
		return nil, err
	}
	if !validDay(day) {
		return nil, validation("day must be YYYY-MM-DD")
	}
	views, err := s.deps.Windows.ListWindows(ctx, scope, day)
	if err != nil {
		return nil, err
	}
	if !refresh {
		return views, nil
	}
	for i := range views {
		if err := s.refreshView(ctx, &views[i], day); err != nil {
			return nil, err
		}
	}
	return views, nil
}

// refreshView 发现一次平台窗口，落缓存并就地刷新列表行。
// 平台无窗口或发现失败时保留原行：不落回退窗口（见 storeFresh）。
// 存在合法覆盖时只完成发现、不改写缓存行：缓存行是 worker 的
// 窗口判据，改写它会让覆盖失效（同 storeFresh 的判据）。
// 与缓存同值同源时不写库：刷新是幂等的，不推版本。
// 版本竞争（ErrWindowStale）时保留读到的快照：并发写者已给出更新值。
func (s *Service) refreshView(ctx context.Context, v *coreschedule.WindowView, day string) error {
	found, err := s.deps.Discover.DiscoverWindow(ctx, v.TaskID)
	if err != nil {
		// 显式刷新（POST /api/schedule/windows/refresh）遇急停回 503；
		// 平台其它失败保持原口径：保留旧行，不把读面变红。
		if isPausedError(err) {
			return err
		}
		return nil
	}
	if corewindow.Validate(corewindow.Window{Start: found.Start, End: found.End}) != nil {
		return nil
	}
	active, err := s.overrideActive(ctx, v.TaskID, day)
	if err != nil {
		return err
	}
	if active {
		return nil
	}
	rec := coreschedule.WindowRecord{
		SchoolTaskID: v.TaskID, Day: day,
		Start: found.Start, End: found.End,
		Source: string(contract.WindowPlatform),
	}
	if v.Cached && v.Source == rec.Source && v.Start.Equal(rec.Start) && v.End.Equal(rec.End) {
		return nil
	}
	expected := 0
	if v.Cached {
		expected = v.Version
	}
	version, err := s.deps.Windows.PutWindow(ctx, rec, expected)
	if errors.Is(err, coreschedule.ErrWindowStale) {
		return nil
	}
	if err != nil {
		return err
	}
	v.Start, v.End, v.Source = rec.Start, rec.End, rec.Source
	v.Version, v.Cached = version, true
	return nil
}

// overrideActive 报告某任务某日是否存在合法人工覆盖。
// 判据与 resolveWindow 同源：覆盖存在且窗口形状合法。
// 读失败除"没有覆盖"外一律上抛，不把错误当成无覆盖。
func (s *Service) overrideActive(ctx context.Context, taskID, day string) (bool, error) {
	ov, err := s.deps.Windows.GetOverride(ctx, taskID, day)
	if err != nil {
		if isNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return corewindow.Validate(corewindow.Window{Start: ov.Start, End: ov.End}) == nil, nil
}

// Override 写一条人工窗口覆盖，并按新窗口重建当日计划。
//
// 覆盖优先级最高：同任务同日存在覆盖时不再采信平台窗口。
// 覆盖行与计划物化在**同一事务**：覆盖写、窗口缓存、pending 重排与补插
// 要么全落、要么全回滚，不再留下「覆盖已写、计划未建」的半态（P2-10）。
// 预览按请求窗口算（Input.override），不读库内旧覆盖；版本竞争
// （ErrWindowStale）时整体重试一次。
// 停用任务拒写覆盖（k0y-6）：判据在写库之前，回 conflict 且不留覆盖行。
func (s *Service) Override(ctx context.Context, scope corescope.Scope, in Input, start, end time.Time, reason string, actor coreaudit.Actor) (Preview, error) {
	if err := requireScheduleScope(scope); err != nil {
		return Preview{}, err
	}
	if err := validateInput(in); err != nil {
		return Preview{}, err
	}
	task, err := s.Task(ctx, scope, in.SchoolTaskID)
	if err != nil {
		return Preview{}, err
	}
	if task.SchoolID != in.SchoolID {
		return Preview{}, validation("task does not belong to the school")
	}
	if err := checkEnabled(task); err != nil {
		return Preview{}, err
	}
	reason = strings.TrimSpace(reason)
	if n := utf8.RuneCountInString(reason); n < 1 || n > 200 {
		return Preview{}, validation("reason must be 1 to 200 characters")
	}
	// 审计在事务末尾才校验 detail：先预检理由，避免覆盖/缓存/计划写完
	// 才因 PII 回 500。手机号与邮箱一律拒收，零写入。
	if _, err := coreaudit.EncodeDetail(map[string]any{"reason": reason}); err != nil {
		return Preview{}, validation("reason must not contain phone numbers or email addresses")
	}
	if !start.Before(end) {
		return Preview{}, validation("override start must be before end")
	}
	if !sameBusinessDay(start, in.Day, in.Location) || !sameBusinessDay(end, in.Day, in.Location) {
		return Preview{}, validation("override start and end must fall on the business day")
	}
	// 显式手动面先判急停：paused 优先于周末门与既有覆盖，零写入回 503。
	if in.Explicit {
		if err := s.requireNotPaused(ctx); err != nil {
			return Preview{}, err
		}
	}
	// 周末门关闭：全部既有校验已通过，仅在写阶段跳过。
	// 覆盖不落库，回执来源 weekend_closed，不回显请求窗口为生效值。
	if in.WeekendClosed {
		return s.closedPreview(ctx, in)
	}
	// 写覆盖面必须有审计端口：缺端口不是「跳过审计」，而是 fail-closed。
	if s.deps.Audit == nil {
		return Preview{}, coreerrs.New(coreerrs.CodeInternal, "audit repository is not configured")
	}
	ov := coreschedule.WindowOverride{
		SchoolTaskID: in.SchoolTaskID,
		Day:          in.Day,
		Start:        start,
		End:          end,
		Reason:       reason,
		CreatedBy:    actor.UserID,
	}
	in.override = &ov
	b, err := s.prepareBuild(ctx, in)
	if err != nil {
		return Preview{}, err
	}
	// 旧值必须来自事务内、PutOverride 之前的读取：覆盖第二遍时审计要记
	// 库内旧窗，不能把请求里的新值当成旧值。版本竞争重试也一样重读。
	var prev *coreschedule.WindowOverride
	putOverride := func(ctx context.Context) error {
		stored, err := s.deps.Windows.GetOverride(ctx, in.SchoolTaskID, in.Day)
		switch {
		case err == nil:
			prev = &stored
		case isNotFound(err):
			prev = nil
		default:
			return err
		}
		return s.deps.Windows.PutOverride(ctx, ov)
	}
	// 审计是事务最后一条语句：覆盖、缓存、重排、补插、容量释放全落才追加；
	// Append 失败整批回滚，覆盖不留在库里（fail-closed）。
	appendAudit := func(ctx context.Context) error {
		_, err := s.deps.Audit.Append(ctx, windowOverrideEntry(in, ov, prev, actor, s.deps.Clock.Now().UTC()))
		return err
	}
	changed, err := s.writeBuild(ctx, in, b, putOverride, appendAudit)
	if errors.Is(err, coreschedule.ErrWindowStale) {
		b, err = s.prepareBuild(ctx, in)
		if err != nil {
			return Preview{}, err
		}
		prev = nil
		changed, err = s.writeBuild(ctx, in, b, putOverride, appendAudit)
	}
	if err != nil {
		return Preview{}, err
	}
	// 覆盖同样可能改变容量（窗口变短/账号变多）：与 Build 同一口径。
	s.publishWindow(ctx, in, b.preview, changed)
	s.publishCapacity(ctx, in, b.preview)
	return b.preview, nil
}

// sameBusinessDay 报告 t 在 loc 下是否为 day（YYYY-MM-DD）。
func sameBusinessDay(t time.Time, day string, loc *time.Location) bool {
	return t.In(loc).Format("2006-01-02") == day
}

// validDay 检查业务日形状。日期本身由 time.ParseInLocation 在构建时校验。
func validDay(day string) bool {
	if len(day) != len("2006-01-02") {
		return false
	}
	_, err := time.Parse("2006-01-02", day)
	return err == nil
}

// requireScheduleScope 限定计划管理面只给 master 与 admin。
func requireScheduleScope(scope corescope.Scope) error {
	if err := appcore.RequireScope(scope); err != nil {
		return err
	}
	switch scope.Kind() {
	case corescope.KindMaster, corescope.KindAdmin:
		return nil
	default:
		return coreerrs.New(coreerrs.CodeForbidden, "role cannot manage schedules")
	}
}

// scopeAllowsSchool 报告 scope 是否可管理该院校。
// admin 的空绑定列表看不到任何院校：空集合不等于全部。
func scopeAllowsSchool(scope corescope.Scope, schoolID string) bool {
	if scope.Kind() == corescope.KindMaster {
		return true
	}
	for _, id := range scope.SchoolIDs() {
		if id == schoolID {
			return true
		}
	}
	return false
}

// buildPlan 是一次构建的预览与落库计划。
type buildPlan struct {
	preview Preview
	res     windowResolution
	rows    []coreschedule.PlanRow
	// excess 是超出容量的账号 ID（容量缺口时非空）。
	excess []string
}

// buildOnce 是一次完整尝试：预览 → 容量降级 → 同事务写入。
// 返回值带 changed：窗口是否真实重写（发布判据用）。
// 容量缺口自然降级：按可用容量截断计划行（能排多少排多少），
// Preview 的数字保持真实口径，缺口在落库后由调用方发出。
// 缩容重建时超出容量的 pending 行落 skipped(capacity_released)：
// 不物理删除，保留当日任务历史；否则它们仍会被 ClaimDue 认领。
func (s *Service) buildOnce(ctx context.Context, in Input) (Preview, bool, error) {
	b, err := s.prepareBuild(ctx, in)
	if err != nil {
		return Preview{}, false, err
	}
	// 审计是事务最后一条语句：计划写全成功才追加；缺审计端口或追加失败
	// 整体回滚（fail-closed），不留下无归因的计划物化。
	appendAudit := func(ctx context.Context) error {
		if s.deps.Audit == nil {
			return coreerrs.New(coreerrs.CodeInternal, "audit repository is not configured")
		}
		_, err := s.deps.Audit.Append(ctx, planBuildEntry(in, b, s.deps.Clock.Now().UTC()))
		return err
	}
	changed, err := s.writeBuild(ctx, in, b, nil, appendAudit)
	if err != nil {
		return Preview{}, false, err
	}
	return b.preview, changed, nil
}

// planBuildEntry 构造一次计划构建的审计条目。
// 操作者来自 Input.Actor；零值表示系统引擎（日切/启动补建）。
// detail 只记字段与计划行数：无自由文本容量，不构成隐私面。
func planBuildEntry(in Input, b *buildPlan, ts time.Time) coreaudit.Entry {
	actor := in.Actor
	label := actor.Label
	if label == "" {
		label = "engine"
	}
	return coreaudit.Entry{
		TS:          ts.UTC(),
		SchoolID:    in.SchoolID,
		ActorUserID: actor.UserID,
		ActorRole:   actor.Role,
		ActorLabel:  label,
		Action:      coreaudit.ActionSchedulePlanBuild,
		TargetType:  "school_task",
		TargetID:    in.SchoolTaskID,
		Detail: map[string]any{
			"field": "plan",
			"count": int64(len(b.rows)),
		},
	}
}

// stalePendingResult 是跨日 pending 行的跳过结论词，与 worker 的
// window_closed 同词（本包不 import app/worker，按字面复写）。
const stalePendingResult = "window_closed"

// SkipStalePending 把 day 之前的 pending 行落 skipped(window_closed)。
// 日切构建在铺当日计划前调用：跨业务日的行不会再被认领，
// 必须当日了结并保留历史（P1-6）。返回落结论的行数。
func (s *Service) SkipStalePending(ctx context.Context, day string) (int64, error) {
	if !validDay(day) {
		return 0, validation("day must be YYYY-MM-DD")
	}
	return s.deps.Plans.SkipStalePending(ctx, day, stalePendingResult)
}

// prepareBuild 做一次实时预览并降级到可用容量；不写库。
// Override 复用它：覆盖窗口先注入 Input，预览与落库看到同一份几何。
func (s *Service) prepareBuild(ctx context.Context, in Input) (*buildPlan, error) {
	p, res, err := s.previewWithWindow(ctx, in, policyLive)
	if err != nil {
		return nil, err
	}
	rows := planRows(in, p.Rows)
	var excess []string
	if p.Shortfall > 0 {
		rows, excess, p = degradeToCapacity(in, p)
	}
	return &buildPlan{preview: p, res: res, rows: rows, excess: excess}, nil
}

// writeBuild 在一个事务里物化计划：可选前置写（Override 的覆盖行）、
// 容量释放复活、窗口缓存、重排、补插与容量释放。before/after 失败都整批
// 回滚；after 固定排在最后（Override 的审计链追加，P2-3）。
// 窗口变化与计划几何变化分开判定：窗口版本/事件只随真实窗口变化，
// 名册或档位变化只触发重排（P1-8）。
// 每次重建先复活当日 capacity_released 行再按当前容量截断：容量回升
// （override 撤销/窗口变长/重建）时被释放的行回到 pending，结果等于
// 当前容量的确定态（revive→truncate 幂等）。其他 skipped 词绝不复活。
func (s *Service) writeBuild(ctx context.Context, in Input, b *buildPlan, before, after func(context.Context) error) (bool, error) {
	windowChanged := b.res.changed()
	planChanged := windowChanged
	if !planChanged {
		existing, err := s.deps.Plans.PendingPlan(ctx, in.SchoolTaskID, in.Day)
		if err != nil {
			return false, err
		}
		planChanged = planGeometryChanged(existing, b.rows)
	}
	err := s.deps.Tx.InTx(ctx, func(ctx context.Context) error {
		if before != nil {
			if err := before(ctx); err != nil {
				return err
			}
		}
		revived, err := s.deps.Plans.ReviveCapacityReleased(ctx, in.SchoolTaskID, in.Day, planAccountIDs(b.rows))
		if err != nil {
			return err
		}
		if revived > 0 {
			// 复活行的 run_at 暂留，必须统一重排到当前几何。
			planChanged = true
		}
		if windowChanged {
			version, err := s.deps.Windows.PutWindow(ctx, b.res.effective, b.res.version())
			if err != nil {
				return err
			}
			b.preview.Version = version
		}
		if planChanged {
			if _, err := s.deps.Plans.RearrangePlan(ctx, in.SchoolTaskID, in.Day, b.rows); err != nil {
				return err
			}
		}
		if _, err := s.deps.Plans.InsertPlan(ctx, b.rows); err != nil {
			return err
		}
		if len(b.excess) > 0 {
			if _, err := s.deps.Plans.SkipPlanRows(ctx, in.SchoolTaskID, in.Day, b.excess, capacityReleasedResult); err != nil {
				return err
			}
		}
		// 审计必须是事务最后一条语句（P2-3）：前面的写全成功才追加。
		if after != nil {
			return after(ctx)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return windowChanged, nil
}

// windowOverrideEntry 构造人工覆盖的审计条目（P2-3）。
// changes 的旧值来自事务内 PutOverride 之前的覆盖行（prev 为 nil 即首次覆盖，
// 两段旧值都是 null）；目标恒为 school_task，SchoolID 取请求的学校。
// Actor 由入口会话构造，Label 已掩码；reason 已在入口预检过 PII。
func windowOverrideEntry(in Input, ov coreschedule.WindowOverride, prev *coreschedule.WindowOverride, actor coreaudit.Actor, ts time.Time) coreaudit.Entry {
	var oldStart, oldEnd any
	if prev != nil {
		oldStart, oldEnd = prev.Start.Unix(), prev.End.Unix()
	}
	return coreaudit.Entry{
		TS:          ts,
		SchoolID:    in.SchoolID,
		ActorUserID: actor.UserID,
		ActorRole:   actor.Role,
		ActorLabel:  actor.Label,
		Action:      coreaudit.ActionScheduleWindowOverride,
		TargetType:  "school_task",
		TargetID:    in.SchoolTaskID,
		Detail: map[string]any{
			"changes": map[string][2]any{
				"window.start": {oldStart, ov.Start.Unix()},
				"window.end":   {oldEnd, ov.End.Unix()},
			},
			"reason": ov.Reason,
		},
	}
}

// planAccountIDs 取新计划名单里的账号集合（复活只允许命中这些行）。
func planAccountIDs(rows []coreschedule.PlanRow) []string {
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.AccountID)
	}
	return ids
}

// planGeometryChanged 报告新计划是否与库内 pending 行不同（P1-8）。
// 库内没有 pending 行时没有可重排的对象：新行由 InsertPlan 补插。
// 只比较新计划里的账号：库内 pending 行若属于已不在名册的账号，
// 由跨日清理处理，不驱动重排。已终态的账号不在 pending 集合里，
// 会被视为「新行」——多一次幂等 RearrangePlan，不改变任何结论。
// capacity_released 是例外：它由 writeBuild 的 revive 步翻回 pending
// 并强制重排，不能按「终态不改变结论」处理。
func planGeometryChanged(existing, rows []coreschedule.PlanRow) bool {
	if len(existing) == 0 {
		return false
	}
	byAccount := make(map[string]time.Time, len(existing))
	for _, r := range existing {
		byAccount[r.AccountID] = r.RunAt
	}
	for _, r := range rows {
		at, ok := byAccount[r.AccountID]
		if !ok || !at.Equal(r.RunAt) {
			return true
		}
	}
	return false
}

// capacityReleasedResult 是容量缩容时超出容量行的跳过结论词。
// 它是 sign_tasks.result 的自由文本，不是状态枚举：状态仍是既有
// skipped（core/status 闭集内），当日不再执行。
const capacityReleasedResult = "capacity_released"

// degradeToCapacity 把预览截到可用容量：能排多少排多少。
// 截尾前按 run_at 升序选行（同刻按账号 ID 兜底）：用户自选的早槽
// 可能落在账号序的后面，按账号序切会把它丢掉（P1-7）。
// 返回行保持原铺点顺序；直方图按截后行重算，与返回的行同源。
// demand/capacity/shortfall/瓶颈/建议值一律不动：缺口是事实，
// 响应与告警都要如实看到。
// 第二个返回值是超出容量的账号 ID：调用方把它们在库内的 pending 行
// 落 skipped，避免缩容后仍全量签（P0-1）。
// 调用前提是 Shortfall>0，此时 capacity < demand == len(rows)。
func degradeToCapacity(in Input, p Preview) ([]coreschedule.PlanRow, []string, Preview) {
	order := make([]int, len(p.Rows))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, b := p.Rows[order[i]], p.Rows[order[j]]
		if !a.RunAt.Equal(b.RunAt) {
			return a.RunAt.Before(b.RunAt)
		}
		return a.AccountID < b.AccountID
	})
	keep := make(map[int]bool, p.Capacity)
	for _, idx := range order[:p.Capacity] {
		keep[idx] = true
	}
	kept := make([]Row, 0, p.Capacity)
	excessIDs := make([]string, 0, len(p.Rows)-p.Capacity)
	for i, r := range p.Rows {
		if keep[i] {
			kept = append(kept, r)
			continue
		}
		excessIDs = append(excessIDs, r.AccountID)
	}
	hist := make(map[int]int, len(kept))
	for _, r := range kept {
		hist[coreplan.SlotOf(r.RunAt.Sub(p.WindowStart))]++
	}
	p.Rows = kept
	p.Histogram = hist
	return planRows(in, kept), excessIDs, p
}

// publishWindow 在窗口真实变化后发 window.changed。
// 未变化的重算不产生事件：管理员视角下没有新信息。
func (s *Service) publishWindow(ctx context.Context, in Input, p Preview, changed bool) {
	if !changed || s.deps.Notifier == nil {
		return
	}
	defer func() { _ = recover() }() // 发布失败只丢事件
	s.deps.Notifier.PlanEvent(ctx, in.SchoolID, in.SchoolTaskID, in.Day,
		appevents.TypeWindowChanged, map[string]any{
			"source":  string(p.Source),
			"version": p.Version,
			"start":   p.WindowStart,
			"end":     p.WindowEnd,
		})
}

// publishCapacity 在出现容量缺口后发 capacity.changed，并投递管理员通知。
// 口径偏差（已申报）：服务无历史 Shortfall 可比，取「Shortfall>0 即发」；
// 缺口持续时会重复发布，管理员侧按幂等处理。
// 两个端口各自判空：缺 SSE 端口不影响通知投递，反之亦然。
func (s *Service) publishCapacity(ctx context.Context, in Input, p Preview) {
	if p.Shortfall <= 0 {
		return
	}
	s.publishCapacityEvent(ctx, in, p)
	s.alertCapacity(ctx, in, p)
}

// publishCapacityEvent 发 capacity.changed。未装配 Notifier 时不发。
func (s *Service) publishCapacityEvent(ctx context.Context, in Input, p Preview) {
	if s.deps.Notifier == nil {
		return
	}
	defer func() { _ = recover() }() // 发布失败只丢事件
	payload := map[string]any{
		"capacity":  p.Capacity,
		"demand":    p.Demand,
		"shortfall": p.Shortfall,
		"binding":   string(p.Binding),
	}
	if p.SuggestedWorkers > 0 {
		payload["suggested_workers"] = p.SuggestedWorkers
	}
	s.deps.Notifier.PlanEvent(ctx, in.SchoolID, in.SchoolTaskID, in.Day,
		appevents.TypeCapacityChanged, payload)
}

// capacityAlertTimeout 是一次通知投递的上限：发布请求不得因通知而挂起。
const capacityAlertTimeout = 2 * time.Second

// alertCapacity 投递容量缺口通知。端口为 nil 时不投递；
// 失败只记日志，panic 记一条不含 panic 值的警告，不改 Build 的返回。
// 去重键带 school_task_id 与业务日：缺口期内重复发布由唯一键吸收。
func (s *Service) alertCapacity(ctx context.Context, in Input, p Preview) {
	if s.deps.CapacityAlerts == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			s.log.Warn("schedule: capacity alert dispatch panicked",
				logfield.KeyEvent, "notify.dispatch_panic",
				logfield.KeySchoolTaskID, in.SchoolTaskID)
		}
	}()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), capacityAlertTimeout)
	defer cancel()
	if err := s.deps.CapacityAlerts.Dispatch(ctx, corenotify.Event{
		Category:  corenotify.CategoryCapacityRejected,
		SchoolID:  in.SchoolID,
		DedupeKey: "capacity_rejected/" + in.SchoolTaskID + "/" + in.Day,
		Day:       in.Day,
		Capacity: corenotify.CapacityFigures{
			Demand:           p.Demand,
			Capacity:         p.Capacity,
			Shortfall:        p.Shortfall,
			Binding:          string(p.Binding),
			SuggestedWorkers: p.SuggestedWorkers,
		},
	}); err != nil {
		s.log.Warn("schedule: capacity alert dispatch failed",
			logfield.KeyEvent, "notify.dispatch_failed",
			logfield.KeySchoolTaskID, in.SchoolTaskID,
			logfield.KeyError, err.Error())
	}
}

// windowPolicy 是窗口解析口径。
type windowPolicy int

const (
	// policyLive 先问平台：预览、建计划与写覆盖都用实时窗口。
	policyLive windowPolicy = iota
	// policyCached 默认读缓存：只读报告用（k0y-4）。
	// 有当日缓存时零平台调用；无缓存或 Input.Refresh 为真时才发现一次。
	policyCached
)

// windowResolution 是一次窗口解析的结果。
// effective 是报告与计划采用的窗口：覆盖 > 平台 > 缓存 > 回退。
// fresh 是本次新发现的平台窗口；freshOK 为真时待落缓存。
// cached 是当日缓存行；cacheOK 为假时无意义。
// overrideOK 为真表示存在合法人工覆盖。
type windowResolution struct {
	effective  coreschedule.WindowRecord
	cached     coreschedule.WindowRecord
	cacheOK    bool
	fresh      coreschedule.WindowRecord
	freshOK    bool
	overrideOK bool
}

// version 返回当日缓存版本；无缓存为 0。
func (r windowResolution) version() int {
	if !r.cacheOK {
		return 0
	}
	return r.cached.Version
}

// changed 报告 effective 与当日缓存是否不同；无缓存即不同。
// 判据与 PutWindow + RearrangePlan 的触发口径同源（Build 用）。
func (r windowResolution) changed() bool {
	if !r.cacheOK {
		return true
	}
	return !r.cached.Start.Equal(r.effective.Start) ||
		!r.cached.End.Equal(r.effective.End) ||
		r.cached.Source != r.effective.Source
}

// previewWithWindow 返回预览与本次窗口解析结果。
func (s *Service) previewWithWindow(ctx context.Context, in Input, policy windowPolicy) (Preview, windowResolution, error) {
	if err := validateInput(in); err != nil {
		return Preview{}, windowResolution{}, err
	}
	loc := in.Location
	dayDate, err := time.ParseInLocation("2006-01-02", in.Day, loc)
	if err != nil {
		return Preview{}, windowResolution{}, validation("day must be YYYY-MM-DD")
	}
	res, err := s.resolveWindow(ctx, in, dayDate, loc, policy)
	if err != nil {
		return Preview{}, windowResolution{}, err
	}
	eff, _ := corewindow.Window{Start: res.effective.Start, End: res.effective.End}.
		Effective(in.EdgeFront, in.EdgeBack)
	if err := corewindow.Validate(eff); err != nil {
		return Preview{}, windowResolution{}, validation("window has no positive span: " + err.Error())
	}
	p, err := s.buildRows(ctx, in, eff, res.effective)
	if err != nil {
		return Preview{}, windowResolution{}, err
	}
	p.Version = res.version()
	return p, res, nil
}

// closedPreview 返回周末门关闭时的 0 行回执。
// 窗口走只读缓存/覆盖/回退（不发现平台、不写库）；来源标 weekend_closed，
// 不把请求里的覆盖窗口冒充成生效值。
func (s *Service) closedPreview(ctx context.Context, in Input) (Preview, error) {
	loc := in.Location
	dayDate, err := time.ParseInLocation("2006-01-02", in.Day, loc)
	if err != nil {
		return Preview{}, validation("day must be YYYY-MM-DD")
	}
	in.Refresh = false
	res, err := s.resolveWindow(ctx, in, dayDate, loc, policyCached)
	if err != nil {
		return Preview{}, err
	}
	eff, _ := corewindow.Window{Start: res.effective.Start, End: res.effective.End}.
		Effective(in.EdgeFront, in.EdgeBack)
	if err := corewindow.Validate(eff); err != nil {
		return Preview{}, validation("window has no positive span: " + err.Error())
	}
	return Preview{
		Day:         in.Day,
		Source:      contract.WindowWeekendClosed,
		WindowStart: eff.Start,
		WindowEnd:   eff.End,
		Version:     res.version(),
		Note:        WeekendGateNote,
	}, nil
}

// WeekendGateNote 是周末门关闭时的回执文案（入口与用例共用）。
const WeekendGateNote = "weekend gate closed: no plan rows built for this day"

// isPausedError 报告发现错误是否为急停（宿主自产）。
func isPausedError(err error) bool {
	var paused *coreerrs.PausedError
	return errors.As(err, &paused)
}

// resolveWindow 按覆盖 > 平台 > 缓存 > 回退解析当日窗口。
// 平台发现失败不算错误（来源如实标注）；缓存读取失败**只有**
// errs.ErrNotFound 才算无缓存，其他错误上抛。
// 人工覆盖存在且合法时优先：覆盖是运维对当日窗口的明确决定。
// 何时问平台：policyLive 且无合法覆盖；policyCached 且 Refresh 为真。
// policyCached 的刷新先于覆盖判定：POST refresh 端点即使存在覆盖
// 也完成一次发现；存在覆盖时调用方不改写缓存行。
func (s *Service) resolveWindow(ctx context.Context, in Input, day time.Time, loc *time.Location, policy windowPolicy) (windowResolution, error) {
	var res windowResolution
	cached, cacheErr := s.deps.Windows.GetWindow(ctx, in.SchoolTaskID, in.Day)
	if cacheErr != nil && !isNotFound(cacheErr) {
		return res, cacheErr
	}
	res.cached = cached
	res.cacheOK = cacheErr == nil &&
		corewindow.Validate(corewindow.Window{Start: cached.Start, End: cached.End}) == nil
	// Override 用例在 Input 里注入待写覆盖：预览按它算，不读库内旧覆盖。
	// 其余路径仍读库；读失败除「没有覆盖」外一律上抛。
	var override coreschedule.WindowOverride
	if in.override != nil {
		override = *in.override
		res.overrideOK = corewindow.Validate(
			corewindow.Window{Start: override.Start, End: override.End}) == nil
	} else {
		var ovErr error
		override, ovErr = s.deps.Windows.GetOverride(ctx, in.SchoolTaskID, in.Day)
		if ovErr != nil && !isNotFound(ovErr) {
			return res, ovErr
		}
		res.overrideOK = ovErr == nil &&
			corewindow.Validate(corewindow.Window{Start: override.Start, End: override.End}) == nil
	}

	discover := false
	if policy == policyCached {
		// GET 路径不得有平台副作用（F5）：只有显式 Refresh 才问平台。
		// 无缓存时走回退窗口，不在读路径上自动发现。
		discover = in.Refresh
	} else {
		discover = !res.overrideOK
	}
	if discover {
		platform, discoverErr := s.deps.Discover.DiscoverWindow(ctx, in.SchoolTaskID)
		if discoverErr == nil {
			if verr := corewindow.Validate(corewindow.Window{Start: platform.Start, End: platform.End}); verr == nil {
				res.fresh = coreschedule.WindowRecord{
					SchoolTaskID: in.SchoolTaskID, Day: in.Day,
					Start: platform.Start, End: platform.End,
					Source: string(contract.WindowPlatform),
				}
				res.freshOK = true
			} else {
				s.logWindowFailure(ctx, in, "", mask.MaskText(verr.Error()))
			}
		} else {
			// 显式手动面（HTTP）遇急停原样上抛：入口回 503。
			// 日切/自动兜底（Explicit=false）继续记日志并回退，
			// 避免一次暂停让整日构建失败。
			if in.Explicit && isPausedError(discoverErr) {
				return res, discoverErr
			}
			outcome, reason := windowFailure(discoverErr)
			s.logWindowFailure(ctx, in, outcome, reason)
		}
	}

	switch {
	case res.overrideOK:
		res.effective = coreschedule.WindowRecord{
			SchoolTaskID: in.SchoolTaskID, Day: in.Day,
			Start: override.Start, End: override.End,
			Source: string(contract.WindowOverride),
		}
	case res.freshOK:
		res.effective = res.fresh
	case res.cacheOK:
		res.effective = res.cached
	default:
		startMin, endMin, err := s.defaultWindow(ctx)
		if err != nil {
			return res, err
		}
		res.effective = coreschedule.WindowRecord{
			SchoolTaskID: in.SchoolTaskID, Day: in.Day,
			Start:  fallbackAt(day, loc, startMin),
			End:    fallbackAt(day, loc, endMin),
			Source: string(contract.WindowFallback),
		}
	}
	return res, nil
}

// logWindowFailure 记录一次平台窗口发现失败。
// 发现失败只回退、不报错；不记日志就没有任何痕迹（OCR M1）。
// 级别取 app.OutcomeLogLevel：已签到这类正常结论 Info，其余 Warn。
// 没有结论词的失败（窗口非法、传输错误）一律 Warn：它们都需要人看。
// reason 先过 mask.MaskText：日志与审计共用同一套掩码口径。
func (s *Service) logWindowFailure(ctx context.Context, in Input, outcome, reason string) {
	level := slog.LevelWarn
	if outcome != "" {
		level = appcore.OutcomeLogLevel(contract.Outcome(outcome))
	}
	s.log.Log(ctx, level, "window discovery failed",
		logfield.KeySchoolTaskID, in.SchoolTaskID,
		logfield.KeyDay, in.Day,
		logfield.KeyOutcome, outcome,
		logfield.KeyReason, mask.MaskText(reason),
	)
}

// windowFailure 把发现失败拆成结论词与可进日志的原因。
// OutcomeError 的 Message 由提供方给出且已掩码，可直接回放；
// 其余错误只给分类词：原文带完整 URL，查询串里有会话标识。
func windowFailure(err error) (string, string) {
	var outcomeErr *contract.OutcomeError
	if errors.As(err, &outcomeErr) {
		return string(outcomeErr.Outcome), mask.MaskText(outcomeErr.Message)
	}
	return "", mask.SafeErrorText(err)
}

func fallbackAt(day time.Time, loc *time.Location, minuteOfDay int) time.Time {
	return time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, loc).
		Add(time.Duration(minuteOfDay) * time.Minute)
}

// defaultWindow 解析全局默认签到窗口对（批 3b）。
// 未接写回层（Defaults 为 nil）时直接用 core 常量对：常量仍单源在
// core/schedule，本层不复制第二份。解析端（app/settings.ResolveSignWindow）
// 负责「DB 行>常量、半对整对回退」；存储故障原样上抛——
// 故障不是配置状态，错窗口比无窗口更糟。
func (s *Service) defaultWindow(ctx context.Context) (int, int, error) {
	if s.deps.Defaults == nil {
		return coreschedule.DefaultSignWindowStartMinute, coreschedule.DefaultSignWindowEndMinute, nil
	}
	return s.deps.Defaults(ctx)
}

// buildRows 是 Preview 与 Build 的唯一构建函数。
func (s *Service) buildRows(ctx context.Context, in Input, eff corewindow.Window, raw coreschedule.WindowRecord) (Preview, error) {
	accounts, err := s.deps.Accounts.ActiveAccounts(ctx, in.SchoolID)
	if err != nil {
		return Preview{}, err
	}
	egresses, err := s.egressCount(ctx)
	if err != nil {
		return Preview{}, err
	}
	// 出口是独立 GCRA 桶：已绑定且启用的出口（可用出口）合计吞吐是
	// N×每出口速率。容量、缺口、建议与容量截断都用合计值；
	// 单出口时与 in.Rate 逐位相同。
	rate := in.Rate * float64(egresses)
	// 每 5 分钟片的槽数同样按合计吞吐重算：否则容量放行了需求，
	// 铺点仍按单出口的片容量截断，多出的账号会在窗口尾堆叠。
	if egresses > 1 {
		slots := corecapacity.Capacity(coreplan.SlotSpan, in.Workers, in.Avg, rate, 1.0)
		if slots < 1 {
			slots = 1
		}
		in.SlotsPerSlice = slots
	}
	span := eff.End.Sub(eff.Start)
	slices := int(span / coreplan.SlotSpan)
	if slices < 1 {
		slices = 1
	}
	offsets, err := s.placeRows(ctx, in, accounts, span, slices)
	if err != nil {
		return Preview{}, err
	}
	hist := make(map[int]int, slices)
	rows := make([]Row, len(accounts))
	for i, acct := range accounts {
		off := offsets[i]
		rows[i] = Row{AccountID: acct.ID, RunAt: eff.Start.Add(off)}
		hist[coreplan.SlotOf(off)]++
	}
	demand := len(accounts)
	capacity := corecapacity.Capacity(span, in.Workers, in.Avg, rate, in.Util)
	shortfall := corecapacity.Shortfall(demand, capacity)
	// 要抬哪一侧、给不给数字，全由 core 判定；入口不重写需求校验。
	advice := corecapacity.Advise(span, in.Workers, in.Avg, rate, in.Util, demand)
	return Preview{
		Day:              in.Day,
		Source:           contract.WindowSource(raw.Source),
		WindowStart:      eff.Start,
		WindowEnd:        eff.End,
		Version:          0,
		Capacity:         capacity,
		Demand:           demand,
		Shortfall:        shortfall,
		Binding:          advice.Binding,
		SuggestedWorkers: advice.SuggestedWorkers,
		Histogram:        hist,
		Rows:             rows,
	}, nil
}

// egressCount 返回本进程可用的逻辑出口数（≥1）。
// 未接端口或库里没有可用出口行（已绑定且启用）时按 1：执行面的 Assign
// 会在无出口时报容量错、任务全部等待，计划面不应先于它改变容量口径。
// 计数失败上抛：低估容量会把本可执行的行截成 capacity_released。
func (s *Service) egressCount(ctx context.Context) (int, error) {
	if s.deps.EgressCount == nil {
		return 1, nil
	}
	n, err := s.deps.EgressCount(ctx)
	if err != nil {
		return 0, fmt.Errorf("schedule: count usable egresses: %w", err)
	}
	if n < 1 {
		return 1, nil
	}
	return n, nil
}

// placeRows 先满足用户自选偏移，再把其余账号铺进剩余槽位。
// 没有偏好时，逐行落点与 core/plan.SpreadWithin 完全相同：
// 顺序模式线性填片，分层模式轮转填片。
// 3c：只有显式 SignDistUniform 走分层；零值与未知值一律按 front
// （缺省档，失败方向与「缺行=默认档」一致）。
func (s *Service) placeRows(ctx context.Context, in Input, accounts []AccountRef, span time.Duration, slices int) ([]time.Duration, error) {
	used := make([]int, slices)
	offsets := make([]time.Duration, len(accounts))
	assigned := make([]bool, len(accounts))
	if in.UsePrefs && s.deps.Prefs != nil && len(accounts) > 0 {
		if err := s.placePrefs(ctx, in, accounts, span, used, offsets, assigned); err != nil {
			return nil, err
		}
	}
	cursor := &slotCursor{used: used, cap: in.SlotsPerSlice, slices: slices,
		front: in.SignDist != SignDistUniform}
	for i := range accounts {
		if assigned[i] {
			continue
		}
		k, ok := cursor.next()
		if !ok {
			// 槽位不够：溢出压到最后一层片。片内槽号取模，
			// 与 core/plan.SpreadWithin 的夹取口径一致，行不越窗。
			k = slices - 1
			offsets[i] = sliceOffset(k, used[k]%in.SlotsPerSlice, in.SlotsPerSlice, span)
			used[k]++
			continue
		}
		offsets[i] = sliceOffset(k, used[k]%in.SlotsPerSlice, in.SlotsPerSlice, span)
		used[k]++
	}
	return offsets, nil
}

// placePrefs 按用户自选占片。偏好片满时就近顺延（同距离优先更早）。
// 偏移超出当日片数时不参与：计划不得越窗。
func (s *Service) placePrefs(ctx context.Context, in Input, accounts []AccountRef, span time.Duration, used []int, offsets []time.Duration, assigned []bool) error {
	prefs, err := s.prefsFor(ctx, accounts)
	if err != nil {
		return err
	}
	if len(prefs) == 0 {
		return nil
	}
	slices := len(used)
	for i, acct := range accounts {
		off, ok := prefs[acct.OwnerUserID]
		if !ok || off < 0 {
			continue
		}
		desired := int(time.Duration(off) * time.Minute / coreplan.SlotSpan)
		if desired >= slices {
			continue
		}
		k := coreplan.NearestFree(nil, desired, in.SlotsPerSlice, slices, func(k int) int {
			if k < 0 || k >= slices {
				return in.SlotsPerSlice
			}
			return used[k]
		})
		if k < 0 {
			continue
		}
		offsets[i] = sliceOffset(k, used[k]%in.SlotsPerSlice, in.SlotsPerSlice, span)
		used[k]++
		assigned[i] = true
	}
	return nil
}

// prefsFor 取账号所有者的自选偏移。同一所有者只查一次。
func (s *Service) prefsFor(ctx context.Context, accounts []AccountRef) (map[string]int, error) {
	seen := make(map[string]bool, len(accounts))
	ids := make([]string, 0, len(accounts))
	for _, acct := range accounts {
		id := acct.OwnerUserID
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	return s.deps.Prefs.Offsets(ctx, ids)
}

// slotCursor 在剩余槽位里按模式取下一片。
// front 从 0 号片顺序找空位；uniform 从上次片号轮转，
// 空片阵下产出 0,1,…,n-1,0,1,… 的片序（与 SpreadWithin 相同）。
type slotCursor struct {
	used   []int
	cap    int
	slices int
	front  bool
	cursor int
}

func (c *slotCursor) next() (int, bool) {
	if c.cap < 1 || c.slices < 1 {
		return 0, false
	}
	if c.front {
		for k := 0; k < c.slices; k++ {
			if c.used[k] < c.cap {
				return k, true
			}
		}
		return 0, false
	}
	for n := 0; n < c.slices; n++ {
		k := (c.cursor + n) % c.slices
		if c.used[k] < c.cap {
			c.cursor = (k + 1) % c.slices
			return k, true
		}
	}
	return 0, false
}

// sliceOffset 把片号与片内槽号换算成相对窗口起点的偏移。
// 片内按槽号等分片跨度；越界由 clampOffset 收到窗口内。
func sliceOffset(k, slot, slots int, span time.Duration) time.Duration {
	if slots < 1 {
		slots = 1
	}
	off := time.Duration(k)*coreplan.SlotSpan +
		time.Duration(slot)*coreplan.SlotSpan/time.Duration(slots)
	return clampOffset(off, span)
}

// clampOffset 把片内偏移夹进 [0, span)：留 1ns 余量保证"恒小于终点"。
// 亚毫秒窗口也成立；span ≤ 0 已由上游 Validate 拒绝。
func clampOffset(off, span time.Duration) time.Duration {
	if off < 0 {
		return 0
	}
	if off >= span {
		if span > time.Nanosecond {
			return span - time.Nanosecond
		}
		return 0
	}
	return off
}

// planRows 把预览行转为落库形状；转换只此一处。
func planRows(in Input, rows []Row) []coreschedule.PlanRow {
	out := make([]coreschedule.PlanRow, len(rows))
	for i, r := range rows {
		out[i] = coreschedule.PlanRow{
			AccountID:    r.AccountID,
			SchoolTaskID: in.SchoolTaskID,
			Day:          in.Day,
			RunAt:        r.RunAt,
		}
	}
	return out
}

func validateInput(in Input) error {
	if in.SchoolID == "" || in.SchoolTaskID == "" || in.Day == "" {
		return validation("school, task and day are required")
	}
	if in.Location == nil {
		return validation("location is required")
	}
	if in.Workers < 1 {
		return validation("workers must be at least 1")
	}
	if in.Avg <= 0 {
		return validation("avg must be positive")
	}
	if in.Rate <= 0 {
		return validation("rate must be positive")
	}
	if in.Util <= 0 {
		return validation("util must be positive")
	}
	if in.SlotsPerSlice < 1 {
		return validation("slots per slice must be at least 1")
	}
	return nil
}

func validation(message string) error {
	return coreerrs.New(coreerrs.CodeValidation, message)
}
