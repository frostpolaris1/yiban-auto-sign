// 本文件实现审计导出用例（master 取证）。
//
// # 功能
// 按与列表完全相同的过滤条件收集审计行，序列化为 NDJSON（一行一个 JSON
// 对象），并在同一请求内追加一条 audit.export 审计行。
//
// # 归属
// app 层用例。读取复用 Reader.List：过滤、actor 掩码口径与出口脱敏
// 只有一套，导出口径不可能与列表漂移。追加走 Appender+TxManager 端口，
// 本包不写 SQL、不碰链编码。
//
// # 口径
// 顺序是**先收满、先落审计、再返回正文**：行先在内存里拼完，
// audit.export 以短事务追加；追加失败则整个导出失败，不存在
// "成功的导出没进链"。链锁只在最后一条 INSERT 上短暂持有。
// 行数上限 ExportCap；达到上限即截断，Truncated 显式回报，
// 入口层翻译为 X-Export-Truncated 响应头——截断永不静默。
// 审计 detail 只记过滤条件与行数（键白名单见 core/audit），
// 导出的行内容本身不再入链；生效过滤词原样记录、不改写大小写，
// 形状不符的过滤词退化为 "unmatched" 占位词，
// 保证用户输入不会让审计写入失败。
// 翻页走 SkipTotal：行数由收集结果直接得出，
// 每页一次全表 COUNT 在万行导出下是纯粹的浪费。

package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/app"
	coreaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/audit"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/errs"
	corescope "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/scope"
)

// ExportCap 是单次导出的行数上限。与任务 CSV 导出同量级：
// 上限存在的理由是响应体积与内存，不是隐藏数据——达到上限必须可见。
const ExportCap = 10000

// exportPageSize 取列表契约的页大小上界，减少往返次数。
const exportPageSize = 200

// ExportResult 是一次导出的产物。
// Body 是 NDJSON：每行一个形如 {"id","at","action","actor","target","detail"}
// 的 JSON 对象；detail 保持列表出口的掩码文本，按字符串转义嵌入，
// 掩码改写不会破坏行形状。Truncated 表示 ExportCap 截断了结果。
type ExportResult struct {
	Body      []byte
	Rows      int64
	Truncated bool
}

// Appender 是审计追加端口（链写入由 adapters/pg 在同事务内完成）。
type Appender interface {
	Append(ctx context.Context, in Entry) (Row, error)
}

// Exporter 是审计导出用例。
type Exporter struct {
	reader *Reader
	audits Appender
	tx     app.TxManager
	clk    clock.Clock
}

// NewExporter 构造导出器。四个依赖全部必填，缺一即构造失败。
func NewExporter(reader *Reader, audits Appender, tx app.TxManager, clk clock.Clock) (*Exporter, error) {
	if reader == nil {
		return nil, errors.New("audit: nil log reader")
	}
	if audits == nil {
		return nil, errors.New("audit: nil audit appender")
	}
	if tx == nil {
		return nil, errors.New("audit: nil tx manager")
	}
	if clk == nil {
		return nil, errors.New("audit: nil clock")
	}
	return &Exporter{reader: reader, audits: audits, tx: tx, clk: clk}, nil
}

