package notify

// 本文件实现通知投递：管理员事件 → 站内信 + 邮件 + webhook 推送；
// 用户本人失败邮件；邮件与 webhook 账本的重试循环。
//
// # 归属
// app 层用例。端口 NotificationWriter、DeliveryLedger 与 Audience 由
// adapters/pg 实现；邮件端口是 core/mail.Sender，webhook 端口是
// core/webhook.Sender；本文件不写 SQL、不发 HTTP。
//
// # 口径
// 站内信行同时是事件档案与投递账本锚：收件人只要有一个渠道启用就写一行，
// email 与 webhook 行通过 notification_id 外键挂靠。所有开关都关才整条跳过。
// **in_app 关闭、其他渠道开启时锚点行仍会落库**（账本外键需要父行，
// 不拆表也不删行）；读面按订阅矩阵 in_app 过滤（P2-3，判据在
// pg.NotificationRepo.List/UnreadCount），锚行不再出现在列表与未读数。
// 用户失败邮件只看 users.mail_notify；管理员事件只看 notification_prefs。
// 两条订阅面分别判定，**永不 OR**。
// 文案在本文件拼装：手机号在落库前过 mask，title ≤ 80 字、body ≤ 500 字。
// 通知与账本行在同一事务写入（NotificationWriter.InsertWithPending）：
// 中途崩溃不会留下没有账本的邮件事件。email 与 webhook 各一次
// InsertWithPending：通知行的去重键保证同一事件只落一行站内信，
// 两个渠道的账本行各自独立入同一事务路径。
// 投递是至少一次：站内信与账本各一道唯一键吸收同一事件重复入队。
// 多实例调度用 claimed_until 租约 + SKIP LOCKED 认领到期行：并发实例
// 拿到不相交的行，崩溃而没记终态的行最迟一个租约（15 分钟）后重投。
// 一轮内按收件人分组并发（在途组上限 8）：组内按认领顺序串行，
// 同一收件人的多条行在轮内保持既有先后，不同收件人互不等待；
// 同一行另有进程内在途认领，两轮重叠也只投一次。
// 租约挡住并发与崩溃后的短期重发，但挡不住「发送已成功、MarkSent 前崩溃」：
// 这种重复外发由至少一次语义接受，账本唯一键不覆盖它。
// 认领后、发送前的瞬时读错误（RecipientActive、CountSentOnDay）在返回前
// 释放租约，行下一轮（30 秒内）即可重领，不必等满租约。
// 重试间隔 1m/5m/30m，共 3 次重试后落 failed；不可重试与 panic 立即 failed。
// 退避窗口最长约 36 分钟；投递时**不复核** mail_notify/订阅开关，
// 代价是关掉开关前已入队的投递仍会送达。
// 投递时复核收件人仍是 active 且未软删：不活跃则 skipped(recipient_inactive)，
// 不留永久 pending 行。
// SMTP 未配置时仍写通知行与账本行，账本立即 skipped(smtp_not_configured)；
// webhook 端口未配置同口径，落 skipped(webhook_not_configured)：
// 跳过是显性事实，不静默丢弃。
// webhook 发送期两道判定（调端口之前）：同文节流（process-local map，
// 重启清零）与当日额度（账本本身即单源：count(sent) 达上限即跳过，
// 失败天然不计数、无需退还）。额度按业务日窗口计数，时区由装配注入，
// 与摘要的业务日 helper 同源（coreclock.BusinessDay）。
// 同文节流键 = 归一化 title + 正文全等（P3-13/P3-18）：正文携带
// 账号与任务维度（掩码手机号、日次、缺口数字），不同账号的同题告警
// **互不折叠**；title 不再按出口上限截 32——出口截断只约束 title 显示，
// 正文不同的两条告警不是同一条。
// 多管理员启用 webhook 时账本按订阅者逐行记账：每事件每订阅者一行，
// 同事件正文相同，发送期同文节流保证全局至多一条真发、
// 其余 skipped(cooldown_hit)——账本是诚实簿记；
// 摘要正文按收件人 scope 聚合，不同 scope 各发各的（P2-4）。
// 邮件发送期同样有同题冷却（key=收件人+归一化 title，值走既有配置面）：
// review_pending 标题为类别常量，create→delete→create 的同题洪水
// 在窗口内折叠为 skipped(cooldown_hit)；失败释放占位，重试行不被静音。
// Dispatch 只服务管理员的三类事件；sign_failed_daily 的管理员摘要走
// DispatchDigest（digest.go 的独立入口），**不复用** Dispatch。

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	coreclock "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/errs"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/logfield"
	coremail "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/mail"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/mask"
	corenotify "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/notify"
	corewebhook "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/webhook"
	"golang.org/x/sync/errgroup"
)

