// 子命令共用的 FlagSet 构造。
package main

import (
	"flag"
	"fmt"
	"io"
	"strings"
)

// newFlagSet 构造 ContinueOnError 的 FlagSet，错误输出定向到 out。
// 各子命令在 Parse 失败时自行返回退出码 2。
func newFlagSet(name string, out io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(out)
	return fs
}

// warnDSNFlag 在命令行显式传入 --dsn 时向 stderr 打一条风险警告。
// 连接串含口令，走 argv 会暴露在进程列表与 shell 历史；参数为兼容既有调用保留，
// 推荐优先使用环境变量 YIBAN_DATABASE_URL。
func warnDSNFlag(w io.Writer, command, value string) {
	if w == nil || strings.TrimSpace(value) == "" {
		return
	}
	_, _ = fmt.Fprintf(w,
		"%s: 警告：通过 --dsn 传入的数据库连接串（含口令）可能进入进程列表与 shell 历史；请优先使用环境变量 YIBAN_DATABASE_URL\n",
		command)
}
