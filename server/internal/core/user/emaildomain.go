// 邮箱域名策略：一次性域名黑名单与可选白名单。
//
// # 功能
// 从邮箱里取域名并判定该域名是否允许注册。本文件是纯函数与只读表，
// **不**查库、**不**读环境变量、**不**限流（限流在 app/auth 侧）。
//
// # 归属
// core 层纯领域包，与 email.go 同族口径：域名先归一再比较。
// 调用方只有 app/auth 的注册路径；设置页与部署端只经配置键间接生效。
//
// # 口径
// 域名＝首个 @ 之后的部分，去首尾空白、转小写、去尾部点。
// 黑名单按「祖先域」匹配：表内 x.com 连带拦 sub.x.com。
// 白名单非空时为白名单制：只有精确命中放行的域名可注册，黑名单不再参与。
// 白名单优先于黑名单，与旧线（Python 栈 scripts/email_policy.py）语义一致。
// 两种模式都先过字符门：域名只允许 ASCII 字母数字与点、连字符（Allow 内注释）。
//
// # 维护红线
// 内置表**只收一次性/临时邮箱服务**，不收占位域（example.com、
// example.org、example.net、example.test、*.invalid、裸 TLD 等），
// 不收合法大厂域（gmail/qq/163/outlook 与误收过的 21cn 等）。
// 全仓测试与夹具大量使用占位域，误收会让既有合法注册整体变红。
// 该红线由 emaildomain_test.go 的守卫用例钉住（两张表分别钉）。
// 误伤处置：内置表更新只走版本升级；EXTRA 只追加不解封。
// 真被误伤时的应急是短期转 ALLOWLIST 白名单制，随后提上游清单。
package user

import (
	_ "embed"
	"errors"
	"strings"
)

// builtinEmailOneTimeDomains 精选一次性/临时邮箱域名核心表。
// 来源：知名一次性服务的公开清单交集，逐条人工判过「整域即一次性服务」。
// 覆盖面主力是下方内嵌快照；本表的价值是显式可读、不随快照重生成漂移。
// 维护方式：随发行版本冻结；部署侧追加用 YIBAN_EMAIL_DOMAIN_BLOCKLIST_EXTRA。
// 条目要求：小写、无首尾空白、无尾点、按字典序排列（守卫用例钉住）。
var builtinEmailOneTimeDomains = []string{
	"0-mail.com",
	"10minutemail.com",
	"10minutemail.net",
	"1secmail.com",
	"1secmail.net",
	"1secmail.org",
	"20minutemail.com",
	"burnermail.io",
	"byom.de",
	"crazymailing.com",
	"discard.email",
	"discard.org",
	"dispostable.com",
	"email-temp.com",
	"emailondeck.com",
	"fakeemail.net",
	"fakeinbox.com",
	"getairmail.com",
	"getnada.com",
	"grr.la",
	"guerrillamail.biz",
	"guerrillamail.com",
	"guerrillamail.de",
	"guerrillamail.info",
	"guerrillamail.net",
	"guerrillamail.org",
	"guerrillatempmail.com",
	"harakirimail.com",
	"inboxbear.com",
	"jetable.org",
	"mail.tm",
	"mailcatch.com",
	"maildrop.cc",
	"mailinator.com",
	"mailnesia.com",
	"minutemail.com",
	"moakt.com",
	"mohmal.com",
	"sharklasers.com",
	"spam4.me",
	"spamgourmet.com",
	"temp-mail.io",
	"temp-mail.org",
	"temp-mail.ru",
	"tempail.com",
	"tempbox.org",
	"tempemail.net",
	"tempinbox.com",
	"tempmail.com",
	"tempmailo.com",
	"tempr.email",
	"throwaway.email",
	"throwawaymail.com",
	"trash-mail.com",
	"trash-mail.de",
	"trashmail.at",
	"trashmail.com",
	"trashmail.de",
	"trashmail.es",
	"trashmail.fr",
	"trashmail.me",
	"trashymail.com",
	"trashymail.net",
	"wegwerfmail.de",
	"yopmail.com",
	"yopmail.fr",
	"yopmail.net",
}

// embeddedEmailBlocklistFile 是内嵌的一次性域名快照，编译期进二进制。
// 来源与生成方式见 server/scripts/gen_email_blocklist.sh 与文件头注释：
// 上游 github.com/disposable-email-domains/disposable-email-domains（CC0），
// 底本为旧线 4baef5fd 的同名数据文件，剔除误收项后内嵌。
// 运行时不读磁盘：部署无法在二进制外改表，追加只走 BLOCKLIST_EXTRA。
//
//go:embed email_blocklist.txt
var embeddedEmailBlocklistFile string

// embeddedEmailBlocklist 解析内嵌快照得到的只读表，包初始化时构造一次。
// 逐行归一并跳过 # 注释与空行——与生成脚本同口径；即便有人绕过脚本
// 手改了文件，语义也不跑偏，红线是否被踩由守卫用例判红。
var embeddedEmailBlocklist = parseEmailBlocklistFile(embeddedEmailBlocklistFile)

