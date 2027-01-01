// Package config 是读取环境变量的唯一位置。
//
// # 功能
// 读取、校验并定型启动配置：环境名、监听地址、数据库 DSN、时区、
// 不安全 cookie 开关、哈希 pepper、凭据加密钥。
// 本包**不**连库、**不**启动服务、**不**读命令行参数。
//
// # 归属
// adapters 层设施包。cmd/server 调 Load；
// 测试用 LoadFrom 注入 map，不改进程环境。
//
// # 复用
// Source、Env、Config、Load、LoadFrom。
//
// # 口径
// 环境名是闭集，未知值即启动错误。
// YIBAN_HASH_PEPPER 至少 16 字符；production 拒绝不安全 cookie。
// YIBAN_CREDENTIAL_KEY 是 32 字节的 base64，形状错即启动错误。
// 无数据库启动必须显式：YIBAN_DATABASE_URL 为空时只有
// YIBAN_ALLOW_NO_DB=1 才放行（development/test/staging）；
// production 既要求 DSN，也拒绝 YIBAN_ALLOW_NO_DB。
// 非回环监听必须显式声明 YIBAN_EDGE_MODE（proxy-tls/tunnel/vpn）；
// 未声明（auto）即启动错误，除非只在 development/test 用 plain-http-dev。
// 缺省值与域的唯一登记处是嵌入名册 internal/configdata/registry.json，
// registry_parity_test 双向钉住代码与名册。
// 打开重置邮件投递（YIBAN_RESET_MAIL_ENABLE）时，YIBAN_PUBLIC_BASE_URL
// 必须是显式设置的公网地址：缺省值指向本机回环，收件人点开就是死链，
// 故启动即失败。YIBAN_MAIL_ENABLE 不参与本判定：它只服务旧通知线。
package config

import (
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	coreedge "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/edge"
	coremail "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/mail"
	corerate "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/rate"
)

// Source 是环境抽象。测试传入 map 实现。
type Source interface {
	Lookup(key string) (string, bool)
}

// EnumeratedSource 是能枚举全部键值对的 Source。
// 进程环境天然支持；doctor 的「未登记键」体检需要枚举面。
type EnumeratedSource interface {
	Source
	// Environ 返回全部键值对，形状同 os.Environ()（KEY=VALUE）。
	Environ() []string
}

// Env 读取进程环境。
type Env struct{}

// Lookup 实现 Source。
func (Env) Lookup(key string) (string, bool) { return os.LookupEnv(key) }

// Environ 实现 EnumeratedSource。
func (Env) Environ() []string { return os.Environ() }

// PrefixedKeys 返回 src 里以 prefix 开头的键名，**不含值**。
// doctor 的「未登记键」体检用它枚举 YIBAN_*；枚举语义只住在 config，
// 枚举结果永不携带值，敏感值不出本包。
func PrefixedKeys(src EnumeratedSource, prefix string) []string {
	var keys []string
	for _, kv := range src.Environ() {
		name, _, ok := strings.Cut(kv, "=")
		if ok && strings.HasPrefix(name, prefix) {
			keys = append(keys, name)
		}
	}
	sort.Strings(keys)
	return keys
}

