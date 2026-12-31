package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mkdirs(t *testing.T, root string, dirs ...string) {
	t.Helper()
	for _, dir := range dirs {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLoadRulesRejectsEmptyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "structure.tsv")
	writeFile(t, path, "# only a comment\n")
	if _, err := loadRules(path); err == nil {
		t.Fatal("empty rules must fail")
	}
}

func TestLoadRulesRejectsEmptyAllowlist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "structure.tsv")
	writeFile(t, path, "ui/src\t\tnote\n")
	if _, err := loadRules(path); err == nil {
		t.Fatal("empty allowlist must fail")
	}
}

func TestLoadRulesRejectsUnknownScope(t *testing.T) {
	path := filepath.Join(t.TempDir(), "structure.tsv")
	for _, scope := range []string{"ui/srcx", "server/internals", "server"} {
		writeFile(t, path, scope+"\ta\tnote\n")
		if _, err := loadRules(path); err == nil {
			t.Fatalf("scope %q must fail", scope)
		}
	}
}

func TestLoadRulesParsesOptionalScope(t *testing.T) {
	path := filepath.Join(t.TempDir(), "structure.tsv")
	writeFile(t, path, "root\tserver,ui\tnote\n?server/internal/app\tauth\tnote\n")
	rules, err := loadRules(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 2 || !rules[1].optional || rules[1].scope != "server/internal/app" {
		t.Fatalf("unexpected rules: %#v", rules)
	}
}

func TestCheckAllowlistFlagsUnregistered(t *testing.T) {
	root := t.TempDir()
	mkdirs(t, root, "server/core", "server/stray")
	rules := []rule{{scope: "server", allow: map[string]bool{"core": true}}}
	problems, seen, err := checkAllowlist(root, rules)
	if err != nil {
		t.Fatal(err)
	}
	if seen != 1 || len(problems) != 1 || !strings.Contains(problems[0], "stray") {
		t.Fatalf("seen=%d problems=%#v", seen, problems)
	}
}

func TestCheckAllowlistAcceptsRegistered(t *testing.T) {
	root := t.TempDir()
	mkdirs(t, root, "server/core")
	rules := []rule{{scope: "server", allow: map[string]bool{"core": true}}}
	problems, seen, err := checkAllowlist(root, rules)
	if err != nil {
		t.Fatal(err)
	}
	if seen != 1 || len(problems) != 0 {
		t.Fatalf("seen=%d problems=%#v", seen, problems)
	}
}

func TestCheckAllowlistMissingScope(t *testing.T) {
	root := t.TempDir()
	mkdirs(t, root, "server/core")
	rules := []rule{
		{scope: "server", allow: map[string]bool{"core": true}},
		{scope: "server/internal", allow: map[string]bool{"app": true}},
		{scope: "ui/src", optional: true, allow: map[string]bool{"app": true}},
	}
	problems, seen, err := checkAllowlist(root, rules)
	if err != nil {
		t.Fatal(err)
	}
	if seen != 1 {
		t.Fatalf("seen = %d, want 1", seen)
	}
	if len(problems) != 1 || !strings.Contains(problems[0], "server/internal: scope is missing") {
		t.Fatalf("problems = %#v", problems)
	}
}

func TestCheckAllowlistSkipsDotDirsAtRoot(t *testing.T) {
	root := t.TempDir()
	mkdirs(t, root, ".github", ".beads", "server")
	rules := []rule{{scope: "root", allow: map[string]bool{"server": true}}}
	problems, _, err := checkAllowlist(root, rules)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 0 {
		t.Fatalf("problems = %#v", problems)
	}
}

func TestCheckFrontendRules(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "ui", "src")
	writeFile(t, filepath.Join(src, "pages", "Dashboard.tsx"), "export const Dashboard = 1\n")
	writeFile(t, filepath.Join(src, "components", "ui", "Bad.tsx"), "export default Bad\n")
	writeFile(t, filepath.Join(src, "features", "Auth", "a.ts"), "export const a = 1\n")
	writeFile(t, filepath.Join(src, "lib", "ok.ts"), "export const ok = 1\n")

	problems, err := checkFrontend(root)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(problems, "\n")
	for _, want := range []string{
		"page files must be named",
		"use named exports",
		"directory name must be lowercase",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "lib/ok.ts") {
		t.Fatalf("clean file reported:\n%s", joined)
	}
}

