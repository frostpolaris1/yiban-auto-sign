package user

import (
	"sort"
	"strings"
	"testing"
)

// 内置表的形状守卫：排序、去重、归一，且不踩占位域红线。
// 占位域（example.com 一族、*.invalid、*.test、localhost）是全仓
// 测试与夹具的地基，误收进表会让既有合法注册整体变红。
func TestBuiltinTableShape(t *testing.T) {
	if len(builtinEmailOneTimeDomains) < 40 {
		t.Fatalf("内置表规模异常缩水: %d 条", len(builtinEmailOneTimeDomains))
	}
	seen := map[string]bool{}
	for _, d := range builtinEmailOneTimeDomains {
		if d != strings.ToLower(strings.TrimSpace(d)) || strings.Trim(d, ".") != d || strings.HasPrefix(d, "@") {
			t.Errorf("表项未归一: %q", d)
		}
		if seen[d] {
			t.Errorf("表项重复: %q", d)
		}
		seen[d] = true
		if !strings.Contains(d, ".") {
			t.Errorf("表项应为完整域名而非裸 TLD: %q", d)
		}
	}
	if !sort.StringsAreSorted(builtinEmailOneTimeDomains) {
		t.Error("内置表未按字典序排列")
	}
	// 占位域红线：任何表项都不得等于或以这些域为祖先/自身。
	for _, forbidden := range []string{"example.com", "example.org", "example.net", "example.test", "example.invalid", "other.invalid", "evil.test", "missing.invalid", "localhost"} {
		for _, d := range builtinEmailOneTimeDomains {
			if d == forbidden || strings.HasSuffix(d, "."+forbidden) {
				t.Errorf("内置表不得收占位域: %q 命中 %q", d, forbidden)
			}
		}
	}
}