// Config 是定型后的运行时配置。
//
// 两把密钥用途不同，轮换后果也不同：
//   - YIBAN_HASH_PEPPER 派生 IP 与 User-Agent 摘要，并派生审计链钥。
//     轮换即审计链断：旧行无法再校验，需要一次迁移口径。
//   - YIBAN_CREDENTIAL_KEY 直接用于凭据的 AES-256-GCM。
//     当前为单密钥，不支持轮换：更换密钥会使已存凭据全部不可解密
//     （多 kid 重加密未实现）。mail.pass 复用同一把钥。
//     凭据钥**不**从 pepper 派生：否则轮换 pepper 就是数据丢失。
type Config struct {
	Env      string
	HTTPAddr string
	// EdgeMode 是部署形态（YIBAN_EDGE_MODE），与 HTTPAddr 一起决定
	// 是否允许明文暴露。闭集见 core/edge；缺省 auto 在非回环地址上拒绝启动。
	EdgeMode        string
	DatabaseURL     string
	Timezone        string
	InsecureCookies bool
	// HashPepper 是 IP 与 User-Agent 摘要的 HMAC 密钥，
	// 也是审计链钥的派生源。
	// **必填**：缺少它的部署会静默丢掉滥用线索。
	HashPepper []byte
	// CredentialKey 是凭据加密钥，解码后 32 字节。
	// **必填**：缺少它的部署无法加密新凭据。
	CredentialKey []byte

	// 以下为调度面参数。缺省值与域见嵌入名册 internal/configdata/registry.json；
	// 两侧相等由 registry_parity_test 钉住。越界即启动错误，不静默夹取。
	Workers          int
	AvgAttempt       time.Duration
	EgressRate       float64
	EdgeFront        time.Duration
	EdgeBack         time.Duration
	AllowTimePref    bool
	TimePrefCooldown time.Duration
	// TaskLease 是执行任务的租约时长。过期的 running 由回收器放回队列。
	TaskLease time.Duration
	// ReclaimGrace 是回收过期租约后的冷却：回收落点 = now + ReclaimGrace。
	// 0 表示回收即可重领（旧行为）。
	ReclaimGrace time.Duration
	// AttemptBudget 是一次真实尝试（发现＋提交）的总截止时间。
	// 0 表示按租约派生（装配层取 0.8×TaskLease）；显式值必须小于 TaskLease，
	// 否则预算还没到期租约就先失效，回收器会在持有者仍活着时把行放回队列。
	AttemptBudget time.Duration
	// SubmitReconcileCooldown 是未确认提交的对账冷却：发现面显示未签后
	// 至少等待这么久才允许重发一次（YIBAN_TASK_SUBMIT_RECONCILE_COOLDOWN_SEC）。
	SubmitReconcileCooldown time.Duration

	// PhotoDir 是图片 blob 存储根目录。
	PhotoDir string
	// AuditAnchorFile 是库外审计锚点文件路径。
	// 空表示未配置：巡检端点不做锚点比对，行为与引入锚点前相同。
	// 非空时服务进程只读该文件；写锚点由 `yiban-cli audit anchor` 负责。
	AuditAnchorFile string
	// PhotoCrop 开启用户照片上传前的随机安全裁切（每边 0–10%）。
	// 缺省关闭：上传不做裁切，审计 detail 的四边比例记 0。
	PhotoCrop bool
	// UIDir 是前端构建产物目录（含 index.html）。
	// 空表示只提供 API；非空时服务端同时托管页面与深链。
	UIDir string
	// DocsDir 是合规文档目录（CHANGELOG.md、USER_AGREEMENT.md、PRIVACY_POLICY.md）。
	// 空表示未提供文档：更新日志与协议页回退到内置文案，不报错。
	DocsDir string

	// OfficialDomains 是官方站点域名表（逗号分隔，可空）。
	// 用途是公开声明与防钓鱼展示：空时声明端点回空列表、邮件页脚省略
	// 官方站点行，并在启动日志留一条 WARN。展示值，不做 DNS 校验。
	OfficialDomains []string
	// ReportContact 是举报联系方式文本（可空）。
	// 随公开声明端点回显；运营联系渠道，不得放凭据。
	ReportContact string
	// ServiceFree 是免费声明开关（缺省为真）。
	// 只决定声明端点的 free 字段；邮件与公告的防诈文案是固定文本，
	// 不随本值改写——关掉它不等于允许收费。
	ServiceFree bool

	// 入站限流面。默认开启；阈值与域见嵌入名册。
	RateLimitEnabled  bool
	RateIPPerMin      int
	RateIPBurst       int
	RateAccountPerMin int
	RateAccountBurst  int
	// RateCreate* 是建号路径的每 IP 桶，独立于通用 IP 桶，阈值更紧。
	RateCreatePerMin int
	RateCreateBurst  int
	// RateExport* 是导出端点（审计与任务 CSV）的每 IP 桶，独立且更紧。
	RateExportPerMin int
	RateExportBurst  int
	// TrustedProxies 是可信代理 CIDR 表（逗号分隔）。
	// 空表示不信任任何 X-Forwarded-For。
	TrustedProxies string
	// MetricsAllowedCIDRs 是 /metrics 允许来源网段（逗号分隔 CIDR）。
	// 未设置时回退缺省（回环 + RFC1918 + 链路本地 + ULA）；
	// 显式设置为空/纯空白时为空列表，语义是全部拒绝（fail-closed）。
	MetricsAllowedCIDRs string
	// KDFConcurrency 是口令哈希的进程级并发上限。
	KDFConcurrency int

	// ResetMailEnabled 是 Go 侧重置邮件投递总开关（YIBAN_RESET_MAIL_ENABLE）。
	// 关闭时令牌照常生成，但投递跳过，并留一条显性日志。
	// **不读** YIBAN_MAIL_ENABLE：那个键只服务旧通知线，两边独立启停。
	ResetMailEnabled bool
	// MailHost、MailPort 是 SMTP 服务器。
	MailHost string
	MailPort int
	// MailUser、MailPass 是 AUTH PLAIN 凭据。两者同时为空表示不做认证。
	// Pass 是敏感值：不得出现在日志、审计与错误文本里。
	MailUser string
	MailPass string
	// MailFrom 是发件地址；空时用 MailUser。
	MailFrom string
	// MailTLSMode 取 core/mail 的模式常量之一。
	MailTLSMode string
	// PublicBaseURL 是邮件里重置链接的基址（绝对 http(s) URL，无尾斜杠）。
	// 打开重置邮件投递时它必须是显式设置的公网地址（见 publicBaseURLProblem）。
	PublicBaseURL string
	// MailTLSConfig 仅测试注入：非 nil 时替代系统根证书校验 SMTP 服务器。
	// 生产恒为 nil。它**不**来自环境变量：部署面不提供"关闭证书校验"的开关。
	MailTLSConfig *tls.Config

	// WebhookEnable 是 webhook 推送渠道总开关（YIBAN_WEBHOOK_ENABLE）。
	// 关闭时通知的 webhook 账本行落 skipped(webhook_not_configured)。
	WebhookEnable bool
	// WebhookType 是出口类型（serverchan/custom）。
	WebhookType string
	// WebhookSecret 是出口凭据：serverchan 传 SendKey，custom 传完整
	// webhook URL。敏感值：不得出现在日志、审计与错误文本里。
	WebhookSecret string
	// WebhookCooldownSec 是同题节流窗口秒数（0=不节流）。
	WebhookCooldownSec int
	// WebhookDailyMax 是推送日额度（0=不限额）。
	WebhookDailyMax int

	// TurnstileSiteKey 是 Cloudflare Turnstile 的站点密钥（公开值，
	// 随注册状态回给前端）；空表示未配置人机验证。
	TurnstileSiteKey string
	// TurnstileSecret 是 siteverify 的服务端私钥。敏感值：不得出现在
	// 日志、审计与错误文本里。
	TurnstileSecret string
	// TurnstileExpectedHostname 是可选的主机名绑定：非空时 siteverify
	// 回执的 hostname 必须与它相等（忽略大小写）。空表示不校验。
	TurnstileExpectedHostname string
	// TurnstileExpectedAction 是可选的 action 绑定：非空时回执的 action
	// 必须与它逐字节相等（区分大小写）。空表示不校验。
	TurnstileExpectedAction string
	// TurnstileMode 是定型后的档位，只取 TurnstileModeOff/Log/On。
	// 输入键另接受 auto：两把密钥齐备即 on，否则 off。
	TurnstileMode string

	// EmailDomainAllowlist 是注册邮箱域名白名单（逗号分隔，精确匹配）。
	// 非空即白名单制：只有名单内域名可注册，内置一次性域名表不再参与；
	// 空则回落黑名单制（内置表 + EmailDomainBlocklistExtra，祖先域匹配）。
	EmailDomainAllowlist string
	// EmailDomainBlocklistExtra 是追加到内置一次性域名黑名单的域名表
	// （逗号分隔）。与内置表合并，不替换。
	EmailDomainBlocklistExtra string
	// EmailDomainRegisterLimit 是同一邮箱域名滑动窗口内成功注册的上限。
	// 0 = 不限。只计注册成功的账号，失败的占坑会释放。
	// 默认 20：跨 IP 兜底，避免少数假注册占满公共邮箱域。
	EmailDomainRegisterLimit int
	// EmailDomainRegisterWindowSec 是域限流窗口秒数，仅在上限 > 0 时有意义。
	EmailDomainRegisterWindowSec int
	// RegisterIPLimit 是公开注册路径每客户端 IP 的滑动窗口上限。
	// 默认 5/10 分钟（沿用旧栈生产实测值）；0 = 关闭该桶。
	RegisterIPLimit int
	// RegisterIPWindowSec 是公开注册每 IP 桶的窗口秒数，仅在上限 > 0 时有意义。
	RegisterIPWindowSec int
}

// Turnstile 档位。auto 只在输入侧存在，定型后不会是 auto。
const (
	// TurnstileModeOff 关闭人机验证：注册请求里的令牌被忽略。
	TurnstileModeOff = "off"
	// TurnstileModeLog 只校验并记日志，不拦注册：用于灰测通过率。
	TurnstileModeLog = "log"
	// TurnstileModeOn 强制校验：令牌缺失或无效即拒绝注册。
	TurnstileModeOn = "on"
)

