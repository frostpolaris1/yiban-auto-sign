// Package account 实现账号用例。
//
// # 功能
// 建、查、改、审核、暂停、软删、恢复、设备刷新、列表。
// 本包**不**实现 SQL、**不**做 HTTP 编码、**不**签发会话。
//
// # 归属
// app 层用例。端口见 repo.go，实现见 adapters/pg。
// 入口层从 entry/http/account 调用本包。
//
// # 复用
// Service、Deps、Page、ListFilter、CreateInput、UpdateInput；
// Cipher、CredentialPayload；状态常量与 Record 来自 repo.go。
//
// # 口径
// 每次调用的第一个参数是作用域，漏传即编译失败。
// 跨校读取一律 404；动作无权 403；非法状态迁移 409。
// 写动作与审计行同事务；审计追加是事务最后一条语句。
// 明文手机号与口令只经 SigningCredential 交给签到链；
// 本层不记录、不回显，入口层负责掩码。
package account

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/app"
	appaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/audit"
	coreaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/audit"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/errs"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/mask"
	corenotify "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/notify"
	coreschool "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/school"
	corescope "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/scope"
	coreuser "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/user"
)

// phonePattern 与 ck_accounts_phone_shape 同形。
var phonePattern = regexp.MustCompile(`^1[0-9]{10}$`)

// maxPasswordBytes 限制明文口令长度，避免超长负载撞密文列上限。
const maxPasswordBytes = 1024

// maxQueryChars 限制列表搜索串长度。
// 完整邮箱最长 254 字符，搜索必须能装下一个完整地址。
const maxQueryChars = 254

// maxCredentialFieldChars 与契约的 maxLength: 64 同值。
// 设备码与机型会进入凭据密文；不设上界时只受 1 MiB 体上界约束。
const maxCredentialFieldChars = 64

// maxNameChars 与契约的 maxLength: 50 及 ck_accounts_name_length 同值。
const maxNameChars = 50

// SchoolReader 读院校行。只用到按 id 取一条。
type SchoolReader interface {
	Get(ctx context.Context, id string) (coreschool.Record, error)
}

// OwnerReader 按 id 读属主用户行，供建号的活跃校验（8v8⑦）。
// 实现是 pg.UserRepo；GetByID 只回未删行，
// 软删与不存在的 owner 在这里同样落到 not_found。
// 返回类型留在 core/user：适配器无须导入本包（boundary.adapters）。
type OwnerReader interface {
	GetByID(ctx context.Context, id string) (coreuser.Record, error)
}

// ReviewAlerts 是待审核通知的投递端口（实现为 app/notify.Dispatcher）。
// 为 nil 时不投递，现行为不变；失败或 panic 只记日志，不改业务返回。
// 事件类型来自 core/notify：适配器因此无须导入 app 层。
type ReviewAlerts interface {
	Dispatch(ctx context.Context, event corenotify.Event) error
}

// Deps 是账号用例的依赖。
// Cipher 可为 nil；此时任何写入口令/设备码的请求都失败（fail-closed）。
// ReviewAlerts 可为 nil：缺端口就不投递待审核通知。
// Logger 可为 nil：用 slog.Default。
type Deps struct {
	Accounts Repo
	Schools  SchoolReader
	Audit    appaudit.Repo
	Tx       app.TxManager
	Clock    clock.Clock
	Cipher   *Cipher
	// Owner 校验 master/admin 指定的属主是活跃用户（8v8⑦）。
	Owner OwnerReader
	// Device 从平台读回设备登记状态；实现见 assembly（8v8⑧）。
	Device DeviceReader
	// Quota 提供全站活跃账号上限；0=不限。必填：缺失即构造失败，
	// 不得静默读成不限。每请求解析一次，设置页写回后下一次建号即生效。
	Quota app.QuotaLimits
	// ReviewAlerts 是待审核通知端口。
	ReviewAlerts ReviewAlerts
	// Settings 读全局自动审批开关；nil 表示不自动核验。
	Settings AutoApproveSettings
	// Identity 做 detect 与自动核验的平台认证；nil 时 detect 失败关闭。
	Identity IdentityVerifier
	// SchoolProjection 把平台院校投影到本地学校；nil 时 detect 失败关闭。
	SchoolProjection PlatformSchoolProjector
	Logger           *slog.Logger
}

// Service 是账号用例服务。
type Service struct {
	deps Deps
	log  *slog.Logger
	// baseCtx 管辖有界后台核验：Shutdown 取消它并等待在飞任务。
	baseCtx context.Context
	cancel  context.CancelFunc
	bg      sync.WaitGroup
}

// Page 是一页账号。
type Page struct {
	Items      []Record
	NextCursor string
}

// ListFilter 是列表的可选过滤条件。
// 空串表示不过滤；它们与作用域是**与**关系。
// IncludeDeleted 置真时软删行也入选；缺省假，行为不变。
type ListFilter struct {
	SchoolID       string
	Status         Status
	Query          string
	IncludeDeleted bool
}

