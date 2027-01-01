package config

// 入站限流与 KDF 闸的配置判据：域内接受、越界拒绝、缺省值稳定。
// 名册与代码域的逐键相等由 registry_parity_test 覆盖；这里钉住读取行为。

import (
	"net/netip"
	"strings"
	"testing"
)

func TestRateLimitDefaults(t *testing.T) {
	cfg, err := LoadFrom(baseSource())
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if !cfg.RateLimitEnabled {
		t.Fatal("限流缺省必须开启")
	}
	if cfg.RateIPPerMin != 60 || cfg.RateIPBurst != 20 {
		t.Fatalf("IP 阈值 = %d/%d, want 60/20", cfg.RateIPPerMin, cfg.RateIPBurst)
	}
	if cfg.RateAccountPerMin != 10 || cfg.RateAccountBurst != 5 {
		t.Fatalf("账号阈值 = %d/%d, want 10/5", cfg.RateAccountPerMin, cfg.RateAccountBurst)
	}
	if cfg.RateExportPerMin != 6 || cfg.RateExportBurst != 2 {
		t.Fatalf("导出每 IP 桶缺省 = %d/%d, want 6/2", cfg.RateExportPerMin, cfg.RateExportBurst)
	}
	if cfg.RegisterIPLimit != 5 || cfg.RegisterIPWindowSec != 600 {
		t.Fatalf("公开注册每 IP 桶缺省 = %d/%d, want 5/600", cfg.RegisterIPLimit, cfg.RegisterIPWindowSec)
	}
	if cfg.TrustedProxies != "" {
		t.Fatalf("可信代理缺省 = %q, want 空（不信任任何转发头）", cfg.TrustedProxies)
	}
	if cfg.KDFConcurrency != 4 {
		t.Fatalf("KDF 并发缺省 = %d, want 4", cfg.KDFConcurrency)
	}
}

func TestRateLimitBoundsRejected(t *testing.T) {
	cases := []struct{ key, value string }{
		{"YIBAN_RATE_IP_PER_MIN", "0"},
		{"YIBAN_RATE_IP_PER_MIN", "6001"},
		{"YIBAN_RATE_IP_BURST", "0"},
		{"YIBAN_RATE_ACCOUNT_PER_MIN", "601"},
		{"YIBAN_RATE_ACCOUNT_BURST", "0"},
		{"YIBAN_KDF_CONCURRENCY", "0"},
		{"YIBAN_KDF_CONCURRENCY", "65"},
		{"YIBAN_RATE_EXPORT_PER_MIN", "0"},
		{"YIBAN_RATE_EXPORT_PER_MIN", "601"},
		{"YIBAN_RATE_EXPORT_BURST", "0"},
		{"YIBAN_RATE_EXPORT_BURST", "601"},
		{"YIBAN_REGISTER_IP_LIMIT", "-1"},
		{"YIBAN_REGISTER_IP_LIMIT", "1001"},
		{"YIBAN_REGISTER_IP_WINDOW_SEC", "59"},
		{"YIBAN_REGISTER_IP_WINDOW_SEC", "86401"},
		{"YIBAN_REGISTER_IP_WINDOW_SEC", "abc"},
	}
	for _, c := range cases {
		src := baseSource()
		src[c.key] = c.value
		if _, err := LoadFrom(src); err == nil {
			t.Fatalf("%s=%q 必须被拒绝", c.key, c.value)
		}
	}
}

