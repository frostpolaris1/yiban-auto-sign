package config

// 公开声明面三键的读取测试。
//
// 口径：域名表是展示值——只归一化（去空白、丢空项），不校验形状；
// 免费声明缺省为真；举报联系方式原样 Trim。非法布尔值必须报错，
// 不得静默回退缺省。

import (
	"testing"
)

func TestSiteMetaDefaults(t *testing.T) {
	src := baseSource()
	cfg, err := LoadFrom(src)
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if len(cfg.OfficialDomains) != 0 {
		t.Fatalf("OfficialDomains = %v, want empty", cfg.OfficialDomains)
	}
	if cfg.ReportContact != "" {
		t.Fatalf("ReportContact = %q, want empty", cfg.ReportContact)
	}
	if !cfg.ServiceFree {
		t.Fatal("ServiceFree = false, want true（缺省必须为真）")
	}
}

func TestOfficialDomainsParsing(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want []string
	}{
		{"blank", "", nil},
		{"only separators", " , , ", nil},
		{"single", "one.example.com", []string{"one.example.com"}},
		{"trim and drop empties", "a.example.com, b.example.com ,, ", []string{"a.example.com", "b.example.com"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := baseSource()
			src["YIBAN_OFFICIAL_DOMAINS"] = tc.raw
			cfg, err := LoadFrom(src)
			if err != nil {
				t.Fatalf("LoadFrom: %v", err)
			}
			if len(cfg.OfficialDomains) != len(tc.want) {
				t.Fatalf("OfficialDomains = %v, want %v", cfg.OfficialDomains, tc.want)
			}
			for i := range tc.want {
				if cfg.OfficialDomains[i] != tc.want[i] {
					t.Fatalf("OfficialDomains = %v, want %v", cfg.OfficialDomains, tc.want)
				}
			}
		})
	}
}

func TestServiceFreeAndReportContact(t *testing.T) {
	src := baseSource()
	src["YIBAN_SERVICE_FREE"] = "false"
	src["YIBAN_REPORT_CONTACT"] = "  abuse@example.invalid  "
	cfg, err := LoadFrom(src)
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if cfg.ServiceFree {
		t.Fatal("ServiceFree = true, want false")
	}
	if cfg.ReportContact != "abuse@example.invalid" {
		t.Fatalf("ReportContact = %q, want 首尾空白已去", cfg.ReportContact)
	}
}

func TestServiceFreeRejectsBadBool(t *testing.T) {
	src := baseSource()
	src["YIBAN_SERVICE_FREE"] = "maybe"
	if _, err := LoadFrom(src); err == nil {
		t.Fatal("YIBAN_SERVICE_FREE=maybe 必须报错，不得静默回退缺省")
	}
}