const (
	// DeliveryInterval 是重试循环的扫描间隔。
	// 首封邮件最迟在一个间隔内发出；退避档位按分钟计，间隔不必更细。
	DeliveryInterval = 30 * time.Second
	// deliveryBatch 是单轮扫描的到期行上限。
	deliveryBatch = 50
	// deliveryConcurrency 是一轮内在途投递的收件人组上限。
	// 组内串行保住同一收件人的顺序；组间并行只在组数够多时才摊薄墙钟：
	// 均衡分布约 ceil(50/8)×10s ≈ 70s，单收件人偏斜（50 行同 UserID）
	// 仍是单组串行 50×10s = 500s。吞吐上界由单轮 50 行决定，
	// 并发保证的是均衡分布下单轮不被发送超时拖成小时级。
	// webhook 行另受额度串行约束（见 deliveryLease 的算账）。
	deliveryConcurrency = 8
	// deliveryLease 是认领到期行的租约。
	// 算账（单封 10s 超时）：均衡分布约 ceil(50/8)×10s ≈ 70s；
	// 最坏是单收件人偏斜（50 行同 UserID 单组串行）或全 webhook 轮，
	// 两者都是 50×10s = 500s。15 分钟（900s）覆盖最坏一轮；
	// 崩溃而没记终态的行最迟一个租约后重新可见，
	// 故投递是至少一次——发送成功后、MarkSent 前崩溃造成的重复外发
	// 同样由该语义接受。
	deliveryLease = 15 * time.Minute
	// deliveryTimeout 是一次 SMTP 投递的总预算，与 adapters/mail.DefaultTimeout 同值。
	deliveryTimeout = 10 * time.Second
	// ledgerTimeout 是投递后写账本的上限。
	// 停机时主 ctx 已取消，但账本仍要落：写不进去会留下 pending 行，重启后重复投递。
	ledgerTimeout = 2 * time.Second
	// deliveryStopTimeout 是 Stop 等待在途单轮的硬上限。
	deliveryStopTimeout = 5 * time.Second

	// maxTitleChars 与契约的 title 上限一致。
	maxTitleChars = 80
	// maxBodyChars 与契约的 body 上限一致。
	maxBodyChars = 500
	// maxReasonChars 是失败原因进入正文前的截断长度。
	maxReasonChars = 200

	// skipReasonSMTPNotConfigured 是 SMTP 未配置的跳过原因。
	skipReasonSMTPNotConfigured = "smtp_not_configured"
	// skipReasonWebhookNotConfigured 是 webhook 端口未配置的跳过原因。
	skipReasonWebhookNotConfigured = "webhook_not_configured"
	// skipReasonRecipientInactive 是收件人已停用或软删的跳过原因。
	skipReasonRecipientInactive = "recipient_inactive"
	// skipReasonCooldownHit 是 webhook 同题节流命中的跳过原因。
	skipReasonCooldownHit = "cooldown_hit"
	// skipReasonBudgetExhausted 是 webhook 当日额度用尽的跳过原因。
	skipReasonBudgetExhausted = "budget_exhausted"

	// mailSubjectPrefix 是通知邮件的主题前缀。
	mailSubjectPrefix = "【易班签到】"
	// mailFooter 是通知邮件的固定尾注。
	mailFooter = "此邮件由系统自动发送，请勿回复。"
)

// deliveryRetryDelays 是第 n 次失败后的退避（n 从 0 起）：1m/5m/30m。
// 长度即「共 3 次重试」；第 4 次失败落 failed。
//
// 这是**投递专属预算**，不与 core/retry.BudgetFor 合并：那套按签到结果词
// 分级、以业务窗口为终点；投递是账本式 at-least-once，按 attempts 固定
// 三档退避，失败后落 failed，留待运维手工重置账本行。两套预算的语义不同源，
// 合并会悄悄改投递节奏。本数组的档位与「第 4 次失败」由 delivery_test.go
// 的退避用例钉住（P3-10 登记为独立预算）。
var deliveryRetryDelays = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute}

// NotificationWriter 写站内信行。实现是 pg.NotificationRepo。
type NotificationWriter interface {
	Insert(ctx context.Context, in corenotify.NotificationInsert) (corenotify.Notification, error)
	// InsertWithPending 在同一事务里写站内信与待投递账本行。
	// pending 的 NotificationID/UserID 由实现按 note 填入，调用方留空；
	// Channel 与 NextRetryAt 以 pending 为准。重复事件返回已存在的两行。
	InsertWithPending(ctx context.Context, note corenotify.NotificationInsert,
		pending corenotify.DeliveryInsert) (corenotify.NotificationWithDelivery, error)
}

// DeliveryLedger 读写投递账本。实现是 pg.NotificationDeliveryRepo。
type DeliveryLedger interface {
	InsertPending(ctx context.Context, in corenotify.DeliveryInsert) (corenotify.Delivery, error)
	// ClaimDueForSend 认领一批到期行（写 claimed_until 租约）并返回认领到的行，
	// 带通知正文与收件地址。多实例并发时各实例拿到的行不相交。
	ClaimDueForSend(ctx context.Context, now time.Time, limit int, lease time.Duration) ([]corenotify.DueDelivery, error)
	// ReleaseClaim 归还一条行的认领（claimed_until 置空），不改 status、
	// attempts 与 next_retry_at。发送前的瞬时读错误走这里：行下一轮即可
	// 重新认领，而不是被租约藏满 15 分钟。释放幂等。
	ReleaseClaim(ctx context.Context, id string) error
	MarkSent(ctx context.Context, id string) error
	MarkFailed(ctx context.Context, id, errorKind string, nextRetryAt *time.Time) error
	MarkSkipped(ctx context.Context, id, reason string) error
	// CountSentOnDay 统计某渠道在 [from, to) 时间窗内真发成功的行数。
	// webhook 当日额度的单源就是账本本身：只有 sent 行占用，
	// failed/skipped 不计数、无需退还。
	CountSentOnDay(ctx context.Context, channel corenotify.Channel, from, to time.Time) (int, error)
}

// Audience 是收件人解析端口。
//
// AdminSubscribers 返回某校事件的管理员收件人：master 收全部，
// admin 只收 admin_schools 绑定校；只取 active 且未软删的用户。
// AccountPhone 供文案掩码取号；FailureOwner 只回 active、未软删的属主。
// RecipientActive 供投递前复核：入队后收件人可能被停用或软删。
type Audience interface {
	AdminSubscribers(ctx context.Context, schoolID string) ([]corenotify.Subscriber, error)
	AccountPhone(ctx context.Context, accountID string) (string, error)
	FailureOwner(ctx context.Context, accountID string) (corenotify.Owner, error)
	RecipientActive(ctx context.Context, userID string) (bool, error)
}

// DeliveryObserver 记录投递结果与发送耗时（实现为 adapters/metrics，
// 经 assembly 注入；本包不 import prometheus）。channel 取 corenotify.Channel
// 词面值；result 取 corenotify.DeliveryStatus* 三词（账本状态同源）；
// dur 是一次发送端口调用的耗时，未发起发送的行（skipped 档）传 0。
// 为 nil 时不记录，现行为不变。
type DeliveryObserver interface {
	ObserveDelivery(channel, result string, dur time.Duration)
}

// 投递结果词表（/metrics 标签闭集）：sent 是真发成功，failed 是
// 发起过发送但没成功（含 panic 分类），skipped 是未发起发送即落终态
// （未配置、冷却、额度、收件人失效）。词值取账本状态常量——
// Kind 细分留在账本与日志，不进标签，失败词表开放会抬基数。
const (
	deliveryResultSent    = corenotify.DeliveryStatusSent
	deliveryResultFailed  = corenotify.DeliveryStatusFailed
	deliveryResultSkipped = corenotify.DeliveryStatusSkipped
)

