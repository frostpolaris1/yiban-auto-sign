package edge

// 边缘暴露判据的表驱动测试。
//
// # 覆盖
// 回环放行、三种前置形态放行、未声明拒绝、plain-http-dev 的环境边界、
// loopback 声明与地址矛盾、未知形态、未指定地址与畸形地址。
// 判据只认 Reason；文案由 Explain 负责，另有最小断言。

import (
	"strings"
	"testing"
)

func TestJudgeBranches(t *testing.T) {
	cases := []struct {
		name   string
		addr   string
		mode   string
		env    string
		allow  bool
		reason Reason
	}{
		{"loopback-auto", "127.0.0.1:47183", "", "production", true, ReasonLoopback},
		{"loopback-v6", "[::1]:47183", ModeAuto, "production", true, ReasonLoopback},
		{"loopback-localhost", "localhost:47183", ModeAuto, "production", true, ReasonLoopback},
		{"loopback-whole-127-8", "127.9.9.9:47183", ModePlainHTTPDev, "production", true, ReasonLoopback},
		{"loopback-mapped-v4", "[::ffff:127.0.0.1]:47183", ModeAuto, "production", true, ReasonLoopback},
		// 通配不算回环：`*.localhost` 可被解析到公网，字面判据不放行。
		{"sub-localhost-not-loopback", "evil.localhost:8080", ModeAuto, "production", false, ReasonUndeclared},
		{"sub-localhost-declared", "sub.localhost:8080", ModeProxyTLS, "production", true, ReasonDeclaredFront},
		{"public-proxy-tls", "0.0.0.0:8080", ModeProxyTLS, "production", true, ReasonDeclaredFront},
		{"public-tunnel", "10.0.0.5:8080", ModeTunnel, "production", true, ReasonDeclaredFront},
		{"public-vpn", "192.0.2.10:8080", ModeVPN, "production", true, ReasonDeclaredFront},
		{"public-auto", "0.0.0.0:8080", ModeAuto, "production", false, ReasonUndeclared},
		{"public-empty-mode", "0.0.0.0:8080", "", "production", false, ReasonUndeclared},
		{"public-plain-dev", "0.0.0.0:8080", ModePlainHTTPDev, "development", true, ReasonPlainHTTPDev},
		{"public-plain-test", "0.0.0.0:8080", ModePlainHTTPDev, "test", true, ReasonPlainHTTPDev},
		{"public-plain-production", "0.0.0.0:8080", ModePlainHTTPDev, "production", false, ReasonPublicPlaintext},
		{"public-plain-staging", "0.0.0.0:8080", ModePlainHTTPDev, "staging", false, ReasonPublicPlaintext},
		{"public-plain-no-env", "0.0.0.0:8080", ModePlainHTTPDev, "", false, ReasonPublicPlaintext},
		{"public-mode-loopback", "0.0.0.0:8080", ModeLoopback, "production", false, ReasonModeMismatch},
		{"unknown-mode-loopback", "127.0.0.1:47183", "trust-me", "production", false, ReasonUnknownMode},
		{"unknown-mode-public", "0.0.0.0:8080", "trust-me", "production", false, ReasonUnknownMode},
		{"unspecified-v6", "[::]:8080", ModeAuto, "production", false, ReasonUndeclared},
		{"empty-host", ":8080", ModeAuto, "production", false, ReasonUndeclared},
		{"malformed-addr", "not-an-addr", ModeAuto, "production", false, ReasonUndeclared},
		{"malformed-addr-declared", "not-an-addr", ModeProxyTLS, "production", true, ReasonDeclaredFront},
		{"mode-case-and-space", "0.0.0.0:8080", " Proxy-TLS ", "production", true, ReasonDeclaredFront},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := Judge(tc.addr, tc.mode, tc.env)
			if v.Allowed != tc.allow || v.Reason != tc.reason {
				t.Fatalf("Judge(%q, %q, %q) = allowed=%v reason=%s mode=%s, want allowed=%v reason=%s",
					tc.addr, tc.mode, tc.env, v.Allowed, v.Reason, v.Mode, tc.allow, tc.reason)
			}
		})
	}
}

// TestExplainMentionsPrerequisite 钉住 WARN 文案的可执行前提：
// 放行形态必须点名 TLS/VPN，拒绝形态必须给可操作的修复方向。
func TestExplainMentionsPrerequisite(t *testing.T) {
	cases := []struct {
		addr       string
		mode       string
		env        string
		wantDetail string
		wantHint   string
	}{
		{"0.0.0.0:8080", ModeProxyTLS, "production", "TLS/VPN", ""},
		{"0.0.0.0:8080", ModeTunnel, "production", "TLS/VPN", ""},
		{"0.0.0.0:8080", ModeVPN, "production", "TLS/VPN", ""},
		{"0.0.0.0:8080", ModePlainHTTPDev, "development", "仅限开发/测试", ""},
		{"0.0.0.0:8080", ModeAuto, "production", "未声明", "127.0.0.1"},
		{"0.0.0.0:8080", ModePlainHTTPDev, "production", "plain-http-dev", "proxy-tls"},
		{"0.0.0.0:8080", ModeLoopback, "production", "loopback", "127.0.0.1"},
		{"127.0.0.1:47183", "bogus", "production", "不是可选值", "plain-http-dev"},
		{"127.0.0.1:47183", ModeAuto, "production", "回环", ""},
	}
	for _, tc := range cases {
		t.Run(tc.mode+"-"+tc.env, func(t *testing.T) {
			detail, hint := Explain(Judge(tc.addr, tc.mode, tc.env), tc.addr, tc.env)
			if !strings.Contains(detail, tc.wantDetail) {
				t.Fatalf("detail %q 缺 %q", detail, tc.wantDetail)
			}
			if tc.wantHint != "" && !strings.Contains(hint, tc.wantHint) {
				t.Fatalf("hint %q 缺 %q", hint, tc.wantHint)
			}
			if tc.wantHint == "" && hint != "" {
				t.Fatalf("放行形态不应给修复提示，got %q", hint)
			}
		})
	}
}

func TestModesClosedSet(t *testing.T) {
	want := []string{ModeAuto, ModeLoopback, ModeProxyTLS, ModeTunnel, ModeVPN, ModePlainHTTPDev}
	got := Modes()
	if len(got) != len(want) {
		t.Fatalf("Modes() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Modes()[%d] = %q, want %q", i, got[i], want[i])
		}
		if !IsKnownMode(got[i]) {
			t.Fatalf("IsKnownMode(%q) = false", got[i])
		}
	}
	if IsKnownMode("") || IsKnownMode("trust-me") {
		t.Fatal("空或未知形态不得判为已知")
	}
}