func parseEmailBlocklistFile(raw string) map[string]bool {
	out := make(map[string]bool, 8192)
	for _, line := range strings.Split(raw, "\n") {
		d := NormalizeEmailDomain(strings.TrimSuffix(line, "\r"))
		if d == "" || strings.HasPrefix(d, "#") {
			continue
		}
		out[d] = true
	}
	return out
}

// EmailDomain 取邮箱的域名部分并归一（不校验形状，形状由 ValidEmail 负责）。
// 无 @ 时返回空串。与 ValidEmail 一致按「首个 @」切分，保证 local 部分
// 含引号等特殊形状时口径不分叉。
func EmailDomain(email string) string {
	at := strings.IndexByte(email, '@')
	if at < 0 {
		return ""
	}
	return NormalizeEmailDomain(email[at+1:])
}

// NormalizeEmailDomain 归一域名：去首尾空白、转小写、去前导 @ 与首尾点。
func NormalizeEmailDomain(raw string) string {
	d := strings.ToLower(strings.TrimSpace(raw))
	d = strings.TrimPrefix(d, "@")
	d = strings.Trim(d, ".")
	return d
}

// asciiEmailDomain 报告域名是否只含 ASCII 字母、数字、点与连字符。
func asciiEmailDomain(domain string) bool {
	for i := 0; i < len(domain); i++ {
		c := domain[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			c == '.', c == '-':
		default:
			return false
		}
	}
	return true
}

// ParseEmailDomainList 解析逗号分隔的域名表：逐项归一、去空、去重，
// 保持出现顺序。供配置键到策略的转换使用。
func ParseEmailDomainList(csv string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, part := range strings.Split(csv, ",") {
		d := NormalizeEmailDomain(part)
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, d)
	}
	return out
}

// EmailDomainPolicy 是注册用的邮箱域名策略，构造后只读。
// allow 非空 ⇒ 白名单制（仅精确命中的域名放行）；
// 否则走黑名单：内置一次性表 ∪ 部署追加表，祖先域匹配。
// nil 策略表示不启用域名检查（全部放行）。
type EmailDomainPolicy struct {
	allow map[string]bool
	block map[string]bool
}

// NewEmailDomainPolicy 从两份逗号分隔配置构造策略。
// allowCSV 可为空；blockExtraCSV 是部署追加的一次性域名，与内置表合并。
// 黑名单 = 精选核心表 ∪ 内嵌快照 ∪ 追加表。
//
// fail-closed：allowCSV 非空但解析不出任何有效域名即报错，**不**回落
// 黑名单制——「写了白名单却没生效」比启动失败危险得多。
func NewEmailDomainPolicy(allowCSV, blockExtraCSV string) (*EmailDomainPolicy, error) {
	p := &EmailDomainPolicy{}
	if strings.TrimSpace(allowCSV) != "" {
		allow := ParseEmailDomainList(allowCSV)
		if len(allow) == 0 {
			return nil, errors.New("user: email domain allowlist is set but contains no valid domain")
		}
		p.allow = make(map[string]bool, len(allow))
		for _, d := range allow {
			p.allow[d] = true
		}
		return p, nil
	}
	p.block = make(map[string]bool, len(builtinEmailOneTimeDomains)+len(embeddedEmailBlocklist)+8)
	for _, d := range builtinEmailOneTimeDomains {
		p.block[d] = true
	}
	for d := range embeddedEmailBlocklist {
		p.block[d] = true
	}
	for _, d := range ParseEmailDomainList(blockExtraCSV) {
		p.block[d] = true
	}
	return p, nil
}

// Allow 报告域名是否允许注册。nil 策略全放行。
// 判定不区分「命中哪张表/何种非法」，调用方也不得回显命中项（防探测）。
//
// 门一：域名字符集只收 ASCII 字母、数字、点与连字符。全角 ｍａｉｌｉｎａｔｏｒ.com、
// 表意句点 mailinator。com 这类同形异码不归一、不进任何表比对——放行即
// 「永远收不到信的账号」加绕过黑名单。形状关（ValidEmail）不收本条是有意
// 为之：它同时是登录与旧数据导入口径，收紧会锁死旧线合法用户；注册面
// 的拦截放在这里。IDN 域待发信侧支持 punycode 后再议。
// 门二：白名单制精确命中；黑名单制走精选表∪内嵌快照∪追加表的祖先匹配。
func (p *EmailDomainPolicy) Allow(domain string) bool {
	if p == nil {
		return true
	}
	d := NormalizeEmailDomain(domain)
	if d == "" || !asciiEmailDomain(d) {
		return false
	}
	if p.allow != nil {
		return p.allow[d]
	}
	// 祖先域匹配：sub.mailinator.com 命中 mailinator.com。
	for {
		if p.block[d] {
			return false
		}
		i := strings.IndexByte(d, '.')
		if i < 0 {
			return true
		}
		d = d[i+1:]
	}
}