func TestCheckFrontendAcceptsCleanTree(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "ui", "src")
	writeFile(t, filepath.Join(src, "pages", "DashboardPage.tsx"), "export const DashboardPage = 1\n")
	writeFile(t, filepath.Join(src, "features", "auth", "LoginForm.tsx"), "export const LoginForm = 1\n")
	writeFile(t, filepath.Join(src, "components", "ui", "Button.tsx"), "export const Button = 1\n")

	problems, err := checkFrontend(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 0 {
		t.Fatalf("problems = %#v", problems)
	}
}

// 已存在但空的前端目录**不得通过**。
func TestCheckFrontendEmptyScanFails(t *testing.T) {
	root := t.TempDir()
	mkdirs(t, root, "ui/src/app")
	problems, err := checkFrontend(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 1 || !strings.Contains(problems[0], "no TypeScript files") {
		t.Fatalf("problems = %#v", problems)
	}
}

// 受管 scope 清单是钉子：删 scope 或改 scope 名必须同步改这里。
// 删一条 scope 等于把该目录从结构门里摘掉（其下新目录全放行），
// 必须是一次显式决定，而不是一次静默的绿。
func TestStructureScopesPinned(t *testing.T) {
	want := []string{
		"root",
		"server/internal",
		"server/cmd",
		"server/migrations",
		"server/internal/core",
		"server/internal/app",
		"server/internal/adapters",
		"server/internal/entry/http",
		"ui/src",
		"ui/src/features",
		"ui/src/components",
	}
	rules, err := loadRules(filepath.Join("..", "..", "structure.tsv"))
	if err != nil {
		t.Fatalf("load structure: %v", err)
	}
	if len(rules) != len(want) {
		t.Fatalf("structure has %d scopes, pinned list has %d; add or remove must update this list",
			len(rules), len(want))
	}
	for i, r := range rules {
		if r.scope != want[i] {
			t.Fatalf("scope %d = %q, pinned %q; rename must be an explicit decision",
				i, r.scope, want[i])
		}
	}
}

// 结构表整行快照：scope、allowlist 与 optional 的改动都要显式决定。
// 只钉 scope 序列会让 allowlist 的删项静默通过。
func TestStructureRowsPinned(t *testing.T) {
	rules, err := loadRules(filepath.Join("..", "..", "structure.tsv"))
	if err != nil {
		t.Fatalf("load structure: %v", err)
	}
	h := sha256.New()
	for _, r := range rules {
		keys := make([]string, 0, len(r.allow)+len(r.optionalAllow))
		for k := range r.allow {
			keys = append(keys, k)
		}
		// 可选 token 带 ? 前缀进快照：去掉 ? 是显式决定，不能静默。
		for k := range r.optionalAllow {
			keys = append(keys, "?"+k)
		}
		sort.Strings(keys)
		_, _ = fmt.Fprintf(h, "%s\t%s\t%t\t%s\n", r.scope, strings.Join(keys, ","), r.optional, r.note)
	}
	got := hex.EncodeToString(h.Sum(nil))
	// update-u1：server/internal 增 buildinfo（编译期版本身份），
	// server/internal/app 增 updatecheck（一键更新自检），
	// server/internal/core 增 fsperm（doctor 与 selfcheck 共用的 POSIX 判权）。
	// parity-be-a2：core 增 notify；app 增 notify/settings；
	// entry/http 增 settings/audit（2ws A 的四个端点）。
	// arch-p0-config：server/internal 增 configdata（go:embed 的配置名册）。
	// 用户签到日历：app 与 entry/http 各增 calendar（只读面）。
	// arch-a1b：app 的 updatecheck 改名 selfcheck、admin 改名 schooladmin；
	// entry/http 的 settings 拆为 notify 与 system（路由与形状不变）。
	// kqa（2d webhook 渠道）：core 与 adapters 各增 webhook（端口/词表与出口实现）。
	// R3（审计锚点）：adapters 增 anchor（库外锚点文件读写）。
	// admin-ia-b1：ui/src/features 增 queue（三组待办工作台）。
	// admin-ia-b2：ui/src/features 增 audit（审计台账）。
	// admin-ia-b3：ui/src/features 的 run 合并改名为 logs（签到台账）。
	// admin-ia-04b：ui/src/features 的 schedule 迁入 system/plans（系统设置）。
	// admin-inbox：ui/src/features 增 notify（顶栏通知收件箱）。
	// admin-search-06：ui/src/features 增 search（顶栏全局搜索面板）。
	// user-app：ui/src/features 增 me（我的区），components/shell 增 UserAppShell。
	// turnstile：adapters 增 turnstile（公开注册的 siteverify 出口）。
	// edge：core 增 edge（部署形态与公网明文判据）。
	// 2026-11-27 PR2：旧线目录已删，root 行同步移除对应 token。
	// 2026-11-29 metrics：adapters 增 metrics（Prometheus 埋点适配器，
	// 用户批准豁免「服务端零新依赖」口径后引入 client_golang）。
	// edge：core 增 edge（部署形态与公网明文判据），随本合并一并钉入。
	// user-next：ui/src 允许 user-next 层。
	const want = "908c07ef5918fc334fb3c2532e4390cb6bc6f8ab49ec7e91dc54cebbce703ca9"
	if got != want {
		t.Fatalf("structure 内容变了（hash %s）；确认改动后更新 TestStructureRowsPinned 的哈希", got)
	}
}

func TestLoadRulesParsesOptionalToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "structure.tsv")
	writeFile(t, path, "root\tserver,?data\tnote\n")
	rules, err := loadRules(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 1 {
		t.Fatalf("rules = %#v", rules)
	}
	if !rules[0].allow["server"] {
		t.Fatal("server must be required")
	}
	if rules[0].allow["data"] {
		t.Fatal("data must not be required")
	}
	if !rules[0].optionalAllow["data"] {
		t.Fatal("data must be optional")
	}
}