// knownEnvs 是闭集。
// 未知值即启动错误：像 "prod" 这样的笔误，
// **不得静默选中开发用 cookie 名**。
var knownEnvs = map[string]bool{
	"development": true,
	"test":        true,
	"staging":     true,
	"production":  true,
}

// DefaultMetricsAllowedCIDRs 是 YIBAN_METRICS_ALLOWED_CIDRS 未设置时的缺省白名单：
// 回环（v4/v6）、RFC1918、IPv4 链路本地、IPv6 ULA 与链路本地。
// 反代/Tunnel 片段拒绝 /metrics 是主控；应用层网段白名单是纵深。
const DefaultMetricsAllowedCIDRs = "127.0.0.0/8,::1/128,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,169.254.0.0/16,fc00::/7,fe80::/10"

// DefaultTimezone 是 YIBAN_TZ 未设置时的缺省时区。
// doctor 的时区体检与 LoadFrom 共用本常量，口径只有一份。
const DefaultTimezone = "Asia/Shanghai"

// DefaultHTTPAddr 是 YIBAN_HTTP_ADDR 未设置时的缺省监听地址。
// 只绑回环：暴露需显式改。doctor 的端口体检与 healthcheck 子命令共用本常量。
const DefaultHTTPAddr = "127.0.0.1:47183"

// DefaultPhotoDir 是 YIBAN_PHOTO_DIR 未设置时的缺省存储根。
// doctor 的文件系统面体检共用本常量。
const DefaultPhotoDir = "data/photos"

// DefaultPublicBaseURL 是 YIBAN_PUBLIC_BASE_URL 未设置时的缺省基址。
// 取本机回环监听地址：开发态下邮件链接指向本进程。
// **只服务开发态**：打开 YIBAN_RESET_MAIL_ENABLE 时该缺省值即启动错误
// （见 publicBaseURLProblem）。
const DefaultPublicBaseURL = "http://127.0.0.1:47183"

// DefaultSubmitReconcileCooldownSec 是 YIBAN_TASK_SUBMIT_RECONCILE_COOLDOWN_SEC
// 未设置时的缺省冷却秒数。配置读取与调度实验共用本常量，避免实验另写魔法数。
const DefaultSubmitReconcileCooldownSec = 60

// mailTLSModes 是 YIBAN_MAIL_TLS_MODE 的闭集。
// 唯一定义点在 core/mail：适配器的解析与名册的域读同一组常量。
var mailTLSModes = coremail.TLSModes()

// webhookTypes 是 YIBAN_WEBHOOK_TYPE 的闭集：serverchan 与 custom
// 是 webhook 渠道的两条出口，与 adapters/webhook 的出口词表同源。
var webhookTypes = []string{"serverchan", "custom"}

// turnstileModes 是 YIBAN_TURNSTILE_MODE 的闭集。
// 含 auto 这一输入专有值：定型函数把它解析成 off 或 on。
var turnstileModes = []string{"auto", TurnstileModeOff, TurnstileModeLog, TurnstileModeOn}

// keySpec 是名册对照测试看到的读取规格视图。
// domain 为 nil 表示名册不登记数值域；enum 非空表示名册登记字符串闭集。
// fallback 的类型就是键的类型。
type keySpec struct {
	key      string
	fallback any
	domain   []float64
	enum     []string
}

// intKey 是整数配置键的读取规格。
type intKey struct {
	key      string
	fallback int
	min, max int
}

func (k intKey) read(src Source) (int, error) {
	return getInt(src, k.key, k.fallback, k.min, k.max)
}

func (k intKey) spec() keySpec {
	return keySpec{
		key:      k.key,
		fallback: k.fallback,
		domain:   []float64{float64(k.min), float64(k.max)},
	}
}

// floatKey 是浮点配置键的读取规格。
type floatKey struct {
	key      string
	fallback float64
	min, max float64
}

func (k floatKey) read(src Source) (float64, error) {
	return getFloat(src, k.key, k.fallback, k.min, k.max)
}

func (k floatKey) spec() keySpec {
	return keySpec{
		key:      k.key,
		fallback: k.fallback,
		domain:   []float64{k.min, k.max},
	}
}

// boolKey 是布尔配置键的读取规格。
type boolKey struct {
	key      string
	fallback bool
}

func (k boolKey) read(src Source) (bool, error) {
	return getBool(src, k.key, k.fallback)
}

func (k boolKey) spec() keySpec {
	return keySpec{key: k.key, fallback: k.fallback}
}

// stringKey 是字符串配置键的读取规格。
type stringKey struct {
	key      string
	fallback string
}

func (k stringKey) read(src Source) string {
	return get(src, k.key, k.fallback)
}

func (k stringKey) spec() keySpec {
	return keySpec{key: k.key, fallback: k.fallback}
}

// enumKey 是字符串闭集配置键的读取规格。
// 域（allowed）是名册对照的字符串闭集；越界即读取错误，不静默落回缺省。
type enumKey struct {
	key      string
	fallback string
	allowed  []string
}

func (k enumKey) read(src Source) (string, error) {
	value := strings.ToLower(strings.TrimSpace(get(src, k.key, k.fallback)))
	for _, allowed := range k.allowed {
		if value == allowed {
			return value, nil
		}
	}
	return "", fmt.Errorf("config: %s must be one of %s", k.key, strings.Join(k.allowed, ", "))
}

func (k enumKey) spec() keySpec {
	return keySpec{key: k.key, fallback: k.fallback, enum: k.allowed}
}