// CreateInput 是建账号的输入。口令必填，备注名可选。
// ConfirmDefaults 是客户端声明「detect 返回的默认值全部未改」；
// 它不授权任何动作：开关开且声明为真时，服务端仍用存储凭据重登平台
// 复核院校绑定，复核失败留在 pending。
type CreateInput struct {
	SchoolID        string
	OwnerUserID     string
	Phone           string
	Name            string
	Password        string
	DeviceCode      string
	PhoneModel      string
	ConfirmDefaults bool
}

// UpdateInput 携带可选的列变更。nil 字段不改。
// SchoolID 只用于拒绝换校，P1 不支持迁移。
// ExpectedUpdatedAt 是客户端最近一次读到的 updated_at；nil 或零值不校验。
type UpdateInput struct {
	SchoolID          *string
	Phone             *string
	Name              *string
	Password          *string
	DeviceCode        *string
	PhoneModel        *string
	ExpectedUpdatedAt *time.Time
}

// SigningCredential 是签到链需要的明文凭据。
// 只在本进程内交给 provider；入口层不得记录或回显。
// CredentialVersion 是读到的凭据行版本：自动核验用它做激活前的
// 版本 CAS，防止用核验期间已被替换的旧凭据把账号推成 active。
type SigningCredential struct {
	SchoolID          string
	Phone             string
	Password          string
	DeviceCode        string
	PhoneModel        string
	CredentialVersion int32
}

// NewService 构造账号用例。缺依赖即失败。
func NewService(deps Deps) (*Service, error) {
	if deps.Accounts == nil {
		return nil, errors.New("account: nil account repo")
	}
	if deps.Schools == nil {
		return nil, errors.New("account: nil school reader")
	}
	if deps.Audit == nil {
		return nil, errors.New("account: nil audit repo")
	}
	if deps.Tx == nil {
		return nil, errors.New("account: nil transaction manager")
	}
	if deps.Clock == nil {
		return nil, errors.New("account: nil clock")
	}
	if deps.Quota == nil {
		return nil, errors.New("account: nil quota limits")
	}
	if deps.Owner == nil {
		return nil, errors.New("account: nil owner reader")
	}
	if deps.Device == nil {
		return nil, errors.New("account: nil device reader")
	}
	log := deps.Logger
	if log == nil {
		log = slog.Default()
	}
	baseCtx, cancel := context.WithCancel(context.Background())
	return &Service{deps: deps, log: log, baseCtx: baseCtx, cancel: cancel}, nil
}

// List 按作用域列账号。
// master 全量；admin 只见绑定校；user 只见自己的。
func (s *Service) List(ctx context.Context, scope corescope.Scope, filter ListFilter, cursor string, limit int) (Page, error) {
	if err := app.RequireScope(scope); err != nil {
		return Page{}, err
	}
	if filter.Status != "" && !filter.Status.Valid() {
		return Page{}, errs.New(errs.CodeValidation, "unknown account status")
	}
	if utf8.RuneCountInString(filter.Query) > maxQueryChars {
		return Page{}, errs.New(errs.CodeValidation, "q is too long")
	}
	limit, err := app.NormalizeLimit(limit)
	if err != nil {
		return Page{}, err
	}
	items, next, err := s.deps.Accounts.List(ctx, scope, filter.SchoolID, filter.Status, filter.Query, cursor, limit, filter.IncludeDeleted)
	if err != nil {
		return Page{}, err
	}
	if err := s.attachPhoneModels(ctx, scope, items); err != nil {
		return Page{}, err
	}
	return Page{Items: items, NextCursor: next}, nil
}

// FirstActiveForSchool 返回学校首个活跃账号。
//
// Deprecated: 窗口发现已改用 DiscoveryCandidatesForSchool 轮换多个候选；
// 本方法只剩测试在用，新调用方不要接回来，否则单个坏号会重新污染全校窗口。
//
// 内部复用 List：master 作用域、active 状态、按存储稳定序取第一条。
// 空列表返回 not_found；文案沿用发现调用方的既有日志口径。
func (s *Service) FirstActiveForSchool(ctx context.Context, schoolID string) (Record, error) {
	page, err := s.List(ctx, corescope.Master(), ListFilter{
		SchoolID: schoolID, Status: StatusActive,
	}, "", 1)
	if err != nil {
		return Record{}, err
	}
	if len(page.Items) == 0 {
		return Record{}, errs.New(errs.CodeNotFound, "no active account for window discovery")
	}
	return page.Items[0], nil
}

