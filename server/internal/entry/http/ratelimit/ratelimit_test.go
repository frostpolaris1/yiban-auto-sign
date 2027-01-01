package ratelimit

import (
	"net/netip"
	"strconv"
	"testing"
	"time"
)

// 桶满即放行，配额耗尽即拒绝，并给出等待时间。
// 假时钟推进一个补充周期后恢复放行。
func TestAllowBurstThenRefill(t *testing.T) {
	l, err := NewThrottle(Quota{PerMinute: 60, Burst: 2})
	if err != nil {
		t.Fatalf("NewThrottle: %v", err)
	}
	now := time.Date(2026, 10, 30, 8, 0, 0, 0, time.UTC)
	l.now = func() time.Time { return now }

	for i := 0; i < 2; i++ {
		if ok, _ := l.Allow("ip"); !ok {
			t.Fatalf("第 %d 次必须放行", i+1)
		}
	}
	ok, wait := l.Allow("ip")
	if ok {
		t.Fatal("配额耗尽必须拒绝")
	}
	if wait <= 0 || wait > 2*time.Second {
		t.Fatalf("等待 = %v, want (0, 2s]", wait)
	}

	now = now.Add(time.Second)
	if ok, _ := l.Allow("ip"); !ok {
		t.Fatal("推进一个补充周期后必须放行")
	}
}

// 连续拒绝不放贷：每次拒绝都取消预留，等待窗口不随打点推远。
func TestRefusalDoesNotBorrow(t *testing.T) {
	l, err := NewThrottle(Quota{PerMinute: 60, Burst: 1})
	if err != nil {
		t.Fatalf("NewThrottle: %v", err)
	}
	now := time.Date(2026, 10, 30, 8, 0, 0, 0, time.UTC)
	l.now = func() time.Time { return now }
	if ok, _ := l.Allow("ip"); !ok {
		t.Fatal("首次必须放行")
	}
	_, first := l.Allow("ip")
	for i := 0; i < 5; i++ {
		if ok, _ := l.Allow("ip"); ok {
			t.Fatal("配额耗尽必须拒绝")
		}
	}
	_, last := l.Allow("ip")
	if last > first+100*time.Millisecond {
		t.Fatalf("等待被推远：first=%v last=%v", first, last)
	}
}

// 空闲桶按 2 倍充满时间回收；键数上限淘汰最久未见者。
func TestSweepAndKeyCap(t *testing.T) {
	l, err := NewThrottle(Quota{PerMinute: 60, Burst: 1})
	if err != nil {
		t.Fatalf("NewThrottle: %v", err)
	}
	base := time.Date(2026, 10, 30, 8, 0, 0, 0, time.UTC)
	now := base
	l.now = func() time.Time { return now }
	l.Allow("old")
	now = base.Add(l.ttl + time.Second)
	l.sweepLocked(now)
	if len(l.buckets) != 0 {
		t.Fatalf("空闲桶未回收: %d", len(l.buckets))
	}

	l.maxKeys = 2
	for _, key := range []string{"a", "b", "c"} {
		l.Allow(key)
	}
	if len(l.buckets) > l.maxKeys {
		t.Fatalf("键数 = %d, want <= %d", len(l.buckets), l.maxKeys)
	}
}

// nil 限流器视为不限流：未装配的路由与单元测试保持原行为。
func TestNilLimiterAllows(t *testing.T) {
	var l *Throttle
	if ok, _ := l.Allow("x"); !ok {
		t.Fatal("nil 限流器必须放行")
	}
	var g *Guard
	if ok, _ := g.AllowIP("127.0.0.1:1", nil); !ok {
		t.Fatal("nil Guard 必须放行")
	}
	if ok, _ := g.AllowAccount("u1"); !ok {
		t.Fatal("nil Guard 必须放行")
	}
}

// PerMinute 非正即配置错误：失败关闭，不静默全放行。
func TestNewLimiterRejectsNonPositive(t *testing.T) {
	for _, p := range []int{0, -1} {
		if _, err := NewThrottle(Quota{PerMinute: p}); err == nil {
			t.Fatalf("PerMinute=%d 必须拒绝", p)
		}
	}
}

func mustPrefixes(t *testing.T, raw string) []Prefix {
	t.Helper()
	out, err := ParseTrustedProxies(raw)
	if err != nil {
		t.Fatalf("ParseTrustedProxies(%q): %v", raw, err)
	}
	return out
}

// 无可信代理：XFF 一律忽略，只认直连对端。
func TestClientIPIgnoresForwardedWithoutTrust(t *testing.T) {
	got := ClientIP("203.0.113.9:443", []string{"198.51.100.7"}, mustPrefixes(t, ""))
	if got != "203.0.113.9" {
		t.Fatalf("client ip = %q, want 直连对端", got)
	}
}