// DispatcherDeps 是投递服务的依赖。
// Mail 与 Webhook 可为 nil：对应渠道的账本行分别落
// skipped(smtp_not_configured) 与 skipped(webhook_not_configured)，
// 其余行为不变。
// WebhookCooldown 与 WebhookDailyMax 是 webhook 发送期两道判定的参数：
// 冷却 <=0 表示不节流，日额度 <=0 表示不限额。
// MailCooldown 是邮件发送期的同题冷却（<=0 不节流）：与 webhook 60s
// 语义对齐，值走既有配置面（YIBAN_WEBHOOK_COOLDOWN_SEC 同源装配）。
// Location 是业务日窗口的时区（额度计数与摘要的业务日同源）；
// nil 按 UTC。
// DigestSource 与 DigestAudience 是每日摘要的可选端口：缺失时
// DispatchDigest 报错，三类事件与用户失败邮件的投递不受影响。
type DispatcherDeps struct {
	Notes           NotificationWriter
	Ledger          DeliveryLedger
	Audience        Audience
	Mail            coremail.Sender
	Webhook         corewebhook.Sender
	WebhookCooldown time.Duration
	MailCooldown    time.Duration
	WebhookDailyMax int
	Location        *time.Location
	Clock           coreclock.Clock
	Logger          *slog.Logger
	DigestSource    DigestSource
	DigestAudience  DigestAudience
	// Delivery 是 /metrics 观测端口（可为 nil：不记录，行为不变）。
	Delivery DeliveryObserver
	// OfficialDomains 是官方站点域名表（已归一化），编入邮件页脚。
	// 可空：页脚退化为只留免费声明行。
	OfficialDomains []string
}

// Dispatcher 是通知投递用例服务。
type Dispatcher struct {
	notes           NotificationWriter
	ledger          DeliveryLedger
	audience        Audience
	mail            coremail.Sender
	webhook         corewebhook.Sender
	webhookCooldown time.Duration
	mailCooldown    time.Duration
	webhookDailyMax int
	location        *time.Location
	clock           coreclock.Clock
	log             *slog.Logger
	digestSource    DigestSource
	digestAudience  DigestAudience
	webhookThrottle webhookThrottle
	mailThrottle    webhookThrottle
	serviceFooter   string
	delivery        DeliveryObserver
	claims          rowClaims
	// webhookMu 串行化 webhook 行的额度判定与发送。
	// 当日额度的单源是账本的 count(sent)：判定与发送之间没有预留原语，
	// 放开发送会让并发行同时读到旧计数而超发（精确上限退化成至多 N 倍）；
	// 出口本身单点，串行不损可用吞吐。邮件行不经过此锁。
	webhookMu sync.Mutex
}

// rowClaims 是进程内的投递行认领表：同一行同时只归一个投递者。
//
// 账本端口用 claimed_until 租约 + SKIP LOCKED 做跨实例排他；本表把同一条
// 不变式收进本进程：两轮 SendDue 重叠，或账本端口的认领不排他时，
// 同一行也不会被两个协程同时投、不会记两次观测、不会写两次终态。
// 认领只活在一轮之内：deliver 返回即释放，故行不会被本表藏住，
// 重投仍由账本租约与 next_retry_at 决定。
type rowClaims struct {
	mu   sync.Mutex
	held map[string]struct{}
}

// acquire 尝试认领一行。已被他协程持有时返回 false：调用方本轮跳过该行，
// 不碰它的账本状态与租约。
func (c *rowClaims) acquire(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.held[id]; ok {
		return false
	}
	if c.held == nil {
		c.held = map[string]struct{}{}
	}
	c.held[id] = struct{}{}
	return true
}

// release 归还一行认领。deliver 的每条返回路径都必须调用，否则该行
// 在本进程内永久不可投（账本租约到期也没用）。
func (c *rowClaims) release(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.held, id)
}

// webhookThrottle 是发送期同文节流的 process-local 状态（webhook 与
// 邮件各一份实例）：重启清零（与测试邮件冷却的口径一致）。
// webhook 键 = 归一化 title + 正文；邮件键 = 收件人 + 归一化 title。
type webhookThrottle struct {
	mu   sync.Mutex
	sent map[string]time.Time
}

// allow 报告窗口内是否已有同题推送。未命中时记录本次占位并放行；
// cooldown <=0 表示节流关闭，不占位（也就无需失败释放）。
func (t *webhookThrottle) allow(title string, cooldown time.Duration, now time.Time) bool {
	if cooldown <= 0 {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sent == nil {
		t.sent = map[string]time.Time{}
	}
	if last, ok := t.sent[title]; ok && now.Sub(last) < cooldown {
		return false
	}
	t.sent[title] = now
	return true
}

// release 回滚本次占位：发送失败后释放，重试行才不会在窗口内被自己静音。
// 按键删除只在「该键此刻只有一个在途发送者」时无歧义，并发下由两处分区
// 保证：webhook 行整段由 webhookMu 串行；邮件键含收件人，同一收件人的行
// 固定落在同一组内串行。跨实例不会同时发送同一行
// （claimed_until 租约 + SKIP LOCKED）。
func (t *webhookThrottle) release(title string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.sent, title)
}

// NewDispatcher 构造投递服务。缺站内信写入、账本、收件人端口或时钟即失败。
func NewDispatcher(deps DispatcherDeps) (*Dispatcher, error) {
	if deps.Notes == nil {
		return nil, errors.New("notify: nil notification writer")
	}
	if deps.Ledger == nil {
		return nil, errors.New("notify: nil delivery ledger")
	}
	if deps.Audience == nil {
		return nil, errors.New("notify: nil audience")
	}
	if deps.Clock == nil {
		return nil, errors.New("notify: nil clock")
	}
	log := deps.Logger
	if log == nil {
		log = slog.Default()
	}
	location := deps.Location
	if location == nil {
		location = time.UTC
	}
	return &Dispatcher{
		notes:           deps.Notes,
		ledger:          deps.Ledger,
		audience:        deps.Audience,
		mail:            deps.Mail,
		webhook:         deps.Webhook,
		webhookCooldown: deps.WebhookCooldown,
		mailCooldown:    deps.MailCooldown,
		webhookDailyMax: deps.WebhookDailyMax,
		location:        location,
		clock:           deps.Clock,
		log:             log,
		digestSource:    deps.DigestSource,
		digestAudience:  deps.DigestAudience,
		serviceFooter:   coremail.ServiceFooter(deps.OfficialDomains),
		delivery:        deps.Delivery,
	}, nil
}