// DiscoveryCandidatesForSchool 返回某校窗口发现的多候选账号，最近验证者在前。
//
// 供组合根轮换用：一个坏号只让它自己那一轮失败，不把全校拖进连续失败。
// 排序与 limit 范围归仓储一处实现，用例层不再排一次。
// 空候选沿用 FirstActiveForSchool 的 not_found 文案：计划层据此回退缓存
// 或默认窗口，并与「无可用账号」区分于平台故障。
func (s *Service) DiscoveryCandidatesForSchool(ctx context.Context, schoolID string, limit int) ([]Record, error) {
	candidates, err := s.deps.Accounts.DiscoveryCandidatesForSchool(ctx, schoolID, limit)
	if err != nil {
		return nil, err
	}
	if len(candidates) == 0 {
		return nil, errs.New(errs.CodeNotFound, "no active account for window discovery")
	}
	return candidates, nil
}

// Get 在作用域内读一个账号。跨校或已软删返回 404。
func (s *Service) Get(ctx context.Context, scope corescope.Scope, id string) (Record, error) {
	if err := app.RequireScope(scope); err != nil {
		return Record{}, err
	}
	record, err := s.deps.Accounts.Get(ctx, scope, id)
	if err != nil {
		return Record{}, err
	}
	s.attachPhoneModel(ctx, scope, &record)
	return record, nil
}