// 对端可信：从右往左取第一个不在可信表内的地址。
func TestClientIPWalksTrustedChain(t *testing.T) {
	trusted := mustPrefixes(t, "10.0.0.0/8, 192.0.2.0/24")
	got := ClientIP("10.1.2.3:443", []string{"198.51.100.7, 192.0.2.10"}, trusted)
	if got != "198.51.100.7" {
		t.Fatalf("client ip = %q, want 198.51.100.7", got)
	}
}

// 单条头部里有多跳时必须取最右的不可信地址：
// 最左值由客户端写入，代理只在右侧追加。
func TestClientIPUsesRightmostUntrustedHop(t *testing.T) {
	trusted := mustPrefixes(t, "10.0.0.0/8")
	for _, forwarded := range [][]string{
		{"203.0.113.7, 198.51.100.9"},
		{"203.0.113.7", "198.51.100.9"},
	} {
		got := ClientIP("10.1.2.3:443", forwarded, trusted)
		if got != "198.51.100.9" {
			t.Fatalf("forwarded=%v client ip = %q, want 最右不可信跳 198.51.100.9", forwarded, got)
		}
	}
}

// 全部可信或头部畸形：回退直连对端，绝不返回空串。
func TestClientIPFallsBackToPeer(t *testing.T) {
	trusted := mustPrefixes(t, "10.0.0.0/8")
	for _, forwarded := range [][]string{
		{"10.9.9.9"},
		{"not-an-ip"},
		nil,
	} {
		if got := ClientIP("10.1.2.3:443", forwarded, trusted); got != "10.1.2.3" {
			t.Fatalf("forwarded=%v client ip = %q, want 对端", forwarded, got)
		}
	}
}

// 裸 IP 按单机网段解析；非法条目即错。
func TestParseTrustedProxies(t *testing.T) {
	got := mustPrefixes(t, "127.0.0.1, 10.0.0.0/8")
	if len(got) != 2 {
		t.Fatalf("前缀数 = %d, want 2", len(got))
	}
	if got[0] != netip.MustParsePrefix("127.0.0.1/32") {
		t.Fatalf("裸 IP = %v, want /32", got[0])
	}
	if _, err := ParseTrustedProxies("10.0.0.0/33"); err == nil {
		t.Fatal("非法 CIDR 必须报错")
	}
	if _, err := ParseTrustedProxies("foo"); err == nil {
		t.Fatal("非法地址必须报错")
	}
}

// 可信对端判定：只认直连对端，不看转发头。
func TestIsTrustedPeer(t *testing.T) {
	trusted := mustPrefixes(t, "10.0.0.0/8, 127.0.0.1")
	cases := []struct {
		remote string
		want   bool
	}{
		{"10.1.2.3:443", true},
		{"127.0.0.1:1234", true},
		{"203.0.113.9:443", false},
		{"not-an-address", false},
	}
	for _, c := range cases {
		if got := IsTrustedPeer(c.remote, trusted); got != c.want {
			t.Fatalf("IsTrustedPeer(%q) = %v, want %v", c.remote, got, c.want)
		}
	}
}

// 登录每邮箱桶回归：窗口有界且会过期。
// 默认口径 10 次/分钟、burst 5：同归一邮箱第 6 次被拒，补充周期后恢复；
// 换一个邮箱或另一个 auth.* 域不受影响。
func TestLoginEmailBucketWindowBoundedAndExpires(t *testing.T) {
	l, err := NewThrottle(Quota{PerMinute: 10, Burst: 5})
	if err != nil {
		t.Fatalf("NewThrottle: %v", err)
	}
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	l.now = func() time.Time { return now }
	g := &Guard{Account: l}
	email := "victim@example.com"
	for i := 0; i < 5; i++ {
		if ok, _ := g.AllowAccountIn("auth.login", email); !ok {
			t.Fatalf("第 %d 次登录桶必须放行", i+1)
		}
	}
	ok, wait := g.AllowAccountIn("auth.login", email)
	if ok {
		t.Fatal("同一邮箱第 6 次必须被拒")
	}
	// 10/分钟 = 6s 补 1 个令牌；等待必须有界且不超过一个补充周期。
	if wait <= 0 || wait > 6*time.Second {
		t.Fatalf("等待 = %v, want (0, 6s]", wait)
	}
	// 桶不等于永久封禁：推进一个补充周期后恢复。
	now = now.Add(wait)
	if ok, _ := g.AllowAccountIn("auth.login", email); !ok {
		t.Fatal("窗口滑过后同一邮箱必须恢复放行")
	}
	// 别的邮箱不受影响。
	if ok, _ := g.AllowAccountIn("auth.login", "other@example.com"); !ok {
		t.Fatal("另一邮箱被误限")
	}
	// 另一 auth.* 域（例如 forgot）不共用登录桶。
	if ok, _ := g.AllowAccountIn("auth.forgot", email); !ok {
		t.Fatal("forgot 域与登录域不应共用桶")
	}
}