// 读取规格表：缺省与域在代码里只出现一次。
// LoadFrom 逐键取规格读取；registry_parity_test 用同一张表对嵌入名册。
// 浮点键的域取 core/rate 的常量，不在本包复写 0.2/4.0。
var (
	keyAllowNoDB        = boolKey{"YIBAN_ALLOW_NO_DB", false}
	keyWorkers          = intKey{"YIBAN_WORKERS", 4, 1, 64}
	keyAvgAttemptSec    = intKey{"YIBAN_AVG_ATTEMPT_SEC", 3, 1, 300}
	keyWindowEdgeFront  = intKey{"YIBAN_WINDOW_EDGE_FRONT_SEC", 60, 0, 300}
	keyWindowEdgeBack   = intKey{"YIBAN_WINDOW_EDGE_BACK_SEC", 60, 0, 300}
	keyTimePrefCooldown = intKey{"YIBAN_TIME_PREF_COOLDOWN_SEC", 30, 0, 3600}
	keyTaskLeaseSec     = intKey{"YIBAN_TASK_LEASE_SEC", 120, 30, 3600}
	// 回收冷却：租约到期后先等一段再重领（见 pg.ScheduleRepo.WithReclaimGrace）。
	keyReclaimGraceSec = intKey{"YIBAN_RECLAIM_GRACE_SEC", 60, 0, 3600}
	// 一次尝试的总截止时间：0 表示按 0.8×租约派生（见 assembly.workerAttemptBudget），
	// 不是"不设限"——派生值永远小于租约，这是默认开启的行为收紧。
	keyAttemptBudgetSec = intKey{"YIBAN_ATTEMPT_BUDGET_SEC", 0, 0, 3600}
	// 未确认提交的对账冷却：发现未签且未到冷却则只等待不重发。
	keySubmitReconcileCooldownSec = intKey{"YIBAN_TASK_SUBMIT_RECONCILE_COOLDOWN_SEC", DefaultSubmitReconcileCooldownSec, 0, 3600}
	keyEgressRate                 = floatKey{"YIBAN_EGRESS_RATE", corerate.DefaultRate, corerate.RateMin, corerate.RateMax}
	keyAllowTimePref              = boolKey{"YIBAN_ALLOW_TIME_PREF", false}
	keyHTTPAddr                   = stringKey{"YIBAN_HTTP_ADDR", DefaultHTTPAddr}
	keyEdgeMode                   = enumKey{"YIBAN_EDGE_MODE", coreedge.ModeAuto, coreedge.Modes()}
	keyTimezone                   = stringKey{"YIBAN_TZ", DefaultTimezone}
	keyPhotoDir                   = stringKey{"YIBAN_PHOTO_DIR", DefaultPhotoDir}
	keyAuditAnchorFile            = stringKey{"YIBAN_AUDIT_ANCHOR_FILE", ""}
	keyPhotoCropEnabled           = boolKey{"YIBAN_PHOTO_CROP_ENABLE", false}
	keyUIDir                      = stringKey{"YIBAN_UI_DIR", ""}
	keyDocsDir                    = stringKey{"YIBAN_DOCS_DIR", ""}
	keyDatabaseURL                = stringKey{"YIBAN_DATABASE_URL", ""}

	keyResetMailEnabled = boolKey{"YIBAN_RESET_MAIL_ENABLE", false}
	keyMailHost         = stringKey{"YIBAN_MAIL_SMTP_HOST", "smtp.qq.com"}
	keyMailPort         = intKey{"YIBAN_MAIL_SMTP_PORT", 465, 1, 65535}
	keyMailUser         = stringKey{"YIBAN_MAIL_USER", ""}
	keyMailPass         = stringKey{"YIBAN_MAIL_PASS", ""}
	keyMailFrom         = stringKey{"YIBAN_MAIL_FROM", ""}
	keyMailTLSMode      = enumKey{"YIBAN_MAIL_TLS_MODE", "auto", mailTLSModes}
	keyPublicBaseURL    = stringKey{"YIBAN_PUBLIC_BASE_URL", DefaultPublicBaseURL}

	// 公开声明面三键：域名表与联系方式可空（空是合法部署形态，只留 WARN），
	// 免费声明缺省为真。全部是非敏感的公开值。
	keyOfficialDomains = stringKey{"YIBAN_OFFICIAL_DOMAINS", ""}
	keyReportContact   = stringKey{"YIBAN_REPORT_CONTACT", ""}
	keyServiceFree     = boolKey{"YIBAN_SERVICE_FREE", true}

	// webhook 推送（serverchan/custom）五键：旧线 YIBAN_NOTIFY_* 不迁移。
	keyWebhookEnable      = boolKey{"YIBAN_WEBHOOK_ENABLE", false}
	keyWebhookType        = enumKey{"YIBAN_WEBHOOK_TYPE", "serverchan", webhookTypes}
	keyWebhookSecret      = stringKey{"YIBAN_WEBHOOK_SECRET", ""}
	keyWebhookCooldownSec = intKey{"YIBAN_WEBHOOK_COOLDOWN_SEC", 60, 0, 86400}
	keyWebhookDailyMax    = intKey{"YIBAN_WEBHOOK_DAILY_MAX", 5, 0, 1000}

	keyRateLimitEnabled  = boolKey{"YIBAN_RATE_LIMIT_ENABLE", true}
	keyRateIPPerMin      = intKey{"YIBAN_RATE_IP_PER_MIN", 60, 1, 6000}
	keyRateIPBurst       = intKey{"YIBAN_RATE_IP_BURST", 20, 1, 6000}
	keyRateAccountPerMin = intKey{"YIBAN_RATE_ACCOUNT_PER_MIN", 10, 1, 600}
	keyRateAccountBurst  = intKey{"YIBAN_RATE_ACCOUNT_BURST", 5, 1, 600}
	keyRateCreatePerMin  = intKey{"YIBAN_RATE_CREATE_PER_MIN", 10, 1, 600}
	keyRateCreateBurst   = intKey{"YIBAN_RATE_CREATE_BURST", 5, 1, 600}
	keyRateExportPerMin  = intKey{"YIBAN_RATE_EXPORT_PER_MIN", 6, 1, 600}
	keyRateExportBurst   = intKey{"YIBAN_RATE_EXPORT_BURST", 2, 1, 600}
	keyTrustedProxies    = stringKey{"YIBAN_TRUSTED_PROXIES", ""}
	// /metrics 来源网段白名单：空串=全部拒绝，解析失败即启动错误。
	keyMetricsAllowedCIDRs = stringKey{"YIBAN_METRICS_ALLOWED_CIDRS", DefaultMetricsAllowedCIDRs}
	keyKDFConcurrency      = intKey{"YIBAN_KDF_CONCURRENCY", 4, 1, 64}

	// 人机验证键。站点密钥是公开值；私钥只在服务端使用；
	// 两个 EXPECTED_* 是可选的令牌绑定期望，空表示不校验该维度。
	keyTurnstileSiteKey          = stringKey{"YIBAN_TURNSTILE_SITE_KEY", ""}
	keyTurnstileSecret           = stringKey{"YIBAN_TURNSTILE_SECRET", ""}
	keyTurnstileExpectedHostname = stringKey{"YIBAN_TURNSTILE_EXPECTED_HOSTNAME", ""}
	keyTurnstileExpectedAction   = stringKey{"YIBAN_TURNSTILE_EXPECTED_ACTION", ""}
	keyTurnstileMode             = enumKey{"YIBAN_TURNSTILE_MODE", "auto", turnstileModes}

	// 注册邮箱域名策略键。两个表键是逗号分隔的可空列表：ALLOWLIST 非空即
	// 白名单制（优先于黑名单）；BLOCKLIST_EXTRA 与内置一次性域名表合并。
	// 域限流上限 0=不限；窗口秒数只在上限>0 时有意义。
	keyEmailDomainAllowlist      = stringKey{"YIBAN_EMAIL_DOMAIN_ALLOWLIST", ""}
	keyEmailDomainBlocklistExtra = stringKey{"YIBAN_EMAIL_DOMAIN_BLOCKLIST_EXTRA", ""}
	keyEmailDomainRegisterLimit  = intKey{"YIBAN_EMAIL_DOMAIN_REGISTER_LIMIT", 20, 0, 1000}
	keyEmailDomainRegisterWindow = intKey{"YIBAN_EMAIL_DOMAIN_REGISTER_WINDOW_SEC", 600, 60, 86400}

	// 公开注册每 IP 桶：与域名桶分工——每 IP 桶挡住单一来源刷注册，
	// 域名桶是跨 IP 兜底。默认 5 次/10 分钟沿用旧栈生产实测值。
	keyRegisterIPLimit  = intKey{"YIBAN_REGISTER_IP_LIMIT", 5, 0, 1000}
	keyRegisterIPWindow = intKey{"YIBAN_REGISTER_IP_WINDOW_SEC", 600, 60, 86400}
)

