package mail

// ServiceFooter 的纯文本测试。
//
// 口径：钉住页脚形状——域名行、顿号连接、空白项丢弃、免费行恒在。
// 文案本身是对外承诺，形状与顺序都在这里定型。

import (
	"strings"
	"testing"
)

func TestServiceFooterWithDomains(t *testing.T) {
	got := ServiceFooter([]string{"one.example.test", "  ", "two.example.test"})
	want := "官方站点：one.example.test、two.example.test\n本服务永久免费，不会索要密码"
	if got != want {
		t.Fatalf("ServiceFooter = %q, want %q", got, want)
	}
}

func TestServiceFooterAlwaysHasFreeLine(t *testing.T) {
	for _, domains := range [][]string{nil, {}, {" ", ""}} {
		got := ServiceFooter(domains)
		if got != "本服务永久免费，不会索要密码" {
			t.Fatalf("ServiceFooter(%v) = %q, want 只剩免费声明行", domains, got)
		}
		if strings.Contains(got, "官方站点：") {
			t.Fatalf("无有效域名时不得出现官方站点行：%q", got)
		}
	}
}