// 注册每 IP 滑动窗口桶：5 次/10 分钟内第 6 次拒绝，整窗滑过后恢复；
// 不同 IP 独立；表规模有界。
func TestWindowThrottleWindowExpiresAndBounded(t *testing.T) {
	l, err := NewWindowThrottle(5, 10*time.Minute)
	if err != nil {
		t.Fatalf("NewWindowThrottle: %v", err)
	}
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	l.now = func() time.Time { return now }
	for i := 0; i < 5; i++ {
		if ok, _ := l.Allow("198.51.100.7"); !ok {
			t.Fatalf("窗口内第 %d 次必须放行", i+1)
		}
	}
	ok, wait := l.Allow("198.51.100.7")
	if ok {
		t.Fatal("第 6 次必须被拒")
	}
	if wait <= 0 || wait > 10*time.Minute {
		t.Fatalf("等待 = %v, want (0, 10m]", wait)
	}
	if ok, _ := l.Allow("198.51.100.8"); !ok {
		t.Fatal("不同 IP 被误限")
	}
	now = now.Add(10*time.Minute - time.Second)
	if ok, _ := l.Allow("198.51.100.7"); ok {
		t.Fatal("窗口未滑过不得提前恢复")
	}
	now = now.Add(time.Second)
	if ok, _ := l.Allow("198.51.100.7"); !ok {
		t.Fatal("窗口滑过后必须恢复")
	}

	// 表规模有界：超过上限后条目数不增长。
	for i := 0; i < defaultMaxKeys+64; i++ {
		l.Allow("key-" + strconv.Itoa(i))
	}
	if len(l.marks) > defaultMaxKeys {
		t.Fatalf("窗口表条目 = %d, want <= %d", len(l.marks), defaultMaxKeys)
	}
}

func TestNewWindowThrottleRejectsBadArguments(t *testing.T) {
	if _, err := NewWindowThrottle(0, time.Minute); err == nil {
		t.Fatal("limit=0 必须被拒绝")
	}
	if _, err := NewWindowThrottle(1, 0); err == nil {
		t.Fatal("window=0 必须被拒绝")
	}
	var nilThrottle *WindowThrottle
	if ok, _ := nilThrottle.Allow("x"); !ok {
		t.Fatal("nil WindowThrottle 必须放行")
	}
}

// IPv4 映射地址归一：peer 与 XFF 每一跳都先 Unmap 再判可信与返回，
// 且 127.0.0.1 与 ::ffff:127.0.0.1 落入同一个按 IP 的限流桶。
func TestClientIPUnmapsIPv4MappedAddresses(t *testing.T) {
	if got := ClientIP("[::ffff:127.0.0.1]:1234", nil, nil); got != "127.0.0.1" {
		t.Fatalf("映射回环 peer = %q, want 127.0.0.1", got)
	}
	trusted, err := ParseTrustedProxies("10.0.0.0/8")
	if err != nil {
		t.Fatalf("ParseTrustedProxies: %v", err)
	}
	// 映射形式的私网可信代理必须被认作可信，并采信公网 XFF。
	if got := ClientIP("[::ffff:10.0.0.5]:1234", []string{"203.0.113.9"}, trusted); got != "203.0.113.9" {
		t.Fatalf("映射代理 + 公网 XFF = %q, want 203.0.113.9", got)
	}
	// XFF 跳本身是映射形式也要归一到 v4。
	loopbackTrusted, err := ParseTrustedProxies("127.0.0.1/32")
	if err != nil {
		t.Fatalf("ParseTrustedProxies: %v", err)
	}
	if got := ClientIP("127.0.0.1:1234", []string{"::ffff:10.0.0.7"}, loopbackTrusted); got != "10.0.0.7" {
		t.Fatalf("映射 XFF 跳 = %q, want 10.0.0.7", got)
	}
	// 同一客户端两种写法共用同一个限流桶。
	throttle, err := NewThrottle(Quota{PerMinute: 1, Burst: 1})
	if err != nil {
		t.Fatalf("NewThrottle: %v", err)
	}
	g := &Guard{IP: throttle}
	if ok, _ := g.AllowIP("127.0.0.1:1111", nil); !ok {
		t.Fatal("127.0.0.1 首次必须放行")
	}
	if ok, _ := g.AllowIP("[::ffff:127.0.0.1]:2222", nil); ok {
		t.Fatal("::ffff:127.0.0.1 应复用 127.0.0.1 的桶并命中限流")
	}
}