// configSpecs 汇总静态缺省/域的读取规格。
// 新增读取点必须同批进本表：TestEveryConfigReadHasRegistryComparison 扫 config.go
// 的键字面量，表外出现即红。
func configSpecs() []keySpec {
	return []keySpec{
		keyAllowNoDB.spec(),
		keyWorkers.spec(),
		keyAvgAttemptSec.spec(),
		keyWindowEdgeFront.spec(),
		keyWindowEdgeBack.spec(),
		keyTimePrefCooldown.spec(),
		keyTaskLeaseSec.spec(),
		keyReclaimGraceSec.spec(),
		keyAttemptBudgetSec.spec(),
		keySubmitReconcileCooldownSec.spec(),
		keyEgressRate.spec(),
		keyAllowTimePref.spec(),
		keyHTTPAddr.spec(),
		keyEdgeMode.spec(),
		keyTimezone.spec(),
		keyPhotoDir.spec(),
		keyAuditAnchorFile.spec(),
		keyPhotoCropEnabled.spec(),
		keyUIDir.spec(),
		keyDocsDir.spec(),
		keyDatabaseURL.spec(),
		keyResetMailEnabled.spec(),
		keyMailHost.spec(),
		keyMailPort.spec(),
		keyMailUser.spec(),
		keyMailPass.spec(),
		keyMailFrom.spec(),
		keyMailTLSMode.spec(),
		keyPublicBaseURL.spec(),
		keyOfficialDomains.spec(),
		keyReportContact.spec(),
		keyServiceFree.spec(),
		keyWebhookEnable.spec(),
		keyWebhookType.spec(),
		keyWebhookSecret.spec(),
		keyWebhookCooldownSec.spec(),
		keyWebhookDailyMax.spec(),
		keyRateLimitEnabled.spec(),
		keyRateIPPerMin.spec(),
		keyRateIPBurst.spec(),
		keyRateAccountPerMin.spec(),
		keyRateAccountBurst.spec(),
		keyRateCreatePerMin.spec(),
		keyRateCreateBurst.spec(),
		keyRateExportPerMin.spec(),
		keyRateExportBurst.spec(),
		keyTrustedProxies.spec(),
		keyMetricsAllowedCIDRs.spec(),
		keyKDFConcurrency.spec(),
		keyTurnstileSiteKey.spec(),
		keyTurnstileSecret.spec(),
		keyTurnstileExpectedHostname.spec(),
		keyTurnstileExpectedAction.spec(),
		keyTurnstileMode.spec(),
		keyEmailDomainAllowlist.spec(),
		keyEmailDomainBlocklistExtra.spec(),
		keyEmailDomainRegisterLimit.spec(),
		keyEmailDomainRegisterWindow.spec(),
		keyRegisterIPLimit.spec(),
		keyRegisterIPWindow.spec(),
	}
}

// sensitiveKeys 是代码判定为敏感、永不以原值出包的键。
//
// 名册的 sensitive 标记必须与之逐键一致：设置页的掩码完全由名册驱动，
// 名册漏标一个键就会把密钥或含口令的 DSN 原文回显给管理员。
// 本表与 registry_parity_test 的 TestRegistrySensitiveMatchesCode 互为判据：
// 只改一侧即红。
var sensitiveKeys = []string{
	"YIBAN_DATABASE_URL",
	"YIBAN_HASH_PEPPER",
	"YIBAN_CREDENTIAL_KEY",
	"YIBAN_MAIL_USER",
	"YIBAN_MAIL_PASS",
	"YIBAN_MAIL_FROM",
	"YIBAN_WEBHOOK_SECRET",
	"YIBAN_TURNSTILE_SECRET",
}

// Load 读取进程环境。
func Load() (*Config, error) { return LoadFrom(Env{}) }