func TestEmailDomainNormalization(t *testing.T) {
	cases := []struct{ in, want string }{
		{"User@Mail.Example.COM", "mail.example.com"},
		{" a@Mailinator.com. ", "mailinator.com"},
		{"no-at-sign", ""},
		{"a@b@invalid.example", "b@invalid.example"}, // 首个 @ 切分，与 ValidEmail 同口径
	}
	for _, c := range cases {
		if got := EmailDomain(c.in); got != c.want {
			t.Errorf("EmailDomain(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if got := NormalizeEmailDomain(" @Sub.Example.COM.."); got != "sub.example.com" {
		t.Errorf("NormalizeEmailDomain = %q", got)
	}
}

func TestParseEmailDomainList(t *testing.T) {
	got := ParseEmailDomainList(" Gmail.com ,, qq.com , Gmail.com ,")
	want := []string{"gmail.com", "qq.com"}
	if len(got) != len(want) {
		t.Fatalf("ParseEmailDomainList = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ParseEmailDomainList = %v, want %v", got, want)
		}
	}
	if ParseEmailDomainList(" ") != nil {
		t.Error("空白列表应为 nil")
	}
}

// 内嵌快照表守卫：规模下限、原始行有序去重、归一，且同一条占位域红线
// 加合法大厂域抽样。上游清单偶发误收（历史上混入过 21cn.com），
// 重生成后此用例是最后防线。
func TestEmbeddedBlocklistTable(t *testing.T) {
	if len(embeddedEmailBlocklist) < 8000 {
		t.Fatalf("内嵌表规模异常缩水: %d 条", len(embeddedEmailBlocklist))
	}
	var lines []string
	for _, line := range strings.Split(embeddedEmailBlocklistFile, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		lines = append(lines, line)
	}
	if !sort.StringsAreSorted(lines) {
		t.Error("内嵌表原始行未按字典序排列（生成脚本应 sort -u）")
	}
	seen := map[string]bool{}
	for _, d := range lines {
		if seen[d] {
			t.Errorf("内嵌表原始行重复: %q", d)
		}
		seen[d] = true
		if d != NormalizeEmailDomain(d) {
			t.Errorf("内嵌表项未归一: %q", d)
		}
		if !strings.Contains(d, ".") {
			t.Errorf("内嵌表项应为完整域名而非裸 TLD: %q", d)
		}
	}
	if len(seen) != len(embeddedEmailBlocklist) {
		t.Errorf("解析表(%d)与原始行数(%d)不一致", len(embeddedEmailBlocklist), len(seen))
	}
	// 占位域红线 + 合法大厂域抽样 + 已确认的误收项，一律不得在表内。
	// 判据与精选表守卫对齐：祖先命中（sub.example.com 也红），不是仅精确匹配。
	forbidden := []string{
		"example.com", "example.org", "example.net", "example.test", "example.invalid",
		"other.invalid", "evil.test", "missing.invalid", "localhost",
		"gmail.com", "qq.com", "163.com", "outlook.com", "hotmail.com", "yahoo.com",
		"icloud.com", "mail.com", "21cn.com", "gmx.com", "mail.ru", "yandex.ru",
		"airmail.cc", "fmail.org",
	}
	for _, d := range lines {
		for _, fb := range forbidden {
			if d == fb || strings.HasSuffix(d, "."+fb) {
				t.Errorf("内嵌表不得收: %q 命中 %q", d, fb)
			}
		}
	}
	// 抽查审查实测漏网的条目已进表。
	for _, d := range []string{"bobmail.info", "sogetthis.com", "guerrillamailblock.com", "trashmail.net", "trashmail.org"} {
		if !embeddedEmailBlocklist[d] {
			t.Errorf("内嵌表应含已知一次性域: %q", d)
		}
	}
}

// fail-closed：ALLOWLIST 非空但解析不出有效域名 ⇒ 构造报错，
// 不静默回落黑名单制（回落＝「配了限制但没生效」，比启动失败危险）。
func TestNewEmailDomainPolicyRejectsUnusableAllowlist(t *testing.T) {
	for _, allowCSV := range []string{",, ", "@", ".,. "} {
		p, err := NewEmailDomainPolicy(allowCSV, "")
		if err == nil {
			t.Errorf("allowCSV=%q 应构造失败", allowCSV)
		}
		if p != nil {
			t.Errorf("allowCSV=%q 失败时不应返回策略", allowCSV)
		}
	}
	// 纯空白 ≠ 配置了白名单，仍是黑名单制（既有语义，钉住边界）。
	p, err := NewEmailDomainPolicy(" ", "mailinator.com")
	if err != nil {
		t.Fatalf("纯空白 allowCSV 不应报错: %v", err)
	}
	if p.Allow("mailinator.com") {
		t.Error("空白回落仍应走黑名单制")
	}
}

func TestPolicyBlocksOneTimeDomains(t *testing.T) {
	p := mustPolicy(t, "", "")
	for _, d := range []string{"mailinator.com", "SUB.Mailinator.com", "10minutemail.com", "grr.la", "yopmail.fr"} {
		if p.Allow(d) {
			t.Errorf("一次性域名应被拒: %q", d)
		}
	}
	for _, d := range []string{"gmail.com", "qq.com", "163.com", "example.com", "example.test", "other.invalid", "mail.example.org"} {
		if !p.Allow(d) {
			t.Errorf("常规/占位域名应放行: %q", d)
		}
	}
	// 匹配只认祖先：表内域的真子域被拦（上面已钉 sub.Mailinator.com），
	// 而「含表内域子串」的近似新注册域（mymailinator.com）不得误伤。
	// 注意 notmailinator.com 与 mailinator.org 本身就在上游快照表内，
	// 不能拿来当本条的样本。
	if !p.Allow("mymailinator.com") || !p.Allow("mailinator.co") {
		t.Error("非表内近似域名被误拦")
	}
	var nilPolicy *EmailDomainPolicy
	if !nilPolicy.Allow("mailinator.com") {
		t.Error("nil 策略应全放行")
	}
	if p.Allow("") {
		t.Error("空域名不应放行")
	}
}

func mustPolicy(t *testing.T, allowCSV, blockExtraCSV string) *EmailDomainPolicy {
	t.Helper()
	p, err := NewEmailDomainPolicy(allowCSV, blockExtraCSV)
	if err != nil {
		t.Fatalf("NewEmailDomainPolicy(%q, %q): %v", allowCSV, blockExtraCSV, err)
	}
	return p
}

func TestPolicyAppendBlocklist(t *testing.T) {
	p := mustPolicy(t, "", "spam.test, Other.INVALID")
	if p.Allow("spam.test") {
		t.Error("追加黑名单未生效")
	}
	if p.Allow("other.invalid") {
		t.Error("追加项大小写应归一后拦截")
	}
	// 追加项与黑名单同语义：spam.test 是 TLD 形似域，仍按祖先拦子域。
	if p.Allow("x.spam.test") {
		t.Error("追加项应做祖先匹配")
	}
	if p.Allow("mailinator.com") {
		t.Error("追加黑名单不应挤掉内置表")
	}
	if !p.Allow("gmail.com") {
		t.Error("追加黑名单不应扩大拦截面到常规域")
	}
}

func TestPolicyAllowlistMode(t *testing.T) {
	p := mustPolicy(t, "gmail.com, qq.com", "gmail.com")
	if !p.Allow("gmail.com") || !p.Allow("QQ.COM") {
		t.Error("白名单内域名应放行（且白名单优先）")
	}
	for _, d := range []string{"mailinator.com", "example.com", "sub.gmail.com", "gmail.co"} {
		if p.Allow(d) {
			t.Errorf("白名单制下应拒绝: %q", d)
		}
	}
	// 白名单空白 ⇒ 回落到黑名单制（非空但解析为空才是错误，见 fail-closed 用例）。
	q := mustPolicy(t, " ", "")
	if q.Allow("mailinator.com") {
		t.Error("白名单为空白时应走黑名单制")
	}
}

// F3 收口：注册策略门要求域名纯 ASCII（字母数字点连字符）。
// 同形异码（全角、表意句点、IDN）不归一、不进表比对，一律拒——放行即
// 绕黑名单加「永远收不到信的账号」。形状关 ValidEmail 不收本条（它同时
// 是登录与导入口径，收紧会锁死旧线合法用户），拦截只落在策略门。
func TestPolicyAllowsOnlyASCIIDomains(t *testing.T) {
	p := mustPolicy(t, "", "")
	for _, d := range []string{
		"ｍａｉｌｉｎａｔｏｒ.com", // 全角字母（正是 mailinator.com 的同形）
		"mailinator。com", // 表意句点 U+3002
		"例え.jp",          // IDN 域
		"mail_incr.com",  // 下划线不在允许字符集
	} {
		if p.Allow(d) {
			t.Errorf("非 ASCII/非法字符域名应被拒: %q", d)
		}
	}
	// 白名单制同样先过字符门。
	q := mustPolicy(t, "example.com", "")
	if !q.Allow("Example.COM") || q.Allow("ｅxample.com") {
		t.Error("白名单模式字符门语义漂移")
	}
	// ASCII 同形合法域不受字符门误杀，留给表比对判定。
	if !p.Allow("mailinator-x.com") {
		t.Error("ASCII 同形合法域应进表比对而非被字符门误杀")
	}
	// 形状关维持原口径：非 ASCII 域在 ValidEmail 仍为「合法形状」——
	// 这是登录/导入口径不变的显式声明。
	if !ValidEmail("a@例子.example") {
		t.Error("ValidEmail 域字符收紧会改变登录与导入口径，本批次明确不做")
	}
}
