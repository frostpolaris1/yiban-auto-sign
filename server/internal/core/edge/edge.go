// Package edge 判定服务监听地址与部署形态是否允许明文暴露。
//
// # 功能
// 把 YIBAN_HTTP_ADDR、YIBAN_EDGE_MODE 与 YIBAN_ENV 折成一个判据：
// 回环监听一律放行；非回环监听必须有显式形态（TLS 反代、Tunnel、VPN），
// 或仅在 development/test 下用 plain-http-dev 显式放行。
// 判据只做字符串与 IP 分类，不探测网络、不读环境。
//
// # 归属
// core 纯逻辑包。adapters/config 用它在启动时拒绝公网明文；
// app/selfcheck 与 cmd/cli/doctor 用同一判据生成报告。
//
// # 复用
// Mode* 常量、Modes、Verdict、Reason、Judge、Explain。
//
// # 口径
// 未声明形态（空或 auto）在非回环地址上判拒绝：缺省必须安全。
// 形态闭集只在这里定义；配置名册与读取规格共用 Modes()。
// auto 与 loopback 是显式声明：loopback 声明却监听非回环地址同样拒绝。
package edge

import (
	"net"
	"net/netip"
	"strings"
)

// 部署形态闭集。auto 表示未声明。
const (
	// ModeAuto 是缺省：非回环监听即拒绝，逼迫部署方显式选择。
	ModeAuto = "auto"
	// ModeLoopback 声明只绑本机回环，由同机进程转发。
	ModeLoopback = "loopback"
	// ModeProxyTLS 声明前面有 TLS 反向代理。
	ModeProxyTLS = "proxy-tls"
	// ModeTunnel 声明前面有 Cloudflare Tunnel 等隧道（源站隐藏）。
	ModeTunnel = "tunnel"
	// ModeVPN 声明前面有 VPN 或内网，公网不可直达。
	ModeVPN = "vpn"
	// ModePlainHTTPDev 显式允许开发/测试下的明文暴露。
	ModePlainHTTPDev = "plain-http-dev"
)

// Modes 返回形态闭集（顺序即文档顺序）。
func Modes() []string {
	return []string{ModeAuto, ModeLoopback, ModeProxyTLS, ModeTunnel, ModeVPN, ModePlainHTTPDev}
}

// Reason 是判定原因码。上层按原因码选文案，不解析文字。
type Reason string

// 判定原因码。
const (
	// ReasonLoopback 表示地址只绑回环，任意已知形态都放行。
	ReasonLoopback Reason = "loopback"
	// ReasonDeclaredFront 表示非回环监听已声明前置 TLS/Tunnel/VPN。
	ReasonDeclaredFront Reason = "declared-front"
	// ReasonPlainHTTPDev 表示非回环监听在开发/测试下显式用明文形态放行。
	ReasonPlainHTTPDev Reason = "plain-http-dev"
	// ReasonUndeclared 表示非回环监听且未声明形态（auto）。
	ReasonUndeclared Reason = "undeclared"
	// ReasonPublicPlaintext 表示 plain-http-dev 用在 production 等非开发环境。
	ReasonPublicPlaintext Reason = "public-plaintext"
	// ReasonModeMismatch 表示声明 loopback 却监听非回环地址。
	ReasonModeMismatch Reason = "mode-mismatch"
	// ReasonUnknownMode 表示形态不在闭集内。
	ReasonUnknownMode Reason = "unknown-mode"
)

// Verdict 是一次暴露判定。
type Verdict struct {
	// Allowed 为 false 时调用方必须拒绝启动或报 FAIL。
	Allowed bool
	// Reason 是稳定原因码。
	Reason Reason
	// Loopback 报告监听地址是否只绑本机回环。
	Loopback bool
	// Mode 是归一后的形态；未知值原样保留，供报错点名。
	Mode string
}