// LoadFrom 从 src 读取。它**从不**自行读进程环境。
func LoadFrom(src Source) (*Config, error) {
	if src == nil {
		return nil, errors.New("config: nil source")
	}
	rawEnv, ok := src.Lookup("YIBAN_ENV")
	env := strings.TrimSpace(rawEnv)
	if !ok || env == "" {
		return nil, errors.New("config: YIBAN_ENV is required (development, test, staging or production)")
	}
	if !knownEnvs[env] {
		return nil, fmt.Errorf("config: unknown YIBAN_ENV %q (want development, test, staging or production)", env)
	}
	cfg := &Config{
		Env:         env,
		HTTPAddr:    keyHTTPAddr.read(src),
		DatabaseURL: strings.TrimSpace(keyDatabaseURL.read(src)),
		Timezone:    keyTimezone.read(src),
		// 本地 HTTP 无法设置 Secure cookie，
		// 故无前缀名只在 development 与 test 下作为默认。
		InsecureCookies: env == "development" || env == "test",
	}
	if raw, ok := src.Lookup("YIBAN_INSECURE_COOKIES"); ok && raw != "" {
		flag, err := strconv.ParseBool(raw)
		if err != nil {
			return nil, fmt.Errorf("config: YIBAN_INSECURE_COOKIES must be a boolean: %w", err)
		}
		cfg.InsecureCookies = flag
	}
	if env == "production" && cfg.InsecureCookies {
		return nil, errors.New("config: production refuses insecure cookies")
	}
	// 边缘形态：非回环监听必须显式声明前置 TLS/Tunnel/VPN。
	// 闭集读取先报键形状；暴露判据再 fail-closed，缺省 auto 不把公网明文当合法。
	edgeMode, err := keyEdgeMode.read(src)
	if err != nil {
		return nil, err
	}
	cfg.EdgeMode = edgeMode
	if verdict := coreedge.Judge(cfg.HTTPAddr, cfg.EdgeMode, env); !verdict.Allowed {
		return nil, fmt.Errorf(
			"config: refusing plaintext edge exposure: YIBAN_HTTP_ADDR=%q with YIBAN_EDGE_MODE=%q (%s); "+
				"listen on 127.0.0.1, or declare proxy-tls, tunnel or vpn (TLS/VPN must terminate in front); "+
				"plain-http-dev is only allowed in development and test",
			cfg.HTTPAddr, verdict.Mode, verdict.Reason)
	}
	rawPepper, pepperSet := src.Lookup("YIBAN_HASH_PEPPER")
	if !pepperSet || len(strings.TrimSpace(rawPepper)) < 16 {
		return nil, errors.New("config: YIBAN_HASH_PEPPER is required (at least 16 characters)")
	}
	cfg.HashPepper = []byte(strings.TrimSpace(rawPepper))

	// 凭据钥是独立配置项，不从 pepper 派生。
	// 只用标准 base64：两种编码都接受会让同一文本有两种解码结果。
	rawKey, keySet := src.Lookup("YIBAN_CREDENTIAL_KEY")
	if !keySet {
		return nil, errors.New("config: YIBAN_CREDENTIAL_KEY is required (base64 of 32 bytes)")
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(rawKey))
	if err != nil {
		return nil, errors.New("config: YIBAN_CREDENTIAL_KEY must be valid base64")
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("config: YIBAN_CREDENTIAL_KEY must decode to 32 bytes, got %d", len(key))
	}
	cfg.CredentialKey = key

	// 调度参数：名册登记的域名在启动时校验。
	// 非法值必须失败：静默夹取会让容量与限速口径悄悄改变。
	if cfg.Workers, err = keyWorkers.read(src); err != nil {
		return nil, err
	}
	avg, err := keyAvgAttemptSec.read(src)
	if err != nil {
		return nil, err
	}
	cfg.AvgAttempt = time.Duration(avg) * time.Second
	if cfg.EgressRate, err = keyEgressRate.read(src); err != nil {
		return nil, err
	}
	edgeFront, err := keyWindowEdgeFront.read(src)
	if err != nil {
		return nil, err
	}
	cfg.EdgeFront = time.Duration(edgeFront) * time.Second
	edgeBack, err := keyWindowEdgeBack.read(src)
	if err != nil {
		return nil, err
	}
	cfg.EdgeBack = time.Duration(edgeBack) * time.Second
	if cfg.AllowTimePref, err = keyAllowTimePref.read(src); err != nil {
		return nil, err
	}
	cooldown, err := keyTimePrefCooldown.read(src)
	if err != nil {
		return nil, err
	}
	cfg.TimePrefCooldown = time.Duration(cooldown) * time.Second
	lease, err := keyTaskLeaseSec.read(src)
	if err != nil {
		return nil, err
	}
	cfg.TaskLease = time.Duration(lease) * time.Second
	grace, err := keyReclaimGraceSec.read(src)
	if err != nil {
		return nil, err
	}
	cfg.ReclaimGrace = time.Duration(grace) * time.Second
	budget, err := keyAttemptBudgetSec.read(src)
	if err != nil {
		return nil, err
	}
	cfg.AttemptBudget = time.Duration(budget) * time.Second
	// 显式预算必须落在租约之内：预算晚于租约到期，等于没有预算——
	// 回收器会在持有者还在跑的时候把行放回队列，同账号双跑照旧。
	// 0 不是"不设限"：装配层按 0.8×租约派生，派生值自然满足这条校验。
	// 运行面还会按认领租约的剩余时间再次封顶（worker.effectiveAttemptBudget）。
	if cfg.AttemptBudget > 0 && cfg.AttemptBudget >= cfg.TaskLease {
		return nil, fmt.Errorf("config: YIBAN_ATTEMPT_BUDGET_SEC (%ds) must be less than YIBAN_TASK_LEASE_SEC (%ds)",
			int(cfg.AttemptBudget.Seconds()), int(cfg.TaskLease.Seconds()))
	}
	reconcileCooldown, err := keySubmitReconcileCooldownSec.read(src)
	if err != nil {
		return nil, err
	}
	cfg.SubmitReconcileCooldown = time.Duration(reconcileCooldown) * time.Second

	if cfg.RateLimitEnabled, err = keyRateLimitEnabled.read(src); err != nil {
		return nil, err
	}
	if cfg.RateIPPerMin, err = keyRateIPPerMin.read(src); err != nil {
		return nil, err
	}
	if cfg.RateIPBurst, err = keyRateIPBurst.read(src); err != nil {
		return nil, err
	}
	if cfg.RateAccountPerMin, err = keyRateAccountPerMin.read(src); err != nil {
		return nil, err
	}
	if cfg.RateAccountBurst, err = keyRateAccountBurst.read(src); err != nil {
		return nil, err
	}
	if cfg.RateCreatePerMin, err = keyRateCreatePerMin.read(src); err != nil {
		return nil, err
	}
	if cfg.RateCreateBurst, err = keyRateCreateBurst.read(src); err != nil {
		return nil, err
	}
	if cfg.RateExportPerMin, err = keyRateExportPerMin.read(src); err != nil {
		return nil, err
	}
	if cfg.RateExportBurst, err = keyRateExportBurst.read(src); err != nil {
		return nil, err
	}
	cfg.TrustedProxies = strings.TrimSpace(keyTrustedProxies.read(src))
	// /metrics 白名单必须区分「未设置」与「显式设为空」：
	// 通用 get() 把空串当作未设置并回退缺省，会让 `YIBAN_METRICS_ALLOWED_CIDRS=`
	// 反而落到默认放行，与文档的 fail-closed 语义相反。只对本键按 Lookup
	// 的存在性判定：未设置用名册缺省；已设置但为空/纯空白即空白名单（全部拒绝）。
	if raw, ok := src.Lookup(keyMetricsAllowedCIDRs.key); ok {
		cfg.MetricsAllowedCIDRs = strings.TrimSpace(raw)
	} else {
		cfg.MetricsAllowedCIDRs = keyMetricsAllowedCIDRs.fallback
	}
	if cfg.KDFConcurrency, err = keyKDFConcurrency.read(src); err != nil {
		return nil, err
	}

	cfg.PhotoDir = strings.TrimSpace(keyPhotoDir.read(src))
	if cfg.PhotoDir == "" {
		return nil, errors.New("config: YIBAN_PHOTO_DIR must not be empty")
	}
	// 空表示未配置库外锚点：巡检端点不做锚点比对。
	cfg.AuditAnchorFile = strings.TrimSpace(keyAuditAnchorFile.read(src))
	// 裁切缺省关闭；显式开启后上传前按每边 0–10% 随机裁切。
	if cfg.PhotoCrop, err = keyPhotoCropEnabled.read(src); err != nil {
		return nil, err
	}
	// 空表示只提供 API；非空目录的存在性由 router.New 在启动期校验。
	cfg.UIDir = strings.TrimSpace(keyUIDir.read(src))
	// 空表示未提供文档：更新日志与协议页回退内置文案。
	// 目录不存在不是启动错误——文档是可选内容，缺了不该挡住服务。
	cfg.DocsDir = strings.TrimSpace(keyDocsDir.read(src))

	// 重置邮件面：缺省关闭；打开后必须给全发件账号与公网基址，否则启动即失败。
	// 只看 YIBAN_RESET_MAIL_ENABLE：YIBAN_MAIL_ENABLE 属旧通知线，Go 侧不读。
	if cfg.ResetMailEnabled, err = keyResetMailEnabled.read(src); err != nil {
		return nil, err
	}
	cfg.MailHost = strings.TrimSpace(keyMailHost.read(src))
	if cfg.MailPort, err = keyMailPort.read(src); err != nil {
		return nil, err
	}
	cfg.MailUser = strings.TrimSpace(keyMailUser.read(src))
	// 口令不 Trim：首尾空格可能是授权码的一部分，静默删改会变成"认证失败"。
	cfg.MailPass = keyMailPass.read(src)
	cfg.MailFrom = strings.TrimSpace(keyMailFrom.read(src))
	if cfg.MailTLSMode, err = keyMailTLSMode.read(src); err != nil {
		return nil, err
	}
	// webhook 推送五键。Secret 不 Trim 到只去首尾：custom 的 URL 理论上
	// 可能以编码空格结尾，但首尾空白几乎总是编辑残留，与 mail 凭据
	// 不同（授权码空格敏感），这里归一到无空白形态。
	if cfg.WebhookEnable, err = keyWebhookEnable.read(src); err != nil {
		return nil, err
	}
	if cfg.WebhookType, err = keyWebhookType.read(src); err != nil {
		return nil, err
	}
	cfg.WebhookSecret = strings.TrimSpace(keyWebhookSecret.read(src))
	if cfg.WebhookCooldownSec, err = keyWebhookCooldownSec.read(src); err != nil {
		return nil, err
	}
	if cfg.WebhookDailyMax, err = keyWebhookDailyMax.read(src); err != nil {
		return nil, err
	}

	// 人机验证：两把密钥要么都给、要么都不给。只配一半会让前端出验证码
	// 而服务端无从校验（或反之），启动即失败，不进入半套状态。
	cfg.TurnstileSiteKey = strings.TrimSpace(keyTurnstileSiteKey.read(src))
	cfg.TurnstileSecret = strings.TrimSpace(keyTurnstileSecret.read(src))
	cfg.TurnstileExpectedHostname = strings.TrimSpace(keyTurnstileExpectedHostname.read(src))
	cfg.TurnstileExpectedAction = strings.TrimSpace(keyTurnstileExpectedAction.read(src))
	mode, err := keyTurnstileMode.read(src)
	if err != nil {
		return nil, err
	}
	if cfg.TurnstileMode, err = resolveTurnstileMode(mode, cfg.TurnstileSiteKey, cfg.TurnstileSecret); err != nil {
		return nil, err
	}
	// 期望绑定是令牌校验条件；没有私钥就永远不会被执行。与 mode 无关：
	// off 档同样拒绝「设了绑定却没私钥」的半套配置。
	if err := checkTurnstileExpectations(cfg.TurnstileSecret,
		cfg.TurnstileExpectedHostname, cfg.TurnstileExpectedAction); err != nil {
		return nil, err
	}
	// 注册邮箱域名策略：表键只 trim 原文，解析与归一收口在 core/user 纯函数；
	// 上限 0 = 域限流关闭（单进程内存态）。
	cfg.EmailDomainAllowlist = strings.TrimSpace(keyEmailDomainAllowlist.read(src))
	cfg.EmailDomainBlocklistExtra = strings.TrimSpace(keyEmailDomainBlocklistExtra.read(src))
	if cfg.EmailDomainRegisterLimit, err = keyEmailDomainRegisterLimit.read(src); err != nil {
		return nil, err
	}
	if cfg.EmailDomainRegisterWindowSec, err = keyEmailDomainRegisterWindow.read(src); err != nil {
		return nil, err
	}
	if cfg.RegisterIPLimit, err = keyRegisterIPLimit.read(src); err != nil {
		return nil, err
	}
	if cfg.RegisterIPWindowSec, err = keyRegisterIPWindow.read(src); err != nil {
		return nil, err
	}
	if cfg.ResetMailEnabled {
		if cfg.MailHost == "" {
			return nil, errors.New("config: YIBAN_RESET_MAIL_ENABLE requires YIBAN_MAIL_SMTP_HOST")
		}
		if cfg.MailUser == "" || strings.TrimSpace(cfg.MailPass) == "" {
			return nil, errors.New("config: YIBAN_RESET_MAIL_ENABLE requires YIBAN_MAIL_USER and YIBAN_MAIL_PASS")
		}
	}
	// 「显式设置」按原始 env 是否含非空值判定，与 get 的空值口径一致。
	rawBase, baseOK := src.Lookup(keyPublicBaseURL.key)
	baseSet := baseOK && rawBase != ""
	base, err := normalizeBaseURL(keyPublicBaseURL.read(src))
	if err != nil {
		return nil, err
	}
	cfg.PublicBaseURL = base
	if cfg.ResetMailEnabled {
		if problem := publicBaseURLProblem(base, baseSet); problem != "" {
			return nil, fmt.Errorf(
				"config: YIBAN_RESET_MAIL_ENABLE requires YIBAN_PUBLIC_BASE_URL to be an explicitly set public address (%s); current value %q",
				problem, base)
		}
	}
	// 公开声明面：三键都可空/取缺省，形状错误没有——域名表只归一化。
	cfg.OfficialDomains = splitDomains(keyOfficialDomains.read(src))
	cfg.ReportContact = strings.TrimSpace(keyReportContact.read(src))
	if cfg.ServiceFree, err = keyServiceFree.read(src); err != nil {
		return nil, err
	}
	// 无库启动必须显式。放在最后：键形状错误先报，修复顺序与 doctor 的清单一致。
	if err := checkDatabasePresence(env, cfg.DatabaseURL, src); err != nil {
		return nil, err
	}
	return cfg, nil
}

