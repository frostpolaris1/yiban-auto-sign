// 本文件实现审计只读列表用例（2ws A）。
//
// 功能：按 action/actor/actor_user_id/target/from/to 筛选审计行，
// 游标分页，出口脱敏。
// 归属：app 层用例；端口 Lister 由 adapters/pg 实现。
// 口径：actor 过滤值先按写入口径掩码再匹配；actor_user_id 是 UUID 精确
// 过滤到人；target 精确匹配目标 id；detail 出口过 mask.MaskText；不校验链。
// 导出用例（export.go）复用同一 List 口径，过滤与脱敏只有一套。
// total 是同过滤条件下忽略游标的总行数，供响应信封使用。
// 可见面（core/scope）：master 看全部；admin 只看绑定院校的行，school_id
// IS NULL 的行对 admin 不可见；admin 空绑定必须是空页，不得退化成全量。
// user 不是合法可见面：入口层已 403，本层再拒一次作为纵深防御。

package audit

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/app"
	coreaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/audit"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/errs"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/mask"
	corescope "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/scope"
)

// LogRow 是一行审计记录（core/audit 的只读视图）。
type LogRow = coreaudit.LogRow

// LogQuery 是交给仓储的已定型条件。Actor 已掩码。
type LogQuery = coreaudit.LogQuery

// ListFilter 是列表筛选条件。Actor 是客户端原值，服务层负责掩码。
// Target 是精确匹配的目标 id。From 与 To 是闭区间时间界。
// Scope 是可见面，由入口层从会话解析后传入。
type ListFilter struct {
	Action string
	Actor  string
	// ActorUserID 是精确 actor id 过滤（小写 UUID），空表示不限。
	// 非空时必须是 UUID 形状，否则 400。
	ActorUserID string
	Target      string
	From        *time.Time
	To          *time.Time
	Cursor      string
	Limit       int
	Scope       corescope.Scope
	// SkipTotal 供导出等内部分页复用：翻页不需要全量计数，
	// 置位后 List 不调 CountLogs，Total 恒为 0。
	SkipTotal bool
}

// LogPage 是一页审计记录。
// Total 是同过滤条件下忽略游标的总行数。
type LogPage struct {
	Items      []LogRow
	Total      int64
	NextCursor string
}

// Lister 是审计列表读取端口。
// 实现按 (ts DESC, id DESC) 排序，键集分页，返回末页游标（末页为空串）。
// from/to 闭区间，nil 表示不设该侧界。CountLogs 用同一过滤条件数总行数，
// 忽略游标与 limit。
type Lister interface {
	ListLogs(ctx context.Context, query LogQuery) ([]LogRow, string, error)
	CountLogs(ctx context.Context, query LogQuery) (int64, error)
}

// Reader 是审计只读列表用例。
type Reader struct {
	lister Lister
}

// NewReader 构造读取器。缺端口即失败。
func NewReader(lister Lister) (*Reader, error) {
	if lister == nil {
		return nil, errors.New("audit: nil log lister")
	}
	return &Reader{lister: lister}, nil
}

// List 返回一页审计记录。
// action 只做长度上界；未知动作返回空页，不报错。
// actor 按写入口径掩码，故完整邮箱匹配其存储的掩码标签。
func (r *Reader) List(ctx context.Context, filter ListFilter) (LogPage, error) {
	if err := app.RequireScope(filter.Scope); err != nil {
		return LogPage{}, err
	}
	// 审计列表只对 master/admin 有定义；user scope 在仓储层会拼错列，
	// 因此在这里显式拒绝，且不得触达 lister。
	if filter.Scope.Kind() == corescope.KindUser {
		return LogPage{}, errs.New(errs.CodeForbidden, "audit logs are scoped to master and admin")
	}
	limit, err := app.NormalizeLimit(filter.Limit)
	if err != nil {
		return LogPage{}, err
	}
	action := strings.TrimSpace(filter.Action)
	if len(action) > 128 {
		return LogPage{}, errs.New(errs.CodeValidation, "action is too long")
	}
	// actor_user_id 形状复用 core 的 detail uuid 口径：单一事实源。
	actorUserID := strings.ToLower(strings.TrimSpace(filter.ActorUserID))
	if actorUserID != "" && !coreaudit.DetailStringOK("actor_user_id", actorUserID) {
		return LogPage{}, errs.New(errs.CodeValidation, "actor_user_id is not a uuid")
	}
	rawActor := strings.TrimSpace(filter.Actor)
	if len(rawActor) > 254 {
		return LogPage{}, errs.New(errs.CodeValidation, "actor is too long")
	}
	target := strings.TrimSpace(filter.Target)
	if len(target) > 128 {
		return LogPage{}, errs.New(errs.CodeValidation, "target is too long")
	}
	if filter.From != nil && filter.To != nil && filter.To.Before(*filter.From) {
		return LogPage{}, errs.New(errs.CodeValidation, "to must not be before from")
	}
	query := LogQuery{
		Action:      action,
		Actor:       FilterLabel(rawActor),
		ActorUserID: actorUserID,
		Target:      target,
		From:        filter.From,
		To:          filter.To,
		Cursor:      filter.Cursor,
		Limit:       limit,
		Scope:       filter.Scope,
	}
	items, next, err := r.lister.ListLogs(ctx, query)
	if err != nil {
		return LogPage{}, err
	}
	// 总行数忽略游标：同一过滤条件下的全量计数，供响应信封的 total。
	// SkipTotal 的内部分页调用方（导出）不需要它，省掉每页一次全表 COUNT。
	var total int64
	if !filter.SkipTotal {
		query.Cursor = ""
		total, err = r.lister.CountLogs(ctx, query)
		if err != nil {
			return LogPage{}, err
		}
	}
	// detail 在用例出口统一过掩码：写入时的白名单已挡 PII，
	// 这里防的是历史行与未来动作的漏网。
	for i := range items {
		items[i].Detail = mask.MaskText(items[i].Detail)
	}
	return LogPage{Items: items, Total: total, NextCursor: next}, nil
}