func TestRateLimitValuesAccepted(t *testing.T) {
	src := baseSource()
	src["YIBAN_RATE_LIMIT_ENABLE"] = "0"
	src["YIBAN_RATE_IP_PER_MIN"] = "120"
	src["YIBAN_RATE_IP_BURST"] = "30"
	src["YIBAN_RATE_ACCOUNT_PER_MIN"] = "20"
	src["YIBAN_RATE_ACCOUNT_BURST"] = "6"
	src["YIBAN_TRUSTED_PROXIES"] = " 10.0.0.0/8 , 127.0.0.1 "
	src["YIBAN_KDF_CONCURRENCY"] = "2"
	src["YIBAN_RATE_EXPORT_PER_MIN"] = "12"
	src["YIBAN_RATE_EXPORT_BURST"] = "4"
	src["YIBAN_REGISTER_IP_LIMIT"] = "0"
	src["YIBAN_REGISTER_IP_WINDOW_SEC"] = "3600"
	cfg, err := LoadFrom(src)
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if cfg.RateLimitEnabled {
		t.Fatal("YIBAN_RATE_LIMIT_ENABLE=0 必须关闭")
	}
	if cfg.RateIPPerMin != 120 || cfg.RateIPBurst != 30 ||
		cfg.RateAccountPerMin != 20 || cfg.RateAccountBurst != 6 {
		t.Fatalf("阈值 = %d/%d/%d/%d", cfg.RateIPPerMin, cfg.RateIPBurst,
			cfg.RateAccountPerMin, cfg.RateAccountBurst)
	}
	if cfg.TrustedProxies != "10.0.0.0/8 , 127.0.0.1" {
		t.Fatalf("可信代理 = %q，want 去首尾空白后的原值", cfg.TrustedProxies)
	}
	if cfg.KDFConcurrency != 2 {
		t.Fatalf("KDF 并发 = %d, want 2", cfg.KDFConcurrency)
	}
	if cfg.RateExportPerMin != 12 || cfg.RateExportBurst != 4 {
		t.Fatalf("导出每 IP 桶 = %d/%d, want 12/4", cfg.RateExportPerMin, cfg.RateExportBurst)
	}
	if cfg.RegisterIPLimit != 0 || cfg.RegisterIPWindowSec != 3600 {
		t.Fatalf("公开注册每 IP 桶 = %d/%d, want 0/3600", cfg.RegisterIPLimit, cfg.RegisterIPWindowSec)
	}
}

// /metrics 来源白名单缺省覆盖回环、RFC1918、链路本地与 ULA，不含公网段。
func TestMetricsAllowedCIDRsDefaults(t *testing.T) {
	cfg, err := LoadFrom(baseSource())
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if cfg.MetricsAllowedCIDRs != DefaultMetricsAllowedCIDRs {
		t.Fatalf("字节级缺省 = %q, want %q", cfg.MetricsAllowedCIDRs, DefaultMetricsAllowedCIDRs)
	}
	var prefixes []netip.Prefix
	for _, part := range strings.Split(cfg.MetricsAllowedCIDRs, ",") {
		p, err := netip.ParsePrefix(strings.TrimSpace(part))
		if err != nil {
			t.Fatalf("解析缺省网段 %q: %v", part, err)
		}
		prefixes = append(prefixes, p)
	}
	allowed := func(addr string) bool {
		a := netip.MustParseAddr(addr)
		for _, p := range prefixes {
			if p.Contains(a) {
				return true
			}
		}
		return false
	}
	for _, addr := range []string{"127.0.0.1", "::1", "10.1.2.3", "172.16.0.1",
		"192.168.1.1", "169.254.1.1", "fc00::1", "fe80::1"} {
		if !allowed(addr) {
			t.Errorf("缺省白名单漏掉 %s", addr)
		}
	}
	for _, addr := range []string{"203.0.113.5", "8.8.8.8", "2001:db8::1"} {
		if allowed(addr) {
			t.Errorf("缺省白名单错误放行公网地址 %s", addr)
		}
	}
}

// 显式空白名单必须按 fail-closed 解释：设置但为空/纯空白 -> 空列表（全部拒绝）；
// 仅「未设置」才回退缺省白名单。
func TestMetricsAllowedCIDRsExplicitEmptyDoesNotFallBack(t *testing.T) {
	for _, raw := range []string{"", "   ", "	"} {
		src := baseSource()
		src["YIBAN_METRICS_ALLOWED_CIDRS"] = raw
		cfg, err := LoadFrom(src)
		if err != nil {
			t.Fatalf("LoadFrom(empty=%q): %v", raw, err)
		}
		if cfg.MetricsAllowedCIDRs != "" {
			t.Fatalf("显式设置 YIBAN_METRICS_ALLOWED_CIDRS=%q 得 %q, want 空串（空白名单全部拒绝）",
				raw, cfg.MetricsAllowedCIDRs)
		}
	}
	// 未设置仍回退缺省白名单。
	cfg, err := LoadFrom(baseSource())
	if err != nil {
		t.Fatalf("LoadFrom(unset): %v", err)
	}
	if cfg.MetricsAllowedCIDRs != DefaultMetricsAllowedCIDRs {
		t.Fatalf("未设置得 %q, want 缺省 %q", cfg.MetricsAllowedCIDRs, DefaultMetricsAllowedCIDRs)
	}
}