// Judge 判定 addr（host:port）在 mode/env 下是否允许。
//
// 判据：
//   - 形态不在闭集内即拒绝（loopback 地址也不例外：配置本身已不可用）。
//   - 地址只绑回环即放行，与形态无关。
//   - 非回环：proxy-tls/tunnel/vpn 放行；plain-http-dev 只在
//     development/test 放行；auto 与 loopback 拒绝。
//
// addr 形状无法解析时按非回环处理：fail-closed 不把未知当安全。
func Judge(addr, mode, env string) Verdict {
	normalized := normalizeMode(mode)
	v := Verdict{Mode: normalized}
	if !IsKnownMode(normalized) {
		v.Reason = ReasonUnknownMode
		return v
	}
	v.Loopback = IsLoopbackAddr(addr)
	if v.Loopback {
		v.Allowed = true
		v.Reason = ReasonLoopback
		return v
	}
	switch normalized {
	case ModeProxyTLS, ModeTunnel, ModeVPN:
		v.Allowed = true
		v.Reason = ReasonDeclaredFront
	case ModePlainHTTPDev:
		if env == "development" || env == "test" {
			v.Allowed = true
			v.Reason = ReasonPlainHTTPDev
			return v
		}
		v.Reason = ReasonPublicPlaintext
	case ModeLoopback:
		v.Reason = ReasonModeMismatch
	default:
		v.Reason = ReasonUndeclared
	}
	return v
}

// Explain 把判定折成运维报告用的事实与修复提示。
// addr 与 env 只用于点名；判定本身已由 Judge 完成。
func Explain(v Verdict, addr, env string) (detail, hint string) {
	list := addr + "（非回环）"
	if v.Loopback {
		list = addr + "（回环）"
	}
	switch v.Reason {
	case ReasonLoopback:
		return "监听 " + list + "；形态 " + v.Mode + " 不需要前置代理", ""
	case ReasonDeclaredFront:
		return "监听 " + list + "，形态 " + v.Mode +
			"；WARN 前面必须有 TLS/VPN 终结，否则仍是公网明文", ""
	case ReasonPlainHTTPDev:
		return "监听 " + list + "，形态 plain-http-dev、环境 " + env +
			"；WARN 仅限开发/测试，公网暴露必须 TLS", ""
	case ReasonUndeclared:
		return "监听 " + list + "，但未声明 YIBAN_EDGE_MODE（auto）",
			"改 YIBAN_HTTP_ADDR=127.0.0.1:47183 由本机反代转发，或显式设 " +
				"YIBAN_EDGE_MODE=proxy-tls|tunnel|vpn（前方必须有 TLS/VPN）"
	case ReasonPublicPlaintext:
		return "监听 " + list + "，plain-http-dev 只允许 development/test，当前环境 " + envLabel(env),
			"显式设 YIBAN_EDGE_MODE=proxy-tls|tunnel|vpn 并把监听改回回环；" +
				"公网明文不是可上线形态"
	case ReasonModeMismatch:
		return "监听 " + list + "，但 YIBAN_EDGE_MODE=loopback 声明只绑回环",
			"改 YIBAN_HTTP_ADDR=127.0.0.1:47183，或改 YIBAN_EDGE_MODE=proxy-tls|tunnel|vpn"
	default:
		return "YIBAN_EDGE_MODE=" + v.Mode + " 不是可选值",
			"改用 " + strings.Join(Modes(), "/")
	}
}

// IsKnownMode 报告形态是否在闭集内。
func IsKnownMode(mode string) bool {
	for _, allowed := range Modes() {
		if mode == allowed {
			return true
		}
	}
	return false
}

// IsLoopbackAddr 报告 host:port 的主机是否只指向本机回环。
// 空主机（":8080" 绑全部接口）与未指定地址（0.0.0.0、::）都不算回环；
// 形状无法解析时同样不算。
func IsLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return false
	}
	return IsLoopbackHost(host)
}

// IsLoopbackHost 报告主机名是否本机回环。
// 只认字面 localhost（含尾点）、127.0.0.0/8、::1 与 v4-mapped 字面量。
// **不**认 `*.localhost`：监听地址按字面判，通配会把可公网解析的
// `evil.localhost` 当回环放行（理论 fail-open）。
func IsLoopbackHost(host string) bool {
	name := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if name == "" {
		return false
	}
	if name == "localhost" {
		return true
	}
	// IPv6 zone（::1%lo）不参与回环判定，去掉再解析。
	if i := strings.IndexByte(name, '%'); i >= 0 {
		name = name[:i]
	}
	ip, err := netip.ParseAddr(name)
	if err != nil {
		return false
	}
	return ip.Unmap().IsLoopback()
}

// normalizeMode 归一形态：空值即 auto，大小写与首尾空白不敏感。
func normalizeMode(mode string) string {
	m := strings.ToLower(strings.TrimSpace(mode))
	if m == "" {
		return ModeAuto
	}
	return m
}

// envLabel 把空环境名显示为「未设置」，其余原样。
func envLabel(env string) string {
	if env == "" {
		return "未设置"
	}
	return env
}
