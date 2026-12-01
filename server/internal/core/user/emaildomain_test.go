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

func TestPolicyBlocksOneTimeDomains(t *testing.T) {
	p := NewEmailDomainPolicy("", "")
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
	// 相似字形不得误伤：仅祖先匹配，不做子串匹配。
	if !p.Allow("notmailinator.com") || !p.Allow("mailinator.org") {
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

func TestPolicyAppendBlocklist(t *testing.T) {
	p := NewEmailDomainPolicy("", "spam.test, Other.INVALID")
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
	p := NewEmailDomainPolicy("gmail.com, qq.com", "gmail.com")
	if !p.Allow("gmail.com") || !p.Allow("QQ.COM") {
		t.Error("白名单内域名应放行（且白名单优先）")
	}
	for _, d := range []string{"mailinator.com", "example.com", "sub.gmail.com", "gmail.co"} {
		if p.Allow(d) {
			t.Errorf("白名单制下应拒绝: %q", d)
		}
	}
	// 白名单空 ⇒ 回落到黑名单制。
	q := NewEmailDomainPolicy(" ", "")
	if q.Allow("mailinator.com") {
		t.Error("白名单为空白时应走黑名单制")
	}
}
