package config

// 注册邮箱域名策略键的读取判据：缺省、域界拒绝、表键只 trim 不改形。
// 名单解析与归一口径在 core/user，本包不复制判定。

import "testing"

func TestEmailDomainDefaults(t *testing.T) {
	cfg, err := LoadFrom(baseSource())
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if cfg.EmailDomainAllowlist != "" || cfg.EmailDomainBlocklistExtra != "" {
		t.Fatalf("表键缺省应为空: %q / %q", cfg.EmailDomainAllowlist, cfg.EmailDomainBlocklistExtra)
	}
	if cfg.EmailDomainRegisterLimit != 20 {
		t.Fatalf("域注册上限缺省 = %d, want 20（跨 IP 兜底）", cfg.EmailDomainRegisterLimit)
	}
	if cfg.EmailDomainRegisterWindowSec != 600 {
		t.Fatalf("域限流窗口缺省 = %d, want 600", cfg.EmailDomainRegisterWindowSec)
	}
}

func TestEmailDomainBoundsRejected(t *testing.T) {
	cases := []struct{ key, value string }{
		{"YIBAN_EMAIL_DOMAIN_REGISTER_LIMIT", "-1"},
		{"YIBAN_EMAIL_DOMAIN_REGISTER_LIMIT", "1001"},
		{"YIBAN_EMAIL_DOMAIN_REGISTER_WINDOW_SEC", "59"},
		{"YIBAN_EMAIL_DOMAIN_REGISTER_WINDOW_SEC", "86401"},
		{"YIBAN_EMAIL_DOMAIN_REGISTER_WINDOW_SEC", "abc"},
	}
	for _, c := range cases {
		src := baseSource()
		src[c.key] = c.value
		if _, err := LoadFrom(src); err == nil {
			t.Fatalf("%s=%q 必须被拒绝", c.key, c.value)
		}
	}
}

func TestEmailDomainValuesAccepted(t *testing.T) {
	src := baseSource()
	// 0 = 不限，是合法配置面。
	src["YIBAN_EMAIL_DOMAIN_REGISTER_LIMIT"] = "0"
	src["YIBAN_EMAIL_DOMAIN_REGISTER_WINDOW_SEC"] = "3600"
	src["YIBAN_EMAIL_DOMAIN_ALLOWLIST"] = " Gmail.com , qq.com "
	src["YIBAN_EMAIL_DOMAIN_BLOCKLIST_EXTRA"] = " spam.test "
	cfg, err := LoadFrom(src)
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if cfg.EmailDomainRegisterLimit != 0 || cfg.EmailDomainRegisterWindowSec != 3600 {
		t.Fatalf("数值 = %d/%d", cfg.EmailDomainRegisterLimit, cfg.EmailDomainRegisterWindowSec)
	}
	// 表键只去首尾空白，大小写与分隔交给 core/user 归一。
	if cfg.EmailDomainAllowlist != "Gmail.com , qq.com" {
		t.Fatalf("白名单原形 = %q", cfg.EmailDomainAllowlist)
	}
	if cfg.EmailDomainBlocklistExtra != "spam.test" {
		t.Fatalf("追加黑名单原形 = %q", cfg.EmailDomainBlocklistExtra)
	}
}