func TestLoadRulesRejectsTokenBothRequiredAndOptional(t *testing.T) {
	path := filepath.Join(t.TempDir(), "structure.tsv")
	writeFile(t, path, "root\tserver,?server\tnote\n")
	if _, err := loadRules(path); err == nil {
		t.Fatal("a token listed as both required and optional must fail")
	}
}

// 反向检查：登记了却没有目录 ⇒ 红。死 token 会放行已删目录的重建。
func TestCheckAllowlistFlagsMissingRegisteredToken(t *testing.T) {
	root := t.TempDir()
	mkdirs(t, root, "server/core")
	rules := []rule{{scope: "server", allow: map[string]bool{"core": true, "gone": true}}}
	problems, _, err := checkAllowlist(root, rules)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 1 || !strings.Contains(problems[0], `"gone"`) ||
		!strings.Contains(problems[0], "does not exist") {
		t.Fatalf("problems = %#v", problems)
	}
}

// ? 前缀的 token 允许缺席；存在时也不报未登记。
func TestCheckAllowlistAcceptsOptionalMissingToken(t *testing.T) {
	root := t.TempDir()
	mkdirs(t, root, "server/core")
	rules := []rule{{
		scope:         "server",
		allow:         map[string]bool{"core": true},
		optionalAllow: map[string]bool{"data": true},
	}}
	problems, _, err := checkAllowlist(root, rules)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 0 {
		t.Fatalf("problems = %#v", problems)
	}
}

func TestCheckAllowlistAcceptsOptionalTokenWhenPresent(t *testing.T) {
	root := t.TempDir()
	mkdirs(t, root, "server/core", "server/data")
	rules := []rule{{
		scope:         "server",
		allow:         map[string]bool{"core": true},
		optionalAllow: map[string]bool{"data": true},
	}}
	problems, _, err := checkAllowlist(root, rules)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 0 {
		t.Fatalf("problems = %#v", problems)
	}
}