// Dispatch 把一条管理员事件投给该校的订阅者。
//
// 每收件人一行站内信；email 与 webhook 订阅启用时各自在同一事务路径里
// 再入一条账本行。重复事件由 (user_id, dedupe_key) 与账本唯一键吸收，
// 不重复投递。单个收件人失败不阻断其余收件人；返回第一条错误供调用方
// 记日志。只接受管理员的三类事件：sign_failed_daily 的摘要走
// DispatchDigest 的独立入口，不经本方法。
func (d *Dispatcher) Dispatch(ctx context.Context, event corenotify.Event) error {
	if !event.Category.Valid() || event.Category == corenotify.CategorySignFailedDaily {
		return errs.New(errs.CodeValidation, "Dispatch only accepts administrator event categories")
	}
	if event.DedupeKey == "" {
		return errs.New(errs.CodeValidation, "dedupe key is required")
	}
	title, body, err := d.adminCopy(ctx, event)
	if err != nil {
		return err
	}
	title, body = sanitizeCopy(title, body)
	recipients, err := d.audience.AdminSubscribers(ctx, event.SchoolID)
	if err != nil {
		return err
	}
	now := d.clock.Now()
	var firstErr error
	skipped := 0
	for _, recipient := range recipients {
		inApp := enabled(recipient.Overrides, corenotify.Pair{
			Category: event.Category, Channel: corenotify.ChannelInApp,
		})
		email := enabled(recipient.Overrides, corenotify.Pair{
			Category: event.Category, Channel: corenotify.ChannelEmail,
		})
		webhook := enabled(recipient.Overrides, corenotify.Pair{
			Category: event.Category, Channel: corenotify.ChannelWebhook,
		})
		if !inApp && !email && !webhook {
			continue
		}
		insert := corenotify.NotificationInsert{
			UserID:    recipient.UserID,
			Category:  event.Category,
			DedupeKey: event.DedupeKey,
			Title:     title,
			Body:      body,
			SchoolID:  event.SchoolID,
			CreatedAt: now,
		}
		if !email && !webhook {
			if _, err := d.notes.Insert(ctx, insert); err != nil {
				recordError(&firstErr, err)
			}
			continue
		}
		if email {
			// email 开启时通知与账本同事务写入。in_app 关闭时这一行仍是
			// 事件档案/账本锚（读面按 in_app 过滤，P2-3）。
			wasSkipped, err := d.insertWithChannel(ctx, insert, now, corenotify.ChannelEmail)
			if err != nil {
				// P3-15：email 账本失败只记错，不连带跳过同收件人的 webhook——
				// 两渠道各自独立尝试，webhook 的 InsertWithPending 自带去重键。
				recordError(&firstErr, err)
			} else if wasSkipped {
				skipped++
			}
		}
		if webhook {
			// webhook 账本行与 email 行同构、按订阅者逐行记账：
			// 通知行的去重键保证同一事件只落一行站内信，
			// 两个渠道的账本行各自独立入同一事务路径。
			wasSkipped, err := d.insertWithChannel(ctx, insert, now, corenotify.ChannelWebhook)
			if err != nil {
				recordError(&firstErr, err)
				continue
			}
			if wasSkipped {
				skipped++
			}
		}
	}
	d.warnIfDisabled(skipped)
	return firstErr
}

// DispatchUserFailure 把一条签到失败发给账号属主本人。
//
// 只写一行站内信作为账本锚（普通用户没有站内信读端点，行不外显），
// 再入一条 email 账本行。开关只看 users.mail_notify；属主不活跃即跳过。
// 去重键是 user_fail_mail/{account_id}/{day}：每账号每业务日至多一封。
// 失败邮件是用户可见文案：内部结果词 submit_unconfirmed 渲染为中文说明，
// 不把内部词直接暴露给收件人。
const (
	submitUnconfirmedOutcome = "submit_unconfirmed"
	submitUnconfirmedCopy    = "提交结果未确认——平台可能已受理，请先到易班核对；确认未签后再决定是否重试"
)

// userFailureOutcomeText 把投递事件的结果词转成邮件正文里的可读文案。
// 目前只有 submit_unconfirmed 需要改写；其余结果词保持既有原样透出。
func userFailureOutcomeText(outcome string) string {
	if outcome == submitUnconfirmedOutcome {
		return submitUnconfirmedCopy
	}
	return outcome
}

func (d *Dispatcher) DispatchUserFailure(ctx context.Context, failure corenotify.UserFailure) error {
	if failure.AccountID == "" || failure.Day == "" {
		return errs.New(errs.CodeValidation, "user failure requires an account and a day")
	}
	owner, err := d.audience.FailureOwner(ctx, failure.AccountID)
	if err != nil {
		// 账号或属主已不可用：没有可投的收件人，不是投递失败。
		if errs.From(err).Code == errs.CodeNotFound {
			return nil
		}
		return err
	}
	if !owner.MailNotify {
		return nil
	}
	masked, err := d.maskedPhone(ctx, failure.AccountID)
	if err != nil {
		return err
	}
	title := fmt.Sprintf("账号 %s 签到失败", masked)
	body := fmt.Sprintf("账号 %s 在 %s 的签到失败（%s）。", masked, failure.Day, userFailureOutcomeText(failure.Outcome))
	if failure.Reason != "" {
		body += "原因：" + truncateChars(mask.MaskText(failure.Reason), maxReasonChars)
	}
	title, body = sanitizeCopy(title, body)
	now := d.clock.Now()
	// 通知行与账本行同事务写入：用户没有站内信读端点，
	// 这一行只作账本锚（行不外显）。用户失败邮件只走 email 渠道：
	// webhook 的订阅面是 notification_prefs，永不与 mail_notify OR。
	skipped, err := d.insertWithChannel(ctx, corenotify.NotificationInsert{
		UserID:    owner.UserID,
		Category:  corenotify.CategorySignFailedDaily,
		DedupeKey: "user_fail_mail/" + failure.AccountID + "/" + failure.Day,
		Title:     title,
		Body:      body,
		SchoolID:  failure.SchoolID,
		CreatedAt: now,
	}, now, corenotify.ChannelEmail)
	if err != nil {
		return err
	}
	if skipped {
		d.warnIfDisabled(1)
	}
	return nil
}