// attachPhoneModels 为一页账号批量填机型。
// 只读未软删行；凭据缺失或解密失败的行留空，列表仍成功。
// 批量读库本身失败才返回错误。
func (s *Service) attachPhoneModels(ctx context.Context, scope corescope.Scope, items []Record) error {
	if s.deps.Cipher == nil {
		return nil
	}
	ids := make([]string, 0, len(items))
	for _, item := range items {
		if item.DeletedAt == nil {
			ids = append(ids, item.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	credentials, err := s.deps.Accounts.Credentials(ctx, scope, ids)
	if err != nil {
		return err
	}
	for i := range items {
		credential, ok := credentials[items[i].ID]
		if !ok {
			continue
		}
		payload, err := s.deps.Cipher.Open(credential)
		if err != nil {
			continue
		}
		items[i].PhoneModel = payload.PhoneModel
	}
	return nil
}

// attachPhoneModel 为单个账号填机型。凭据缺失或不可读时留空，详情不失败。
func (s *Service) attachPhoneModel(ctx context.Context, scope corescope.Scope, record *Record) {
	if s.deps.Cipher == nil || record.DeletedAt != nil {
		return
	}
	credential, err := s.deps.Accounts.Credential(ctx, scope, record.ID)
	if err != nil {
		return
	}
	payload, err := s.deps.Cipher.Open(credential)
	if err != nil {
		return
	}
	record.PhoneModel = payload.PhoneModel
}

// Summary 汇总作用域内待处理的账号数：pending 与 rejected，均只数未软删行。
// master 统计全校；admin 只统计绑定校。**只有 master 与 admin 可以读**；
// user 一律 403。只读，不写审计。
func (s *Service) Summary(ctx context.Context, scope corescope.Scope) (StatusCounts, error) {
	if err := app.RequireScope(scope); err != nil {
		return StatusCounts{}, err
	}
	if scope.Kind() != corescope.KindMaster && scope.Kind() != corescope.KindAdmin {
		return StatusCounts{}, errs.New(errs.CodeForbidden, "role cannot read the account summary")
	}
	return s.deps.Accounts.StatusCounts(ctx, scope)
}

// SigningCredential 读取并解密一个账号的凭据。
// 作用域外与已软删返回 404；未配置 Cipher 即失败（fail-closed）。
// 明文只交给签到链，本层不记录、不回显。
func (s *Service) SigningCredential(ctx context.Context, scope corescope.Scope, id string) (SigningCredential, error) {
	if err := app.RequireScope(scope); err != nil {
		return SigningCredential{}, err
	}
	record, err := s.deps.Accounts.Get(ctx, scope, id)
	if err != nil {
		return SigningCredential{}, err
	}
	if s.deps.Cipher == nil {
		return SigningCredential{}, errors.New("account: credential cipher is not configured")
	}
	credential, err := s.deps.Accounts.Credential(ctx, scope, id)
	if err != nil {
		return SigningCredential{}, err
	}
	payload, err := s.deps.Cipher.Open(credential)
	if err != nil {
		return SigningCredential{}, err
	}
	return SigningCredential{
		SchoolID:          record.SchoolID,
		Phone:             record.Phone,
		Password:          payload.Password,
		DeviceCode:        payload.DeviceCode,
		PhoneModel:        payload.PhoneModel,
		CredentialVersion: credential.Version,
	}, nil
}

// Create 建账号。状态固定为 pending。
// 一人一号：属主名下已有 live 账号时报 conflict，对 user 自建与
// master/admin 代建同样生效。
// 账号行、凭据行与 account.create 审计同事务。
//
// 设备码是平台设备身份，user 不得自填，只能走 device-refresh；
// 机型是非凭据标签，user 可以设置。master 与 admin 不受此限。
func (s *Service) Create(ctx context.Context, scope corescope.Scope, in CreateInput, actor appaudit.Actor) (Record, error) {
	if err := app.RequireScope(scope); err != nil {
		return Record{}, err
	}
	if scope.Kind() == corescope.KindUser && in.DeviceCode != "" {
		return Record{}, errs.New(errs.CodeForbidden, "users cannot set the device code")
	}
	owner, err := s.resolveOwner(ctx, scope, actor, in.OwnerUserID)
	if err != nil {
		return Record{}, err
	}
	if err := s.requireSchool(ctx, scope, in.SchoolID); err != nil {
		return Record{}, err
	}
	if !phonePattern.MatchString(in.Phone) {
		return Record{}, errs.New(errs.CodeValidation, "phone must match ^1[0-9]{10}$")
	}
	name, err := normalizeName(in.Name)
	if err != nil {
		return Record{}, err
	}
	if err := validatePassword(in.Password); err != nil {
		return Record{}, err
	}
	if err := validateCredentialText("device_code", in.DeviceCode); err != nil {
		return Record{}, err
	}
	if err := validateCredentialText("phone_model", in.PhoneModel); err != nil {
		return Record{}, err
	}
	if s.deps.Cipher == nil {
		return Record{}, errs.New(errs.CodeInternal, "credential cipher is not configured")
	}
	// 配额在开事务前解析：读故障直接上抛，不当作不限。
	limit, err := s.deps.Quota.AccountLimit(ctx)
	if err != nil {
		return Record{}, err
	}

	var record Record
	err = s.deps.Tx.InTx(ctx, func(ctx context.Context) error {
		var err error
		record, err = s.deps.Accounts.Create(ctx, New{
			SchoolID:    in.SchoolID,
			OwnerUserID: owner,
			Phone:       in.Phone,
			Name:        name,
		}, limit)
		if err != nil {
			return err
		}
		credential, err := s.deps.Cipher.Seal(in.SchoolID, record.ID, CredentialPayload{
			DeviceCode: in.DeviceCode,
			Password:   in.Password,
			PhoneModel: in.PhoneModel,
		})
		if err != nil {
			return err
		}
		if err := s.deps.Accounts.InsertCredential(ctx, credential); err != nil {
			return err
		}
		_, err = s.deps.Audit.Append(ctx, coreaudit.Entry{
			TS:          s.deps.Clock.Now().UTC(),
			SchoolID:    record.SchoolID,
			ActorUserID: actor.UserID,
			ActorRole:   actor.Role,
			ActorLabel:  actor.Label,
			Action:      coreaudit.ActionAccountCreate,
			TargetType:  "account",
			TargetID:    record.ID,
			Detail:      map[string]any{"field": "status", "to": string(StatusPending)},
		})
		return err
	})
	if err != nil {
		return Record{}, err
	}
	// 事务已提交：待审核通知是补充事实，失败不影响建号结果。
	// P3-14：armed（声明默认值＋开关开＋端口齐）时 pending 通知不发，
	// 唯一一条由核验收尾（成功＝auto_approved，留 pending＝pending）；
	// 读开关失败按未 armed 处理——宁可早退多发一条 pending，不可吞掉通知。
	armed := false
	if in.ConfirmDefaults && s.deps.Settings != nil && s.deps.Identity != nil {
		if enabled, err := s.deps.Settings.AutoApproveEnabled(ctx); err == nil && enabled {
			armed = true
		}
	}
	if !armed {
		s.alertReviewPending(ctx, record)
	}
	// 只在客户端声明全部默认值时起一次有界后台核验；
	// 声明不是授权：核验仍用存储凭据重登平台并复核院校绑定。
	if in.ConfirmDefaults {
		s.startAutoApprove(record, armed)
	}
	// 新行的凭据刚写入；响应直接回入参，不必再解密一次。
	record.PhoneModel = in.PhoneModel
	return record, nil
}

// Update 改账号字段。换校返回 conflict。
//
// 状态副作用按优先级：
//   - 被拒账号改凭据（手机号、口令、设备码、机型）：回 pending 重新提交，
//     清空驳回理由与审核戳。审核只收 pending，这是被拒账号唯一的再入队路径。
//     只改备注名不算重提：备注不参与审核判定，被拒账号保持拒绝。
//   - 改绑手机号：非 pending 账号回 pending 重审，清空理由与审核戳。
//     手机号即登录凭据，审核结论绑定旧号；不改状态等于免审换号。
//   - 其余凭据变更：credential_error 恢复为 active。
//
// 判定在事务内、行锁下读取，避免漏掉引擎刚提交的状态。
// 账号行、凭据行与审计同事务；状态迁移时 account.resubmit 或
// account.credential_recovered 与 account.update 相邻追加。
//
// 设备码是平台设备身份，user 不得改，只能走 device-refresh；
// 机型是非凭据标签，user 可以改。master 与 admin 不受此限。
//
// ExpectedUpdatedAt 非空且非零时在行锁下比较：与当前行不一致即 conflict，
// 不写账号、凭据或任何审计。比较先于字段校验与重提判定，
// 故过期请求即使字段非法也先得到 409。
func (s *Service) Update(ctx context.Context, scope corescope.Scope, id string, in UpdateInput, actor appaudit.Actor) (Record, error) {
	if err := app.RequireScope(scope); err != nil {
		return Record{}, err
	}
	if scope.Kind() == corescope.KindUser && in.DeviceCode != nil {
		return Record{}, errs.New(errs.CodeForbidden, "users cannot set the device code")
	}
	current, err := s.deps.Accounts.Get(ctx, scope, id)
	if err != nil {
		return Record{}, err
	}
	if in.SchoolID != nil && *in.SchoolID != "" && *in.SchoolID != current.SchoolID {
		return Record{}, errs.New(errs.CodeConflict, "changing school is not supported")
	}

	record := current
	// needsReview 提到事务外：事务提交后按它决定是否发待审核通知。
	needsReview := false
	err = s.deps.Tx.InTx(ctx, func(ctx context.Context) error {
		now := s.deps.Clock.Now().UTC()
		// 状态判定必须在事务内、行锁下读：事务外的快照会把引擎刚提交的
		// credential_error 或并发审核结果看丢。
		locked, err := s.deps.Accounts.GetForUpdate(ctx, scope, id)
		if err != nil {
			return err
		}
		// 乐观锁：客户端带回最近一次响应的 updated_at。行锁下、任何写之前比较；
		// 不一致即 409，账号、凭据与审计都不动。省略或零值保持旧客户端行为。
		// PostgreSQL timestamptz 精度为微秒，pgx 与 JSON 往返都保持该精度，
		// 故用 Equal 比瞬间即可，不做截断。
		if in.ExpectedUpdatedAt != nil && !in.ExpectedUpdatedAt.IsZero() &&
			!locked.UpdatedAt.Equal(*in.ExpectedUpdatedAt) {
			return errs.New(errs.CodeConflict, "account was modified by another request")
		}
		// 字段校验放在锁与乐观锁判定之后：过期请求先得 409，不被 400 抢先。
		field, name, needCredential, err := prepareUpdate(in, s.deps.Cipher != nil)
		if err != nil {
			return err
		}
		record = locked
		rebind := in.Phone != nil && *in.Phone != locked.Phone
		// 凭据编辑才是重提：备注名是标签，只改它不把被拒账号送回队列。
		// 机型算重提材料（rejected 回 pending），但不是 credential_error 的恢复判据。
		// 同值手机号不是编辑，不单独触发重提。
		credentialEdit := rebind || in.Password != nil ||
			in.DeviceCode != nil || in.PhoneModel != nil
		// 改绑把非 pending 账号送回队列；pending 行改绑仍停在 pending，
		// 不写 from=pending 的重提审计。
		needsReview = (locked.Status == StatusRejected && credentialEdit) ||
			(rebind && locked.Status != StatusPending)
		if in.Name != nil {
			record, err = s.deps.Accounts.UpdateName(ctx, scope, id, name, now)
			if err != nil {
				return err
			}
		}
		if in.Phone != nil {
			record, err = s.deps.Accounts.UpdatePhone(ctx, scope, id, *in.Phone, now)
			if err != nil {
				return err
			}
		}
		if needCredential {
			if err := s.rewriteCredential(ctx, scope, record, in); err != nil {
				return err
			}
		}
		// 改绑优先于凭据恢复：换号后必须重审，不能借恢复路径免审回 active。
		// 同值手机号不是凭据变更，不触发恢复。
		// 机型只是标签，不是真实凭据：它仍是 rejected 重提材料，但不得把
		// credential_error 放回排期；只有口令或设备码写入才恢复。
		credentialRecovered := in.Password != nil || in.DeviceCode != nil
		recovered := !needsReview && credentialRecovered && locked.Status == StatusCredentialError
		switch {
		case needsReview:
			// 行锁已在本事务内，CAS 必然命中；并发状态写已被锁挡住。
			record, err = s.deps.Accounts.SetStatus(ctx, scope, id,
				locked.Status, StatusPending, now, "")
		case recovered:
			record, err = s.deps.Accounts.SetStatus(ctx, scope, id,
				StatusCredentialError, StatusActive, now, "")
		case needCredential:
			// 凭据写回不改 accounts 行；显式 touch updated_at，
			// 否则并发凭据编辑的 expected_updated_at 永远命中旧值。
			record, err = s.deps.Accounts.Touch(ctx, scope, id, now)
		}
		if err != nil {
			return err
		}
		if _, err := s.deps.Audit.Append(ctx, coreaudit.Entry{
			TS:          now,
			SchoolID:    record.SchoolID,
			ActorUserID: actor.UserID,
			ActorRole:   actor.Role,
			ActorLabel:  actor.Label,
			Action:      coreaudit.ActionAccountUpdate,
			TargetType:  "account",
			TargetID:    record.ID,
			Detail:      map[string]any{"field": field},
		}); err != nil {
			return err
		}
		if needsReview {
			// 两条审计相邻追加：中间不做任何工作，链锁只多持一次插入。
			_, err := s.deps.Audit.Append(ctx, coreaudit.Entry{
				TS:          now,
				SchoolID:    record.SchoolID,
				ActorUserID: actor.UserID,
				ActorRole:   actor.Role,
				ActorLabel:  actor.Label,
				Action:      coreaudit.ActionAccountResubmit,
				TargetType:  "account",
				TargetID:    record.ID,
				Detail: map[string]any{
					"field": "status",
					"from":  string(locked.Status),
					"to":    string(StatusPending),
				},
			})
			return err
		}
		if !recovered {
			return nil
		}
		_, err = s.deps.Audit.Append(ctx, coreaudit.Entry{
			TS:          now,
			SchoolID:    record.SchoolID,
			ActorUserID: actor.UserID,
			ActorRole:   actor.Role,
			ActorLabel:  actor.Label,
			Action:      coreaudit.ActionAccountCredentialRecovered,
			TargetType:  "account",
			TargetID:    record.ID,
			Detail: map[string]any{
				"field": "status",
				"from":  string(StatusCredentialError),
				"to":    string(StatusActive),
			},
		})
		return err
	})
	if err != nil {
		return Record{}, err
	}
	// 事务已提交：重提回到审核队列才发待审核通知，失败不影响更新结果。
	// 普通编辑、备注名与凭据恢复都不发。
	if needsReview {
		s.alertReviewPending(ctx, record)
	}
	// 凭据写回不保证响应带最新机型：显式给了新值就用新值，
	// 否则重读凭据，让共用 Account schema 的响应口径一致。
	if in.PhoneModel != nil {
		record.PhoneModel = *in.PhoneModel
	} else {
		s.attachPhoneModel(ctx, scope, &record)
	}
	return record, nil
}

// Review 审核 pending 账号。拒绝必须带理由。
// **只有 master 与 admin 可以审核**。
func (s *Service) Review(ctx context.Context, scope corescope.Scope, id string, approve bool, reason string, actor appaudit.Actor) (Record, error) {
	if err := app.RequireScope(scope); err != nil {
		return Record{}, err
	}
	if scope.Kind() != corescope.KindMaster && scope.Kind() != corescope.KindAdmin {
		return Record{}, errs.New(errs.CodeForbidden, "role cannot review accounts")
	}
	reason = strings.TrimSpace(reason)
	if !approve {
		if count := utf8.RuneCountInString(reason); count < 1 || count > coreaudit.MaxReasonChars {
			return Record{}, errs.New(errs.CodeValidation, "reject reason must be 1 to 200 characters")
		}
	}
	var record Record
	err := s.deps.Tx.InTx(ctx, func(ctx context.Context) error {
		var err error
		record, err = s.deps.Accounts.Review(ctx, scope, id, approve, reason, actor.UserID, s.deps.Clock.Now().UTC())
		if err != nil {
			return err
		}
		action := coreaudit.ActionAccountReviewPass
		detail := map[string]any{
			"field": "status",
			"from":  string(StatusPending),
			"to":    string(StatusActive),
		}
		if !approve {
			action = coreaudit.ActionAccountReviewReject
			detail["to"] = string(StatusRejected)
			// 自由文本先掩码：审计 detail 不得出现手机号或邮箱。
			detail["reason"] = mask.MaskText(reason)
		}
		_, err = s.deps.Audit.Append(ctx, coreaudit.Entry{
			TS:          s.deps.Clock.Now().UTC(),
			SchoolID:    record.SchoolID,
			ActorUserID: actor.UserID,
			ActorRole:   actor.Role,
			ActorLabel:  actor.Label,
			Action:      action,
			TargetType:  "account",
			TargetID:    record.ID,
			Detail:      detail,
		})
		return err
	})
	if err != nil {
		return Record{}, err
	}
	s.attachPhoneModel(ctx, scope, &record)
	return record, nil
}

// Pause 暂停或恢复账号。
// admin/master 用 paused_admin；账号属主用 paused_user。
func (s *Service) Pause(ctx context.Context, scope corescope.Scope, id string, paused bool, actor appaudit.Actor) (Record, error) {
	if err := app.RequireScope(scope); err != nil {
		return Record{}, err
	}
	from := StatusPausedAdmin
	if scope.Kind() == corescope.KindUser {
		from = StatusPausedUser
	}
	action := coreaudit.ActionAccountPause
	target := from
	detail := map[string]any{
		"field": "status",
		"from":  string(StatusActive),
		"to":    string(from),
	}
	if !paused {
		action = coreaudit.ActionAccountResume
		target = StatusActive
		detail = map[string]any{
			"field": "status",
			"from":  string(from),
			"to":    string(StatusActive),
		}
		return s.transition(ctx, scope, id, from, target, action, detail, actor)
	}
	return s.transition(ctx, scope, id, StatusActive, target, action, detail, actor)
}

// Delete 软删账号。行保留，读取立即 404。
func (s *Service) Delete(ctx context.Context, scope corescope.Scope, id string, actor appaudit.Actor) error {
	if err := app.RequireScope(scope); err != nil {
		return err
	}
	return s.deps.Tx.InTx(ctx, func(ctx context.Context) error {
		now := s.deps.Clock.Now().UTC()
		// 先读一次是为了拿 school_id 写审计；删除语句本身仍带作用域与 deleted_at 判据。
		record, err := s.deps.Accounts.Get(ctx, scope, id)
		if err != nil {
			return err
		}
		if err := s.deps.Accounts.SoftDelete(ctx, scope, id, actor.UserID, now); err != nil {
			return err
		}
		_, err = s.deps.Audit.Append(ctx, coreaudit.Entry{
			TS:          now,
			SchoolID:    record.SchoolID,
			ActorUserID: actor.UserID,
			ActorRole:   actor.Role,
			ActorLabel:  actor.Label,
			Action:      coreaudit.ActionAccountDelete,
			TargetType:  "account",
			TargetID:    record.ID,
			Detail:      map[string]any{"field": "deleted_at"},
		})
		return err
	})
}

// transition 执行一次状态比较并交换，并写对应审计。
// 第三地带口径（R5 巡检对账，先核旧线正本后的有意保持项）：账号转入
// pending/rejected **不取消当日已铺任务**——旧线正本同款
// （yiban/adapters/persistence/accounts.py update_account_status 只 UPDATE
// accounts.status，从不触碰 sign_claims/queue；queue_store.py 的领单判据
// 也不回看账号状态）。与 D5「挡新不挡旧」同构：状态转换挡住的是
// 下一次日切铺设计划（pending/暂停账号不占计划位，见 pg/schedule.go
// 的 EnabledTasks），已铺的当日行照签、次日自然消失；滞留窗口＝当日。
// 这里不动代码，只把口径钉在转换入口，防止后来者把「取消当日任务」
// 当成旧线义务补进来。
func (s *Service) transition(ctx context.Context, scope corescope.Scope, id string, from, to Status, action coreaudit.Action, detail map[string]any, actor appaudit.Actor) (Record, error) {
	var record Record
	err := s.deps.Tx.InTx(ctx, func(ctx context.Context) error {
		var err error
		record, err = s.deps.Accounts.SetStatus(ctx, scope, id, from, to, s.deps.Clock.Now().UTC(), "")
		if err != nil {
			return err
		}
		_, err = s.deps.Audit.Append(ctx, coreaudit.Entry{
			TS:          s.deps.Clock.Now().UTC(),
			SchoolID:    record.SchoolID,
			ActorUserID: actor.UserID,
			ActorRole:   actor.Role,
			ActorLabel:  actor.Label,
			Action:      action,
			TargetType:  "account",
			TargetID:    record.ID,
			Detail:      detail,
		})
		return err
	})
	if err != nil {
		return Record{}, err
	}
	s.attachPhoneModel(ctx, scope, &record)
	return record, nil
}

// rewriteCredential 解密现有负载、合并入参、再加密写回。
// 无既有行时用当前入参新建一行。
func (s *Service) rewriteCredential(ctx context.Context, scope corescope.Scope, record Record, in UpdateInput) error {
	payload := CredentialPayload{}
	version := int32(0)
	credential, err := s.deps.Accounts.Credential(ctx, scope, record.ID)
	switch {
	case err == nil:
		payload, err = s.deps.Cipher.Open(credential)
		if err != nil {
			return err
		}
		version = credential.Version
	case errs.From(err).Code == errs.CodeNotFound:
		// 无既有凭据：按新建处理。
	default:
		return err
	}
	if in.Password != nil {
		payload.Password = *in.Password
	}
	if in.DeviceCode != nil {
		payload.DeviceCode = *in.DeviceCode
	}
	if in.PhoneModel != nil {
		payload.PhoneModel = *in.PhoneModel
	}
	sealed, err := s.deps.Cipher.Seal(record.SchoolID, record.ID, payload)
	if err != nil {
		return err
	}
	if version == 0 {
		return s.deps.Accounts.InsertCredential(ctx, sealed)
	}
	return s.deps.Accounts.ReplaceCredential(ctx, sealed, version)
}

// requireSchool 确认院校存在、落在作用域内且处于 active。
// disabled 学校拒绝建号（409 conflict）：行存在，是状态不允许，不是查无此校，
// 与 disabled task 先例同语义；跨校一律 404。
func (s *Service) requireSchool(ctx context.Context, scope corescope.Scope, schoolID string) error {
	if strings.TrimSpace(schoolID) == "" {
		return errs.New(errs.CodeValidation, "school_id is required")
	}
	record, err := s.deps.Schools.Get(ctx, schoolID)
	if err != nil {
		return err
	}
	if record.Status == coreschool.StatusDisabled {
		return errs.New(errs.CodeConflict, "school is disabled")
	}
	if scope.Kind() == corescope.KindAdmin {
		for _, id := range scope.SchoolIDs() {
			if id == schoolID {
				return nil
			}
		}
		return errs.ErrNotFound
	}
	return nil
}

// resolveOwner 决定账号属主。
// 只有 master 与 admin 可以把账号挂在别人名下；
// 指定的属主必须是活跃（未删）用户：软删行仍在、外键放行，
// 这个口子只能由应用层堵上（8v8⑦，堵 FK 放行）。
func (s *Service) resolveOwner(ctx context.Context, scope corescope.Scope, actor appaudit.Actor, requested string) (string, error) {
	if scope.Kind() == corescope.KindUser {
		if requested != "" && requested != actor.UserID {
			return "", errs.New(errs.CodeForbidden, "user cannot set another owner")
		}
		return actor.UserID, nil
	}
	if requested == "" {
		return actor.UserID, nil
	}
	if _, err := s.deps.Owner.GetByID(ctx, requested); err != nil {
		// 只有「查无此人/已删」映射 404；读库失败等其余错误原样上抛，
		// 不许把基础设施故障伪装成资源缺失。
		if errs.From(err).Code == errs.CodeNotFound {
			return "", errs.New(errs.CodeNotFound, "owner user does not exist or is deleted")
		}
		return "", err
	}
	return requested, nil
}

// normalizeName 去首尾空白并限制 50 个字符。
// 空串合法：表示未命名或清空备注。
func normalizeName(value string) (string, error) {
	name := strings.TrimSpace(value)
	if utf8.RuneCountInString(name) > maxNameChars {
		return "", errs.New(errs.CodeValidation, "name must be at most 50 characters")
	}
	return name, nil
}

// validateCredentialText 限制会进入凭据密文的自由文本长度。
// 空串合法：设备码与机型都是可选项。
func validateCredentialText(field, value string) error {
	if utf8.RuneCountInString(value) > maxCredentialFieldChars {
		return errs.New(errs.CodeValidation, field+" must be at most 64 characters")
	}
	return nil
}

// truncateCredentialText 按 rune 截到契约上限。
// 只用于非用户输入路径（平台回读）：用户输入超限仍报校验错。
func truncateCredentialText(value string) string {
	if utf8.RuneCountInString(value) <= maxCredentialFieldChars {
		return value
	}
	return string([]rune(value)[:maxCredentialFieldChars])
}

func validatePassword(password string) error {
	if password == "" {
		return errs.New(errs.CodeValidation, "password is required")
	}
	if len(password) > maxPasswordBytes {
		return errs.New(errs.CodeValidation, "password is too long")
	}
	return nil
}

// prepareUpdate 校验可选的列变更，返回审计代表字段、规范化备注名与是否写凭据。
//
// 调用点必须在事务内、行锁与 expected_updated_at 判定之后：
// 过期请求先得 409，不能被字段校验的 400 抢先。
func prepareUpdate(in UpdateInput, cipherReady bool) (field, name string, needCredential bool, err error) {
	field, err = changedField(in)
	if err != nil {
		return "", "", false, err
	}
	if in.Phone != nil && !phonePattern.MatchString(*in.Phone) {
		return "", "", false, errs.New(errs.CodeValidation, "phone must match ^1[0-9]{10}$")
	}
	if in.Name != nil {
		name, err = normalizeName(*in.Name)
		if err != nil {
			return "", "", false, err
		}
	}
	if in.Password != nil {
		if err := validatePassword(*in.Password); err != nil {
			return "", "", false, err
		}
	}
	if in.DeviceCode != nil {
		if err := validateCredentialText("device_code", *in.DeviceCode); err != nil {
			return "", "", false, err
		}
	}
	if in.PhoneModel != nil {
		if err := validateCredentialText("phone_model", *in.PhoneModel); err != nil {
			return "", "", false, err
		}
	}
	needCredential = in.Password != nil || in.DeviceCode != nil || in.PhoneModel != nil
	if needCredential && !cipherReady {
		return "", "", false, errs.New(errs.CodeInternal, "credential cipher is not configured")
	}
	return field, name, needCredential, nil
}

// changedField 返回本次改动的代表字段，并拒绝空变更。
func changedField(in UpdateInput) (string, error) {
	switch {
	case in.Phone != nil:
		return "phone", nil
	case in.Password != nil:
		return "password", nil
	case in.DeviceCode != nil:
		return "device_code", nil
	case in.PhoneModel != nil:
		return "phone_model", nil
	case in.SchoolID != nil:
		return "school_id", nil
	case in.Name != nil:
		return "name", nil
	default:
		return "", errs.New(errs.CodeValidation, "at least one field is required")
	}
}
