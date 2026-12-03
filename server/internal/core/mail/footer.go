package mail

// 邮件页脚的官方站点与免费声明。
//
// # 功能
// ServiceFooter 把配置里的官方域名表编成邮件正文尾部的固定两行：
// 「官方站点：…」与「本服务永久免费，不会索要密码」。
// 重置邮件与通知邮件共用这一个事实源：两处文案分叉即是钓鱼模板。
//
// # 归属
// core 层纯文本装配。app/auth 与 app/notify 互不 import，
// 但都已依赖本包——页脚文案住在这里，两边取同一形状。
//
// # 口径
// 免费声明行永远存在：YIBAN_SERVICE_FREE 关掉的是对外承诺字段，
// 不是反诈骗提示——「不免费」恰恰更不能省掉这句。
// 域名表逐项去空白、丢空项；全部为空时省略官方站点行，
// 而不是回一行「官方站点：」（空列表不是地址）。
// 域名表原样输出：这是展示值，不做形状校验与规范化。

import (
	"strings"
)

// serviceFreeLine 是邮件页脚的免费声明行（固定文案）。
const serviceFreeLine = "本服务永久免费，不会索要密码"

// ServiceFooter 返回服务声明页脚；结果可追加到任意正文之后。
// 返回值不含首尾换行：追加方自己控制空行节奏。
func ServiceFooter(domains []string) string {
	var lines []string
	if list := joinDomains(domains); list != "" {
		lines = append(lines, "官方站点："+list)
	}
	lines = append(lines, serviceFreeLine)
	return strings.Join(lines, "\n")
}

// joinDomains 归一化域名表并用顿号连接；无有效项时回空串。
func joinDomains(domains []string) string {
	var items []string
	for _, domain := range domains {
		if d := strings.TrimSpace(domain); d != "" {
			items = append(items, d)
		}
	}
	return strings.Join(items, "、")
}