// SendDue 认领并投递一轮到期行，返回第一条账本错误。
//
// 认领（ClaimDueForSend）是跨实例互斥点：claimed_until 租约 + SKIP LOCKED
// 让多实例各自拿到不相交的行，弱锁随事务结束释放、租约兜住崩溃。
// 不在租约内的行不会重复发送；崩溃丢失终态的行最迟一个租约后重投。
// 认领后、发送前的瞬时读错误会在返回前释放租约（ReleaseClaim），
// 该行下一轮即可重试。
// 进程内再叠一道行认领（rowClaims）：同一行同时只归一个投递者，
// 两轮重叠或账本端口认领不排他时也只投一次、只记一次观测。
// 一轮内的并发按收件人分组：组间并行（上限 deliveryConcurrency），
// 组内按认领顺序串行——同一收件人的多条行在轮内保持既有先后，互不重叠。
// 跨轮重叠时两轮的行互不相同，先后不由本分组保证（Start 单协程顺序跑轮，
// 进程内不存在重叠轮）。
func (d *Dispatcher) SendDue(ctx context.Context) error {
	rows, err := d.ledger.ClaimDueForSend(ctx, d.clock.Now(), deliveryBatch, deliveryLease)
	if err != nil {
		return err
	}
	groups := groupByUser(rows)
	// 每个协程只写自己的结果格，聚合不需要锁。
	errs := make([]error, len(groups))
	var group errgroup.Group
	group.SetLimit(deliveryConcurrency)
	for i := range groups {
		i := i
		group.Go(func() error {
			errs[i] = d.deliverGroup(ctx, groups[i])
			// 恒返 nil：单行失败不炸整轮，错误按组聚合。
			return nil
		})
	}
	_ = group.Wait()
	var firstErr error
	for _, err := range errs {
		recordError(&firstErr, err)
	}
	return firstErr
}

// deliverGroup 按认领顺序投递同一收件人的一组行，返回组内第一条错误。
// 组内串行是同题冷却与收件人维度的既有顺序所在：并行投同一收件人会让
// 冷却判定与发送顺序互相穿插，串行才与单轮语义一致。
func (d *Dispatcher) deliverGroup(ctx context.Context, rows []corenotify.DueDelivery) error {
	var firstErr error
	for _, row := range rows {
		if !d.claims.acquire(row.ID) {
			// 同一行已被另一投递者持有：本轮不碰它，账本租约与终态都归他。
			continue
		}
		err := d.deliver(ctx, row)
		d.claims.release(row.ID)
		recordError(&firstErr, err)
	}
	return firstErr
}

// groupByUser 按收件人把认领到的行分组，组内保持认领顺序
// （ClaimDueForSend 已按 next_retry_at、id 排好）。
// 键只取收件人：同一人的 email 与 webhook 行也落同组串行，
// 比「收件人×渠道」分片少一层键，并保住该收件人的全部既有顺序。
func groupByUser(rows []corenotify.DueDelivery) [][]corenotify.DueDelivery {
	index := make(map[string]int, len(rows))
	groups := make([][]corenotify.DueDelivery, 0, len(rows))
	for _, row := range rows {
		i, ok := index[row.UserID]
		if !ok {
			i = len(groups)
			index[row.UserID] = i
			groups = append(groups, nil)
		}
		groups[i] = append(groups[i], row)
	}
	return groups
}

// deliver 投递一条到期行并记终态。
//
// 发送前复核收件人仍是 active 且未软删：入队后可能被停用或软删，
// 这类行落 skipped(recipient_inactive)，不留永久 pending。
// 按渠道分流：email 行走邮件端口，webhook 行走 webhook 端口。
// 失败分类按渠道取词表：email 行用 core/mail.Kind，webhook 行用
// core/webhook.Kind；KindPanic 由 send 的 recover 产出。
// 账本写入用 WithoutCancel：停机取消不得留下 pending 行造成重复投递。
func (d *Dispatcher) deliver(ctx context.Context, row corenotify.DueDelivery) error {
	active, err := d.audience.RecipientActive(ctx, row.UserID)
	if err != nil {
		// 读库失败不等于收件人失效：保留 pending，下一轮再试。
		d.log.Warn("notify: recipient check failed",
			logfield.KeyEvent, "notify.recipient_check_failed",
			logfield.KeyUserID, row.UserID,
			logfield.KeyError, err.Error())
		// 读库失败不是投递结论：归还认领，下一轮 30 秒内即可重试。
		d.releaseClaim(ctx, row.ID)
		return err
	}
	if !active {
		return d.skipInactive(ctx, row)
	}
	if row.Channel == corenotify.ChannelWebhook {
		return d.deliverWebhook(ctx, row)
	}
	if d.mail == nil {
		return d.skipDelivery(ctx, row, skipReasonSMTPNotConfigured)
	}
	// 邮件同题冷却（巡检新发现）：键 = 收件人 + 归一化 title。
	// review_pending 的 title 是类别常量——create→delete→create 产生的
	// 同题邮件在窗口内折叠，第二条落 skipped(cooldown_hit)。
	mailKey := mailThrottleKey(row)
	now := d.clock.Now()
	if !d.mailThrottle.allow(mailKey, d.mailCooldown, now) {
		return d.skipDelivery(ctx, row, skipReasonCooldownHit)
	}
	sendStart := now
	kind, retryable, err := d.send(ctx, row)
	sendResult := deliveryResultSent
	if err != nil {
		sendResult = deliveryResultFailed
	}
	d.observeDelivery(row.Channel, sendResult, d.clock.Now().Sub(sendStart))
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ledgerTimeout)
	defer cancel()
	if err == nil {
		if markErr := d.ledger.MarkSent(writeCtx, row.ID); markErr != nil {
			d.log.Warn("notify: record delivery result failed",
				logfield.KeyEvent, "notify.delivery_result_failed",
				logfield.KeyError, markErr.Error())
			return markErr
		}
		d.log.Info("notify: mail delivered",
			logfield.KeyEvent, "notify.delivered",
			logfield.KeyEmail, mask.EmailLabel(row.Email))
		return nil
	}
	// 失败释放占位：重试行不得被自己的窗口静音（webhook 同口径）。
	d.mailThrottle.release(mailKey)
	attrs := []any{
		logfield.KeyEvent, "notify.delivery_failed",
		logfield.KeyKind, string(kind),
		logfield.KeyRetryable, retryable,
		logfield.KeyEmail, mask.EmailLabel(row.Email),
	}
	next := d.nextRetry(row.Attempts, retryable)
	if markErr := d.ledger.MarkFailed(writeCtx, row.ID, string(kind), next); markErr != nil {
		attrs = append(attrs, logfield.KeyError, markErr.Error())
		d.log.Warn("notify: mail delivery failed", attrs...)
		return markErr
	}
	d.log.Warn("notify: mail delivery failed", attrs...)
	return nil
}

