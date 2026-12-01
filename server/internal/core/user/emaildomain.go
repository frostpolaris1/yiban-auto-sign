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
// 黑名单按「祖先域」匹配：命中 example 的写法是拦 a.example.com，
// 本表拦 mailinator.com 即连带 sub.mailinator.com。
// 白名单非空时为白名单制：只有精确命中放行的域名可注册，黑名单不再参与。
// 白名单优先于黑名单，与旧线（Python 栈 scripts/email_policy.py）语义一致。
//
// # 维护红线
// 内置表**只收一次性/临时邮箱服务**，不收占位域（example.com、
// example.org、example.net、example.test、*.invalid、裸 TLD 等）。
// 全仓测试与夹具大量使用这些占位域，误收会让既有合法注册整体变红。
// 该红线由 emaildomain_test.go 的守卫用例钉住。
package user

import (
	"strings"
)

// builtinEmailOneTimeDomains 内置一次性/临时邮箱域名表。
// 来源：公开一次性邮箱清单（ disposable 邮箱域名单）中知名服务的交集，
// 只保留「整域即一次性服务」的条目，不含别名转发类小众域。
// 维护方式：手工维护，随发行版本冻结；本部署不引入外部数据文件，
// 部署侧追加用 YIBAN_EMAIL_DOMAIN_BLOCKLIST_EXTRA，不需要改代码。
// 条目要求：小写、无首尾空白、无尾点、按字典序排列（守卫用例钉住）。
var builtinEmailOneTimeDomains = []string{
	"0-mail.com",
	"10minutemail.com",
	"10minutemail.net",
	"1secmail.com",
	"1secmail.net",
	"1secmail.org",
	"20minutemail.com",
	"airmail.cc",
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
	"fmail.org",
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
func NewEmailDomainPolicy(allowCSV, blockExtraCSV string) *EmailDomainPolicy {
	p := &EmailDomainPolicy{}
	if allow := ParseEmailDomainList(allowCSV); len(allow) > 0 {
		p.allow = make(map[string]bool, len(allow))
		for _, d := range allow {
			p.allow[d] = true
		}
		return p
	}
	p.block = make(map[string]bool, len(builtinEmailOneTimeDomains)+8)
	for _, d := range builtinEmailOneTimeDomains {
		p.block[d] = true
	}
	for _, d := range ParseEmailDomainList(blockExtraCSV) {
		p.block[d] = true
	}
	return p
}

// Allow 报告域名是否允许注册。nil 策略全放行。
// 判定不区分「命中哪张表」，调用方也不得回显命中项（防探测）。
func (p *EmailDomainPolicy) Allow(domain string) bool {
	if p == nil {
		return true
	}
	d := NormalizeEmailDomain(domain)
	if d == "" {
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