// Export 收集过滤命中的行并落一条 audit.export。
// actor 是执行导出的主体：Label 为空即失败——没有主体的导出不可审计，
// 而"导出必须可审计"正是本用例存在的理由。
// Scope 必须是 master：导出是全量视角的取证动作，admin 的绑定可见面
// 不配拥有导出端点；入口层已把门，这里是纵深防御。
func (e *Exporter) Export(ctx context.Context, filter ListFilter, actor Actor) (ExportResult, error) {
	if strings.TrimSpace(actor.Label) == "" {
		return ExportResult{}, errs.New(errs.CodeInternal, "export actor label is required")
	}
	if filter.Scope.Kind() != corescope.KindMaster {
		return ExportResult{}, errs.New(errs.CodeForbidden, "audit export requires master scope")
	}
	var (
		buf       bytes.Buffer
		enc       = json.NewEncoder(&buf)
		rows      int64
		truncated bool
		cursor    string
	)
	// detail 的过滤词预筛放在收集之前：形状不符只降级为占位词，
	// 而非法 actor_user_id 直接 400，避免做完整轮读取才失败。
	actorUserID := strings.ToLower(strings.TrimSpace(filter.ActorUserID))
	if actorUserID != "" && !coreaudit.DetailStringOK("actor_user_id", actorUserID) {
		return ExportResult{}, errs.New(errs.CodeValidation, "actor_user_id is not a uuid")
	}
	// enc 关闭 HTML 转义：掩码文本原样落行，JSON 合法性不受影响。
	enc.SetEscapeHTML(false)
	for {
		page, err := e.reader.List(ctx, ListFilter{
			Action:      filter.Action,
			Actor:       filter.Actor,
			ActorUserID: filter.ActorUserID,
			Target:      filter.Target,
			From:        filter.From,
			To:          filter.To,
			Cursor:      cursor,
			Limit:       exportPageSize,
			Scope:       filter.Scope,
			SkipTotal:   true,
		})
		if err != nil {
			return ExportResult{}, err
		}
		for _, row := range page.Items {
			if rows >= ExportCap {
				truncated = true
				break
			}
			line := exportLine{
				ID:     row.ID,
				At:     row.TS.UTC().Format(time.RFC3339Nano),
				Action: row.Action,
				Actor:  row.ActorLabel,
				Target: row.Target,
				Detail: row.Detail,
			}
			if err := enc.Encode(line); err != nil {
				return ExportResult{}, errs.New(errs.CodeInternal, "encode export row")
			}
			rows++
		}
		if truncated {
			break
		}
		// 封顶页读完即停：还有下一页才算截断，恰好读满不算。
		if rows >= ExportCap {
			truncated = page.NextCursor != ""
			break
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	detail := exportDetail(filter, actorUserID, rows)
	if err := e.tx.InTx(ctx, func(ctx context.Context) error {
		_, err := e.audits.Append(ctx, coreaudit.Entry{
			TS:          e.clk.Now(),
			ActorUserID: actor.UserID,
			ActorRole:   actor.Role,
			ActorLabel:  actor.Label,
			Action:      coreaudit.ActionAuditExport,
			TargetType:  "audit",
			TargetID:    "export",
			Detail:      detail,
		})
		return err
	}); err != nil {
		return ExportResult{}, err
	}
	return ExportResult{Body: buf.Bytes(), Rows: rows, Truncated: truncated}, nil
}

// exportLine 是 NDJSON 的一行。字段与 AuditLogItem 同名同义。
type exportLine struct {
	ID     int64  `json:"id"`
	At     string `json:"at"`
	Action string `json:"action"`
	Actor  string `json:"actor"`
	Target string `json:"target"`
	Detail string `json:"detail"`
}

// filterPlaceholder 是过滤词形状不符时入库的占位词。
// 它报告"有该过滤、值不可安全记录"，不伪造过滤不存在。
const filterPlaceholder = "unmatched"

// exportDetail 组装 audit.export 的 detail：只含过滤条件与导出行数。
// 记录的是生效过滤词：action/target 与查询侧同为去首尾空白的精确值，
// 绝不改写大小写（改写会让审计描述一条没发生过的查询）；
// actor 与查询侧同为掩码口径。按 core 的键形状预筛（单一口径），
// 形状容不下的原值退化为占位词；时间界先 UTC 归一再格式化。
func exportDetail(filter ListFilter, actorUserID string, rows int64) map[string]any {
	detail := map[string]any{"count": rows}
	set := func(key, raw string) {
		value := strings.TrimSpace(raw)
		if value == "" {
			return
		}
		if key == "actor_filter" {
			// actor 过滤按列表同款掩码口径记录：与真正生效的 WHERE 一致。
			value = FilterLabel(raw)
		}
		if !coreaudit.DetailStringOK(key, value) {
			value = filterPlaceholder
		}
		detail[key] = value
	}
	set("action_filter", filter.Action)
	set("actor_filter", filter.Actor)
	set("target_filter", filter.Target)
	if actorUserID != "" {
		detail["actor_user_id"] = actorUserID
	}
	if filter.From != nil {
		detail["from_ts"] = filter.From.UTC().Format(time.RFC3339)
	}
	if filter.To != nil {
		detail["to_ts"] = filter.To.UTC().Format(time.RFC3339)
	}
	return detail
}