// deliverWebhook 投递一条 webhook 到期行。
//
// 两道发送期判定都排在调端口之前：
// ① 同文节流：键是归一化 title+正文全等（P3-13：正文携带账号/任务维度，
//
//	不同账号互不折叠；P3-18：title 不截 32），process-local map，重启清零；
//
// ② 当日额度：账本 count(sent, webhook, 业务日窗口) 达上限即跳过，
//
//	额度单源在账本本身（只有真发成功才占用，失败天然无需退还）。
//
// 节流命中与额度用尽都落 skipped，不是发送尝试（attempts 不递增）。
// 发送失败释放节流占位：失败行会重试，重试不该在窗口内被自己静音
// （与旧线「失败释放」同口径）。日志不含 URL 与 SendKey。
func (d *Dispatcher) deliverWebhook(ctx context.Context, row corenotify.DueDelivery) error {
	if d.webhook == nil {
		return d.skipDelivery(ctx, row, skipReasonWebhookNotConfigured)
	}
	// 额度判定 → 发送 → 记账整段串行，理由见 Dispatcher.webhookMu。
	d.webhookMu.Lock()
	defer d.webhookMu.Unlock()
	now := d.clock.Now()
	key := webhookThrottleKey(normalizeThrottleTitle(row.Title), row.Body)
	if !d.webhookThrottle.allow(key, d.webhookCooldown, now) {
		return d.skipDelivery(ctx, row, skipReasonCooldownHit)
	}
	if d.webhookDailyMax > 0 {
		from, to := businessDayWindow(now, d.location)
		used, err := d.ledger.CountSentOnDay(ctx, corenotify.ChannelWebhook, from, to)
		if err != nil {
			// 读库失败不是额度判定结论：释放占位、保留 pending 下一轮再试。
			d.webhookThrottle.release(key)
			d.log.Warn("notify: webhook budget check failed",
				logfield.KeyEvent, "notify.webhook_budget_check_failed",
				logfield.KeyError, err.Error())
			// 读库失败不是额度结论：归还认领，下一轮即可重试。
			d.releaseClaim(ctx, row.ID)
			return err
		}
		if used >= d.webhookDailyMax {
			d.webhookThrottle.release(key)
			return d.skipDelivery(ctx, row, skipReasonBudgetExhausted)
		}
	}
	sendStart := d.clock.Now()
	kind, retryable, err := d.sendWebhook(ctx, row)
	sendResult := deliveryResultSent
	if err != nil {
		sendResult = deliveryResultFailed
	}
	d.observeDelivery(row.Channel, sendResult, d.clock.Now().Sub(sendStart))
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ledgerTimeout)
	defer cancel()
	if err == nil {
		if markErr := d.ledger.MarkSent(writeCtx, row.ID); markErr != nil {
			d.log.Warn("notify: record delivery result failed",
				logfield.KeyEvent, "notify.delivery_result_failed",
				logfield.KeyError, markErr.Error())
			return markErr
		}
		d.log.Info("notify: webhook delivered",
			logfield.KeyEvent, "notify.delivered",
			logfield.KeyKind, string(corenotify.ChannelWebhook))
		return nil
	}
	// 失败释放节流占位：额度单源在账本，无需退还；节流必须释放，
	// 否则一次对端瞬断会把同题告警静音一个窗口。
	d.webhookThrottle.release(key)
	attrs := []any{
		logfield.KeyEvent, "notify.delivery_failed",
		logfield.KeyKind, string(kind),
		logfield.KeyRetryable, retryable,
		logfield.KeyUserID, row.UserID,
	}
	next := d.nextRetry(row.Attempts, retryable)
	if markErr := d.ledger.MarkFailed(writeCtx, row.ID, string(kind), next); markErr != nil {
		attrs = append(attrs, logfield.KeyError, markErr.Error())
		d.log.Warn("notify: webhook delivery failed", attrs...)
		return markErr
	}
	d.log.Warn("notify: webhook delivery failed", attrs...)
	return nil
}

// observeDelivery 把一次投递结果交给观测端口。未装配端口即返回：
// 埋点是旁路，任何情况下不得改变投递返回。
func (d *Dispatcher) observeDelivery(channel corenotify.Channel, result string, dur time.Duration) {
	if d.delivery == nil {
		return
	}
	d.delivery.ObserveDelivery(string(channel), result, dur)
}

// observeSkipped 只在 pending→skipped 真发生转移时记一笔 skipped。
//
// 重复事件命中唯一键返回既有行：行已 skipped（或已终态）时
// MarkSkipped 的 WHERE status='pending' 是空操作，指标不得再 +1——
// 否则 skipped 计数会高于账本。判定只看行当前状态，不看原因词。
func (d *Dispatcher) observeSkipped(channel corenotify.Channel, status string) {
	if status != corenotify.DeliveryStatusPending {
		return
	}
	d.observeDelivery(channel, deliveryResultSkipped, 0)
}

// skipDelivery = skipped 观测 + markSkipped：账本结果与指标结果同源，
// 两处不会漂移。观测先于写账：写失败时指标仍如实记录「未发起发送」。
func (d *Dispatcher) skipDelivery(ctx context.Context, row corenotify.DueDelivery, reason string) error {
	d.observeSkipped(row.Channel, row.Status)
	return d.markSkipped(ctx, row.ID, reason)
}