// splitDomains 解析逗号分隔的域名表：逐项去首尾空白，丢弃空项。
// 顺序原样保留；不做去重与形状校验——这是展示值，判错只会误伤运营。
func splitDomains(raw string) []string {
	var out []string
	for _, item := range strings.Split(raw, ",") {
		if domain := strings.TrimSpace(item); domain != "" {
			out = append(out, domain)
		}
	}
	return out
}

// resolveTurnstileMode 把输入档位（含 auto）定型成 off/log/on。
//
// 判据：
//   - 只配一把密钥即错误：半套配置不是"关闭"，而是编辑残留。
//   - auto 两把齐备即 on，否则 off——未配置密钥的既有部署行为不变。
//   - log 与 on 必须两把齐备；缺密钥时失败关闭，不静默降级为 off。
func resolveTurnstileMode(mode, siteKey, secret string) (string, error) {
	if (siteKey == "") != (secret == "") {
		return "", errors.New("config: YIBAN_TURNSTILE_SITE_KEY and YIBAN_TURNSTILE_SECRET must be set together")
	}
	switch mode {
	case "auto":
		if secret == "" {
			return TurnstileModeOff, nil
		}
		return TurnstileModeOn, nil
	case TurnstileModeOff:
		return TurnstileModeOff, nil
	case TurnstileModeLog, TurnstileModeOn:
		if secret == "" {
			return "", fmt.Errorf("config: YIBAN_TURNSTILE_MODE=%s requires YIBAN_TURNSTILE_SITE_KEY and YIBAN_TURNSTILE_SECRET", mode)
		}
		return mode, nil
	default:
		return "", fmt.Errorf("config: unknown turnstile mode %q", mode)
	}
}