// releaseClaim 归还一条行的认领，供发送前的瞬时读错误使用。
//
// 认领与发送之间有两处读库（RecipientActive、CountSentOnDay）。读失败
// 不是投递结论，行必须在本轮结束前交还调度，否则它被 claimed_until 藏满
// 一个租约，与「下一轮再试」的 30 秒承诺不符。
// 释放失败只告警：原始读错误更有诊断价值，行最迟一个租约后仍会重投。
func (d *Dispatcher) releaseClaim(ctx context.Context, id string) {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ledgerTimeout)
	defer cancel()
	if err := d.ledger.ReleaseClaim(writeCtx, id); err != nil {
		d.log.Warn("notify: release delivery claim failed",
			logfield.KeyEvent, "notify.release_claim_failed",
			logfield.KeyError, err.Error())
	}
}

// sendWebhook 调一次 webhook 端口。panic 按 KindPanic 记账，panic 值不进日志。
func (d *Dispatcher) sendWebhook(ctx context.Context, row corenotify.DueDelivery) (kind corewebhook.Kind, retryable bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			kind, retryable, err = corewebhook.KindPanic, false, errors.New("notify: webhook sender panicked")
		}
	}()
	sendCtx, cancel := context.WithTimeout(ctx, deliveryTimeout)
	defer cancel()
	if sendErr := d.webhook.Send(sendCtx, corewebhook.Push{
		Title: row.Title, Content: row.Body,
	}); sendErr != nil {
		kind, retryable = corewebhook.Classify(sendErr)
		return kind, retryable, sendErr
	}
	return "", false, nil
}
func (d *Dispatcher) send(ctx context.Context, row corenotify.DueDelivery) (kind coremail.Kind, retryable bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			kind, retryable, err = coremail.KindPanic, false, errors.New("notify: mail sender panicked")
		}
	}()
	sendCtx, cancel := context.WithTimeout(ctx, deliveryTimeout)
	defer cancel()
	if sendErr := d.mail.Send(sendCtx, coremail.Message{
		To:      row.Email,
		Subject: mailSubjectPrefix + row.Title,
		Text:    row.Body + "\n\n" + mailFooter + "\n" + d.serviceFooter + "\n",
	}); sendErr != nil {
		kind, retryable = coremail.Classify(sendErr)
		return kind, retryable, sendErr
	}
	return "", false, nil
}

// adminCopy 返回事件的 title 与 body。文案单源在本文件，业务点不拼文案。
func (d *Dispatcher) adminCopy(ctx context.Context, event corenotify.Event) (string, string, error) {
	switch event.Category {
	case corenotify.CategoryCredentialInvalid:
		masked, err := d.maskedPhone(ctx, event.AccountID)
		if err != nil {
			return "", "", err
		}
		return "账号凭据失效",
			fmt.Sprintf("账号 %s 在 %s 的签到中凭据失效，已移出排期。", masked, event.Day), nil
	case corenotify.CategoryReviewPending:
		masked, err := d.maskedPhone(ctx, event.AccountID)
		if err != nil {
			return "", "", err
		}
		if event.AutoApproved {
			return "账号已自动通过审核", fmt.Sprintf("账号 %s 已自动通过审核。", masked), nil
		}
		return "账号待审核", fmt.Sprintf("账号 %s 已提交审核，请及时处理。", masked), nil
	case corenotify.CategoryCapacityRejected:
		body := fmt.Sprintf("%s 的计划需求 %d、容量 %d，缺口 %d。",
			event.Day, event.Capacity.Demand, event.Capacity.Capacity, event.Capacity.Shortfall)
		if event.Capacity.Binding != "" {
			body += "瓶颈：" + event.Capacity.Binding + "。"
		}
		if event.Capacity.SuggestedWorkers > 0 {
			body += fmt.Sprintf("建议 YIBAN_WORKERS=%d。", event.Capacity.SuggestedWorkers)
		}
		return "容量不足", body, nil
	default:
		return "", "", errs.New(errs.CodeValidation, "unsupported notification category")
	}
}

// maskedPhone 取账号手机号的掩码标签。完整号码不出本函数。
func (d *Dispatcher) maskedPhone(ctx context.Context, accountID string) (string, error) {
	if accountID == "" {
		return "", errs.New(errs.CodeValidation, "notification requires an account")
	}
	phone, err := d.audience.AccountPhone(ctx, accountID)
	if err != nil {
		return "", err
	}
	return mask.MaskPhone(phone), nil
}

// insertWithChannel 在同一事务里写通知与指定渠道的账本行。
// 同一事件第二个渠道再入时，通知行的 (user_id, dedupe_key) 去重键
// 命中已存在行，新渠道的账本行照常经同一条事务路径挂靠。
// 端口未配置（email 无 SMTP、webhook 无出口）时账本立即落 skipped：
// 跳过是显性事实，不留给重试循环空转。
// 返回是否发生了跳过（调用方按每条事件聚合成一条警告）。
func (d *Dispatcher) insertWithChannel(ctx context.Context, insert corenotify.NotificationInsert,
	now time.Time, channel corenotify.Channel) (bool, error) {
	result, err := d.notes.InsertWithPending(ctx, insert, corenotify.DeliveryInsert{
		Channel:     channel,
		NextRetryAt: &now,
	})
	if err != nil {
		return false, err
	}
	switch channel {
	case corenotify.ChannelEmail:
		if d.mail != nil {
			return false, nil
		}
		// 端口未配置的跳过发生在入账时（非 SendDue），观测与账本同源；
		// 重复事件拿到的是既有行，状态判定挡住重复计数。
		d.observeSkipped(channel, result.Delivery.Status)
		if err := d.markSkipped(ctx, result.Delivery.ID, skipReasonSMTPNotConfigured); err != nil {
			return false, err
		}
	case corenotify.ChannelWebhook:
		if d.webhook != nil {
			return false, nil
		}
		d.observeSkipped(channel, result.Delivery.Status)
		if err := d.markSkipped(ctx, result.Delivery.ID, skipReasonWebhookNotConfigured); err != nil {
			return false, err
		}
	default:
		return false, errs.New(errs.CodeValidation, "delivery channel has no ledger path")
	}
	return true, nil
}

// skipInactive 把一条到期行记为 recipient_inactive。
// 日志只记 user_id 与原因：邮箱不进日志。
func (d *Dispatcher) skipInactive(ctx context.Context, row corenotify.DueDelivery) error {
	d.observeSkipped(row.Channel, row.Status)
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ledgerTimeout)
	defer cancel()
	if err := d.markSkipped(writeCtx, row.ID, skipReasonRecipientInactive); err != nil {
		return err
	}
	d.log.Info("notify: delivery skipped for inactive recipient",
		logfield.KeyEvent, "notify.delivery_skipped",
		logfield.KeyReason, skipReasonRecipientInactive,
		logfield.KeyUserID, row.UserID)
	return nil
}

// markSkipped 把一条待投递行记为跳过，并记录失败原因。
func (d *Dispatcher) markSkipped(ctx context.Context, deliveryID, reason string) error {
	if err := d.ledger.MarkSkipped(ctx, deliveryID, reason); err != nil {
		d.log.Warn("notify: record skipped delivery failed",
			logfield.KeyEvent, "notify.delivery_result_failed",
			logfield.KeyReason, reason,
			logfield.KeyError, err.Error())
		return err
	}
	return nil
}

// nextRetry 返回下一次重试时刻；不可重试或重试次数用完返回 nil（落 failed）。
// attempts 是账本里已记录的发送尝试数：0 取 1m，1 取 5m，2 取 30m，3 起落 failed。
// MarkSent 与 MarkFailed 都递增 attempts，skipped 不是尝试、不递增。
func (d *Dispatcher) nextRetry(attempts int, retryable bool) *time.Time {
	if !retryable || attempts < 0 || attempts >= len(deliveryRetryDelays) {
		return nil
	}
	next := d.clock.Now().Add(deliveryRetryDelays[attempts])
	return &next
}

// warnIfDisabled 聚合一条显性警告：SMTP 或 webhook 未配置导致本轮有跳过。
// 两种原因分开成对日志计数，不混淆渠道。
func (d *Dispatcher) warnIfDisabled(skipped int) {
	if skipped == 0 {
		return
	}
	if d.mail == nil {
		d.log.Warn("notify: SMTP is not configured; email deliveries were skipped",
			logfield.KeyEvent, "notify.delivery_skipped",
			logfield.KeyReason, skipReasonSMTPNotConfigured,
			logfield.KeyCount, skipped)
	}
	if d.webhook == nil {
		d.log.Warn("notify: webhook outlet is not configured; webhook deliveries were skipped",
			logfield.KeyEvent, "notify.delivery_skipped",
			logfield.KeyReason, skipReasonWebhookNotConfigured,
			logfield.KeyCount, skipped)
	}
}

// normalizeThrottleTitle 把标题规整成节流键的形态：去 CR/LF、去首尾空白。
// **不**按 32 字截断（P3-18）：出口截断（Server酱 title ≤32）是
// adapters/webhook 的显示约束——custom 出口根本不截；截断曾把
// 32 字前缀相同的两条不同告警折叠成一条，键必须区分。
func normalizeThrottleTitle(title string) string {
	title = strings.ReplaceAll(title, "\r", " ")
	title = strings.ReplaceAll(title, "\n", " ")
	return strings.TrimSpace(title)
}

// webhookThrottleKey 是 webhook 同文节流键（P3-13）：归一化 title 加正文全等。
// 正文携带账号/任务维度（掩码手机号、日次、缺口数字），不同账号的同题
// 告警互不折叠；同事件多订阅者正文相同，仍全局至多一条真发。
func webhookThrottleKey(title, body string) string {
	return title + "\x00" + body
}

// mailThrottleKey 是邮件同题冷却键：收件人 + 归一化 title。
// 邮件按收件人分投递面，正文不进键——同一告警发给两位管理员是两封
// 各得其所的信；折叠只发生在**同一收件人的同题窗口内**。
func mailThrottleKey(row corenotify.DueDelivery) string {
	return row.UserID + "\x00" + normalizeThrottleTitle(row.Title)
}

// businessDayWindow 返回 now 所在业务日的 [起, 止) 时刻窗口：
// 与摘要的业务日 helper 同源（coreclock.BusinessDay），
// 额度计数按「真发成功时刻所在的业务日」归日。
func businessDayWindow(now time.Time, loc *time.Location) (time.Time, time.Time) {
	day := coreclock.BusinessDay(now.In(loc), loc)
	start, err := time.ParseInLocation("2006-01-02", day, loc)
	if err != nil {
		// 词表由 BusinessDay 保证可解析；防御性回退取整日 UTC 窗口。
		return now.Truncate(24 * time.Hour), now.Truncate(24*time.Hour).AddDate(0, 0, 1)
	}
	return start, start.AddDate(0, 0, 1)
}

// enabled 返回一对订阅的有效状态：显式覆盖优先，缺行按默认表。
func enabled(overrides map[Pair]bool, pair Pair) bool {
	if value, ok := overrides[pair]; ok {
		return value
	}
	return Default(pair)
}

// sanitizeCopy 对 title/body 做掩码与截断。落库与发信共用同一份文本。
func sanitizeCopy(title, body string) (string, string) {
	return truncateChars(mask.MaskText(title), maxTitleChars),
		truncateChars(mask.MaskText(body), maxBodyChars)
}

// truncateChars 按字符截断，不按字节：多字节文本截断后必须仍是合法 UTF-8。
func truncateChars(s string, limit int) string {
	if limit <= 0 || utf8.RuneCountInString(s) <= limit {
		return s
	}
	return string([]rune(s)[:limit])
}

// recordError 保留第一条错误，不覆盖已有错误。
func recordError(dst *error, err error) {
	if err != nil && *dst == nil {
		*dst = err
	}
}

// Start 起重试循环，返回停止函数。启动即跑一轮，之后每 DeliveryInterval 一轮。
// 单轮失败只记日志：投递失败不该挡住签到或计划构建。
func Start(ctx context.Context, d *Dispatcher, logger *slog.Logger) func() {
	log := logger
	if log == nil {
		log = slog.Default()
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(DeliveryInterval)
		defer ticker.Stop()
		for {
			if err := d.SendDue(runCtx); err != nil {
				log.Warn("notify: delivery round failed", logfield.KeyError, err.Error())
			}
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			cancel()
			select {
			case <-done:
			case <-time.After(deliveryStopTimeout):
				log.Warn("notify: delivery loop did not stop in time")
			}
		})
	}
}