// checkTurnstileExpectations 钉住「期望绑定必须有私钥」。
//
// 期望值是 siteverify 回执的校验条件；私钥为空时根本不会问 siteverify，
// 静默忽略等于让部署方以为绑定已生效。因此任一期望非空而私钥为空即
// 启动失败，点名已设置的期望键与缺的私钥键。
func checkTurnstileExpectations(secret, hostname, action string) error {
	if secret != "" {
		return nil
	}
	var configured []string
	if hostname != "" {
		configured = append(configured, keyTurnstileExpectedHostname.key)
	}
	if action != "" {
		configured = append(configured, keyTurnstileExpectedAction.key)
	}
	if len(configured) == 0 {
		return nil
	}
	return fmt.Errorf("config: %s requires %s",
		strings.Join(configured, " and "), keyTurnstileSecret.key)
}

// checkDatabasePresence 钉住「有库才跑业务」的启动判据。
//
// 三条判据：
//   - production 设 YIBAN_ALLOW_NO_DB=1 即拒绝：生产必须连库，
//     逃生口只能给开发/测试/预发。
//   - production 的 DSN 为空即拒绝，错误点名键。
//   - 其他环境 DSN 为空时，必须显式 YIBAN_ALLOW_NO_DB=1；
//     静默无库启动会让 auth/user/school 端点回 501 而不报错。
func checkDatabasePresence(env, dsn string, src Source) error {
	allowNoDB, err := keyAllowNoDB.read(src)
	if err != nil {
		return err
	}
	if env == "production" && allowNoDB {
		return errors.New("config: YIBAN_ALLOW_NO_DB is not allowed in production; set YIBAN_DATABASE_URL instead")
	}
	if strings.TrimSpace(dsn) != "" {
		return nil
	}
	if env == "production" {
		return errors.New("config: YIBAN_DATABASE_URL is required in production")
	}
	if !allowNoDB {
		return errors.New("config: YIBAN_DATABASE_URL is empty; set it, or set YIBAN_ALLOW_NO_DB=1 to start without a database")
	}
	return nil
}

// publicBaseURLProblem 判定重置链接基址能否用于真实投递。
//
// 唯一判定点：LoadFrom 用它决定启停，测试用它取口径。
// 返回空串表示可用；非空是原因短语（不含取值，取值由调用方拼进错误）。
//
// 拒绝三种形状：
//   - 未显式设置：缺省值指向本机回环，收件人点开是死链。
//   - 主机为空：normalizeBaseURL 已挡；此处兜底，判定不依赖上游顺序。
//   - 主机是回环或未指定地址：链接指向收件人自己的机器或不可达地址。
//
// 只拒绝回环与未指定，不拒绝私网地址：私网部署（如 http://192.168.1.10）
// 对同一局域网的用户可用，不属于死链。
func publicBaseURLProblem(base string, explicitlySet bool) string {
	if !explicitlySet {
		return "not set"
	}
	u, err := url.Parse(base)
	if err != nil {
		return "not a URL"
	}
	host := u.Hostname()
	if host == "" {
		return "empty host"
	}
	if isLoopbackOrUnspecified(host) {
		return "loopback or unspecified host"
	}
	return ""
}

// isLoopbackOrUnspecified 报告主机名是否指向本机或不可达地址。
// 覆盖 localhost 与 *.localhost（RFC 6761）、回环 IP、未指定 IP（0.0.0.0、::）。
func isLoopbackOrUnspecified(host string) bool {
	name := strings.ToLower(strings.TrimSuffix(host, "."))
	if name == "localhost" || strings.HasSuffix(name, ".localhost") {
		return true
	}
	ip, err := netip.ParseAddr(name)
	if err != nil {
		return false
	}
	return ip.IsLoopback() || ip.IsUnspecified()
}

// normalizeBaseURL 校验并归一重置链接基址。
// 只接受绝对 http(s) URL；尾斜杠去掉，链接拼接处不再判断。
func normalizeBaseURL(raw string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("config: YIBAN_PUBLIC_BASE_URL must be an absolute http(s) URL, got %q", raw)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("config: YIBAN_PUBLIC_BASE_URL must not carry a query or fragment")
	}
	if u.User != nil {
		return "", errors.New("config: YIBAN_PUBLIC_BASE_URL must not carry credentials")
	}
	return trimmed, nil
}

// getInt 读取整数配置并在域名内校验。
func getInt(src Source, key string, fallback, min, max int) (int, error) {
	raw, ok := src.Lookup(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback, nil
	}
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return 0, fmt.Errorf("config: %s must be an integer", key)
	}
	if v < min || v > max {
		return 0, fmt.Errorf("config: %s must be between %d and %d", key, min, max)
	}
	return v, nil
}

// getFloat 读取浮点配置并在域名内校验。
func getFloat(src Source, key string, fallback, min, max float64) (float64, error) {
	raw, ok := src.Lookup(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback, nil
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil {
		return 0, fmt.Errorf("config: %s must be a number", key)
	}
	if v < min || v > max {
		return 0, fmt.Errorf("config: %s must be between %g and %g", key, min, max)
	}
	return v, nil
}

// getBool 读取布尔配置。
func getBool(src Source, key string, fallback bool) (bool, error) {
	raw, ok := src.Lookup(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback, nil
	}
	v, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		return false, fmt.Errorf("config: %s must be a boolean", key)
	}
	return v, nil
}

func get(src Source, key, fallback string) string {
	if v, ok := src.Lookup(key); ok && v != "" {
		return v
	}
	return fallback
}
