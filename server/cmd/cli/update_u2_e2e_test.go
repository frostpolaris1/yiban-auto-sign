package main

// update.sh 的 U2 一键更新契约（干跑，不碰真 /etc、不需要 root）。
//
// # 功能
// 钉住 U2 新增的四件事：
//   1. 自检门：yiban-cli selfcheck --json 有 FAIL → exit 2，不停服、不写安装位；
//      --selfcheck-only 只读跑同一判据，零写入。
//   2. 统一备份：/var/lib/yiban-updater/backups/<ts>/ 下 db.dump/db.list/db-schema.txt/
//      bin/ 与 SHA256SUMS；目录 0700、文件 0600；--keep-backups 保留最近 N 份。
//   3. 状态与日志：update-state.json（result/exit_code/version/backup_dir/
//      db_schema_before/after/db_restore）与 update.log。
//   4. 数据库回滚：迁移后健康失败时默认恢复到新库并原子切 server.env 的
//      YIBAN_DATABASE_URL；原库不动；恢复失败退出 2 + manual action，
//      且不启动旧件（库状态未知）。
//
// # 口径
// 假 psql/pg_dump/pg_restore 只回答 update.sh 真正问的问题；
// 假 CLI 的 migrate 会推进「库版本」文件、healthcheck 恒失败，
// 用来构造「迁移已应用、健康失败」这一条回滚路径。
// 无签名调用点显式带 --allow-unsigned（默认强制验签的逃生口）。
// Windows 无 bash：整文件跳过并打印原因（同 install_update_e2e_test.go）。

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// u2CanaryPassword 是干跑环境里的 DSN 口令。它只允许出现在 server.env 与
// pgpass 文件里；任何 pg 客户端的 argv 出现它就是缺陷（HIGH）。
const u2CanaryPassword = "c4n4ry-pw-with-:colon"

// u2Fixture 是一套 U2 干跑环境。
type u2Fixture struct {
	root     string
	binDir   string
	env      map[string]string
	callLog  string
	sysctl   string
	sysctlLo string
	schema   string // 假库的 goose 版本文件
}

// writeU2PgStubs 装 pg 客户端桩：
//   - psql 回答 CREATEDB（可被 /tmp 标记改成 f）、goose 版本（主库读版本文件，
//     yiban_restore_* 恒为备份基线）、public 基表数、current_database；
//   - pg_dump 记录调用并按 --file= 建出转储；
//   - pg_restore 记录调用；--list 打印 TOC；真实恢复按 RESTORE_FAIL 标记失败。
func (f *u2Fixture) writeU2PgStubs(t *testing.T) {
	t.Helper()
	fakeBin(t, f.binDir, "pg_dump", `
prev=""
for a in "$@"; do
  case "$a" in --file=*) prev="${a#--file=}" ;; esac
done
echo "pg_dump $*" >> "$U2_CALL_LOG"
if [ -n "${U2_ARGV_LOG:-}" ]; then printf 'pg_dump %s\n' "$*" >> "$U2_ARGV_LOG"; fi
if [ -n "$prev" ]; then printf 'PGDMP' > "$prev"; fi
exit 0
`)
	fakeBin(t, f.binDir, "pg_restore", `
db=""; prev=""
for a in "$@"; do
  case "$prev" in --dbname) db="$a" ;; esac
  case "$a" in --dbname=*) db="${a#--dbname=}" ;; esac
  case "$a" in --list) echo "; TOC"; echo "1; 1259 16385 TABLE public users yiban"; exit 0 ;; esac
  prev="$a"
done
echo "pg_restore $*" >> "$U2_CALL_LOG"
if [ -n "${U2_ARGV_LOG:-}" ]; then printf 'pg_restore %s\n' "$*" >> "$U2_ARGV_LOG"; fi
if [ -f "$U2_RESTORE_FAIL" ]; then
  echo "pg_restore: error: could not execute query: ERROR: disk full" >&2
  exit 1
fi
echo "restored $db" >> "$U2_CALL_LOG"
exit 0
`)
	fakeBin(t, f.binDir, "psql", `
db="$(printf '%s' "$1" | sed -n 's#^[a-z]*://[^/]*/\([^?]*\).*#\1#p')"
echo "psql $*" >> "$U2_CALL_LOG"
if [ -n "${U2_ARGV_LOG:-}" ]; then printf 'psql %s pgpass=%s\n' "$*" "${PGPASSFILE:-<unset>}" >> "$U2_ARGV_LOG"; fi
case "$*" in
  *rolcreatedb*)
    if [ -f "$U2_NO_CREATEDB" ]; then echo f; else echo t; fi
    ;;
  *goose_db_version*)
    case "$db" in
      *restore*) printf '%s' "$(cat "$U2_BACKUP_SCHEMA")" ;;
      *) cat "$U2_SCHEMA" ;;
    esac
    ;;
  *information_schema.tables*) echo 20 ;;
  *current_database*) printf '%s' "$db" ;;
  *CREATE\ DATABASE*) echo "created $*" >> "$U2_CALL_LOG"; echo 0 ;;
  *) echo 0 ;;
esac
exit 0
`)
}

// newU2Fixture 摆好一趟可跑的 U2 环境：已装 server/cli、.env、假 systemctl。
func newU2Fixture(t *testing.T) *u2Fixture {
	t.Helper()
	f := &u2Fixture{
		root:    t.TempDir(),
		binDir:  t.TempDir(),
		callLog: filepath.Join(t.TempDir(), "calls.log"),
		schema:  filepath.Join(t.TempDir(), "schema"),
	}
	f.sysctlLo = filepath.Join(t.TempDir(), "systemctl.log")
	f.sysctl = fakeBin(t, f.binDir, "systemctl",
		"echo \"systemctl $*\" >> \""+f.sysctlLo+"\"\nexit 0\n")
	if err := os.WriteFile(f.schema, []byte("16"), 0o644); err != nil {
		t.Fatalf("seed schema: %v", err)
	}
	installed := filepath.Join(f.root, "usr/local/bin/yiban-server")
	if err := os.MkdirAll(filepath.Dir(installed), 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.WriteFile(installed, []byte("#!/bin/sh\necho OLD-SERVER\n"), 0o755); err != nil {
		t.Fatalf("seed installed: %v", err)
	}
	installFakeUpdateCLI(t, f.root)
	f.writeU2PgStubs(t)
	if err := os.MkdirAll(filepath.Join(f.root, "etc/yiban"), 0o755); err != nil {
		t.Fatalf("mkdir etc: %v", err)
	}
	// canary 口令：测试断言它不出现在任何 pg 客户端的 argv 里。
	envBody := "YIBAN_DATABASE_URL=postgres://yiban:" + u2CanaryPassword +
		"@127.0.0.1:5432/yiban?sslmode=disable\n" +
		"YIBAN_UI_DIR=/var/lib/yiban/ui\n"
	if err := os.WriteFile(filepath.Join(f.root, "etc/yiban/server.env"), []byte(envBody), 0o600); err != nil {
		t.Fatalf("write env: %v", err)
	}
	f.env = map[string]string{
		"YIBAN_INSTALL_ROOT":          f.root,
		"SYSTEMCTL":                   f.sysctl,
		"U2_CALL_LOG":                 f.callLog,
		"U2_SCHEMA":                   f.schema,
		"U2_BACKUP_SCHEMA":            filepath.Join(t.TempDir(), "backup-schema"),
		"U2_NO_CREATEDB":              filepath.Join(t.TempDir(), "no-createdb"),
		"U2_RESTORE_FAIL":             filepath.Join(t.TempDir(), "restore-fail"),
		"U2_ARGV_LOG":                 filepath.Join(t.TempDir(), "argv.log"),
		"FAKE_SELFCHECK_ARGS":         filepath.Join(t.TempDir(), "selfcheck-args.log"),
		"YIBAN_HEALTH_RETRIES":        "1",
		"YIBAN_HEALTH_RETRY_INTERVAL": "0",
		"PATH":                        f.binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
	}
	// 备份基线：与初始 schema 一致。
	if err := os.WriteFile(f.env["U2_BACKUP_SCHEMA"], []byte("16"), 0o644); err != nil {
		t.Fatalf("seed backup schema: %v", err)
	}
	return f
}

// statePath 返回本次环境的状态文件路径。
func (f *u2Fixture) statePath() string {
	return filepath.Join(f.root, "var/lib/yiban-updater/state/update-state.json")
}

// readState 读状态文件并解码为 map。
func (f *u2Fixture) readState(t *testing.T) map[string]any {
	t.Helper()
	body, err := os.ReadFile(f.statePath())
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("state is not JSON: %v\n%s", err, body)
	}
	return doc
}

// backupDirs 列出本次环境下的备份目录。
func (f *u2Fixture) backupDirs(t *testing.T) []string {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join(f.root, "var/lib/yiban-updater/backups/*"))
	if err != nil {
		t.Fatalf("glob backups: %v", err)
	}
	return dirs
}

// newBCLI 造一个「迁移成功 / 健康失败」的新版 CLI：migrate 把假库推到 17。
func (f *u2Fixture) newBCLI(t *testing.T) string {
	t.Helper()
	return fakeUpdateCLI(t, f.binDir, "yiban-cli-new", `  migrate) printf '17' > "$U2_SCHEMA"; exit 0 ;;
  healthcheck) exit 1 ;;`)
}

// TestUpdateShSelfcheckGateStopsBeforeAnyWrite 钉自检门 fail-closed：
// 报告里有一条 FAIL ⇒ exit 2，且不停服、不建状态目录、不产生备份。
func TestUpdateShSelfcheckGateStopsBeforeAnyWrite(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	failReport := `{
  "schema_version": 1,
  "checks": [
    {"name": "config.ui_dir", "status": "FAIL", "detail": "目录不存在：/var/lib/yiban/ui", "hint": "装页面"}
  ],
  "summary": {"pass": 0, "fail": 1, "skip": 0, "exit_code": 1}
}`
	fakeBin(t, filepath.Join(f.root, "usr/local/bin"), "yiban-cli", `
case "$1" in
  selfcheck) cat <<'JSON'
`+failReport+`
JSON
    exit 1 ;;
esac
exit 0
`)
	newBin := fakeBin(t, f.binDir, "yiban-server-new", "echo NEW\n")

	out, rc := runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--allow-unsigned")
	if rc != 2 {
		t.Fatalf("selfcheck FAIL 必须 exit 2：rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "config.ui_dir") || !strings.Contains(out, "selfcheck FAILED") {
		t.Fatalf("必须点名失败项与自检门：%s", out)
	}
	if _, err := os.Stat(filepath.Join(f.root, "var/lib/yiban-updater")); err == nil {
		t.Fatalf("自检失败不得创建状态目录")
	}
	if n := len(f.backupDirs(t)); n != 0 {
		t.Fatalf("自检失败不得产生备份，got %d", n)
	}
	if body, err := os.ReadFile(f.sysctlLo); err == nil && strings.Contains(string(body), "stop") {
		t.Fatalf("自检失败不得停服：\n%s", body)
	}
}

// fakeCLIWithChecks 是 selfcheck 桩的通用外壳：--json 原样输出 report，
// 其余子命令缺省成功（migrate/healthcheck 靠 exit 0，backup 写 --out 空档）。
func fakeCLIWithChecks(t *testing.T, dir, name, report string) string {
	t.Helper()
	body := `case "$1" in
  selfcheck)
    case "$2" in
      --json) cat <<'JSON'
` + report + `
JSON
        exit 0 ;;
      --record-keys) echo "recorded"; exit 0 ;;
    esac ;;
  version) printf 'version: 0.0.0-test\ncommit: test\nbuild_time: test\n' ;;
  backup)
    out=""
    for a in "$@"; do
      case "$a" in --out=*) out="${a#--out=}" ;; esac
    done
    if [ -n "$out" ]; then : > "$out"; fi
    echo "row counts: users=0"
    exit 0 ;;
esac
exit 0
`
	return fakeBin(t, dir, name, body)
}

// fakeEdgeCLI 造一个「含边缘判据的新 CLI」桩：selfcheck --json 输出
// schema_version=1 报告，其中 config.edge_mode 行的 status/detail/hint 由
// 参数决定（MarshalIndent 行形状，update.sh 的 awk 按行解析；行序由
// selfcheck 包 TestJSONEdgeRowLineOrder 钉死）。
// 其余子命令与 fakeUpdateCLI 同缺省（migrate/backup/healthcheck 成功），
// 让 PASS 用例能走完整升级流程。
func fakeEdgeCLI(t *testing.T, dir, name, status, detail, hint string) string {
	t.Helper()
	report := `{
  "schema_version": 1,
  "checks": [
    {
      "name": "config.edge_mode",
      "status": "` + status + `",
      "detail": "` + detail + `"`
	if hint != "" {
		report += `,
      "hint": "` + hint + `"`
	}
	report += `
    }
  ],
  "summary": {"pass": 1, "fail": 0, "skip": 0, "exit_code": 0}
}`
	return fakeCLIWithChecks(t, dir, name, report)
}

// fakeEdgeCLITruncated 造「报告在 edge 行中途截断」的桩（CLI 被 kill 的
// 形状）：schema 头正常，cut="status" 时只写到 status 行、cut="detail" 时
// 写到 detail 行，收尾大括号永不出现。status 用 PASS 值——如果解析器按
// 可见字段放行，坏形状会假绿；边缘门必须按 TRUNCATED 拦下。
func fakeEdgeCLITruncated(t *testing.T, dir, name, cut string) string {
	t.Helper()
	head := `{
  "schema_version": 1,
  "checks": [
    {
      "name": "config.edge_mode",
      "status": "PASS"`
	if cut == "detail" {
		head += `,
      "detail": "监听 0.0.0.0:8080（非回环），形态 proxy-tls"`
	}
	head += "\n"
	return fakeBin(t, dir, name, `case "$1" in
  selfcheck)
    case "$2" in
      --json) cat <<'JSON'
`+head+`JSON
        exit 0 ;;
      --record-keys) echo "recorded"; exit 0 ;;
    esac ;;
  version) printf 'version: 0.0.0-test\ncommit: test\nbuild_time: test\n' ;;
  backup)
    out=""
    for a in "$@"; do
      case "$a" in --out=*) out="${a#--out=}" ;; esac
    done
    if [ -n "$out" ]; then : > "$out"; fi
    echo "row counts: users=0"
    exit 0 ;;
esac
exit 0
`)
}

// fakePreEdgeCLI 模拟早于边缘判据的发布件：合法 schema_version=1 报告，
// 但没有 config.edge_mode 行（真实旧件同样会输出可解析的报告）。
func fakePreEdgeCLI(t *testing.T, dir, name string) string {
	t.Helper()
	report := `{
  "schema_version": 1,
  "checks": [
    {
      "name": "config.http_addr",
      "status": "PASS",
      "detail": "监听 127.0.0.1:47183"
    }
  ],
  "summary": {"pass": 1, "fail": 0, "skip": 0, "exit_code": 0}
}`
	return fakeCLIWithChecks(t, dir, name, report)
}

// fakeEdgeCLIPreRowTruncated 造「报告在 config.edge_mode 行之前就截短」的桩：
// 与 edge 行内截断（fakeEdgeCLITruncated）不同，这里 awk 根本找不到 edge 行，
// 旧实现会因「schema 在但无该行」WARN 放行。cut="schema" 截到 schema 行后、
// cut="http_addr" 截到首条检查之后——两者都缺 summary/exit_code 尾部，
// 正是「合法旧件」与「半截报告」的唯一区别，边缘门必须按截断拒绝。
func fakeEdgeCLIPreRowTruncated(t *testing.T, dir, name, cut string) string {
	t.Helper()
	head := "{\n  \"schema_version\": 1,\n"
	if cut == "http_addr" {
		head += `  "checks": [
    {
      "name": "config.http_addr",
      "status": "PASS",
      "detail": "监听 127.0.0.1:47183"
    },
`
	}
	head += "\n"
	return fakeBin(t, dir, name, `case "$1" in
  selfcheck)
    case "$2" in
      --json) cat <<'JSON'
`+head+`JSON
        exit 0 ;;
      --record-keys) echo "recorded"; exit 0 ;;
    esac ;;
  version) printf 'version: 0.0.0-test\ncommit: test\nbuild_time: test\n' ;;
  backup)
    out=""
    for a in "$@"; do
      case "$a" in --out=*) out="${a#--out=}" ;; esac
    done
    if [ -n "$out" ]; then : > "$out"; fi
    echo "row counts: users=0"
    exit 0 ;;
esac
exit 0
`)
}

// TestUpdateShEdgeGateStopsFirstUpgrade 钉首升级假绿：
// 主门用已装旧 CLI（无 config.edge_mode 行 ⇒ 假绿通过），边缘门必须改用
// **已验签的暂存新 CLI** 再判一次。旧 env 形状（0.0.0.0:8080、无键）＋
// 新件报 FAIL ⇒ exit 2、不停服、不备份、不建状态目录；
// 非 PASS 状态（SKIP）同样拒绝——跳过 ≠ 绿；
// 补键后新件报 PASS ⇒ 门放行，升级完整走完。
func TestUpdateShEdgeGateStopsFirstUpgrade(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	envPath := filepath.Join(f.root, "etc/yiban/server.env")
	body, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatalf("read env: %v", err)
	}
	// 首升级形状：非回环监听且无 YIBAN_EDGE_MODE。
	body = append(body, []byte("\nYIBAN_HTTP_ADDR=0.0.0.0:8080\nYIBAN_ENV=production\n")...)
	if err := os.WriteFile(envPath, body, 0o600); err != nil {
		t.Fatalf("write env: %v", err)
	}
	newBin := fakeBin(t, f.binDir, "yiban-server-new", "echo NEW\n")

	edgeFail := fakeEdgeCLI(t, f.binDir, "yiban-cli-edge-fail", "FAIL",
		"监听 0.0.0.0:8080（非回环），但未声明 YIBAN_EDGE_MODE（auto）",
		"改 YIBAN_HTTP_ADDR=127.0.0.1:47183 交本机反代，或声明 YIBAN_EDGE_MODE=proxy-tls|tunnel|vpn")
	out, rc := runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--cli-bin", edgeFail, "--allow-unsigned")
	if rc != 2 {
		t.Fatalf("新件 edge FAIL 必须 exit 2：rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "edge gate FAILED") || !strings.Contains(out, "未声明 YIBAN_EDGE_MODE") {
		t.Fatalf("必须点名边缘门与新键：%s", out)
	}
	if !strings.Contains(out, "修复: 改 YIBAN_HTTP_ADDR") {
		t.Fatalf("必须打印修复指令：%s", out)
	}
	if _, err := os.Stat(filepath.Join(f.root, "var/lib/yiban-updater")); err == nil {
		t.Fatalf("边缘门失败不得创建状态目录")
	}
	if n := len(f.backupDirs(t)); n != 0 {
		t.Fatalf("边缘门失败不得产生备份，got %d", n)
	}
	if b, err := os.ReadFile(f.sysctlLo); err == nil &&
		(strings.Contains(string(b), "stop") || strings.Contains(string(b), "restart")) {
		t.Fatalf("边缘门失败不得停服/重启：\n%s", b)
	}

	// 非 PASS 即拒：SKIP ≠ 绿。
	edgeSkip := fakeEdgeCLI(t, f.binDir, "yiban-cli-edge-skip", "SKIP",
		"前置 config.http_addr 未通过（监听地址为空）", "")
	out, rc = runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--cli-bin", edgeSkip, "--allow-unsigned")
	if rc != 2 || !strings.Contains(out, "edge gate FAILED") {
		t.Fatalf("edge SKIP 必须同样拦下：rc=%d out=%s", rc, out)
	}

	// 补键后新件报 PASS（WARN 语义在 detail 里）：门放行，升级走完。
	edgePass := fakeEdgeCLI(t, f.binDir, "yiban-cli-edge-pass", "PASS",
		"监听 0.0.0.0:8080（非回环），形态 proxy-tls；WARN 前面必须有 TLS/VPN 终结", "")
	out, rc = runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--cli-bin", edgePass, "--allow-unsigned")
	if rc != 0 {
		t.Fatalf("边缘门 PASS 后应完成升级：rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "edge gate: ok") {
		t.Fatalf("必须打印边缘门放行：%s", out)
	}
}

// TestUpdateShEdgeGateTruncatedReport 钉截断 fail-open：报告 schema 正常但
// 在 edge 行中途截断（status 行后 / detail 行后）。半行不可读，必须按
// TRUNCATED 拦下（exit 2）——旧实现在这里输出空，被当成「无该行」WARN
// 放行，等于给截断的 PASS 假绿。
func TestUpdateShEdgeGateTruncatedReport(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	envPath := filepath.Join(f.root, "etc/yiban/server.env")
	body, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatalf("read env: %v", err)
	}
	body = append(body, []byte("\nYIBAN_HTTP_ADDR=0.0.0.0:8080\nYIBAN_ENV=production\n")...)
	if err := os.WriteFile(envPath, body, 0o600); err != nil {
		t.Fatalf("write env: %v", err)
	}
	newBin := fakeBin(t, f.binDir, "yiban-server-new", "echo NEW\n")

	for _, cut := range []string{"status", "detail"} {
		stub := fakeEdgeCLITruncated(t, f.binDir, "yiban-cli-edge-cut-"+cut, cut)
		out, rc := runScript(t, scriptPath(t, "update.sh"), f.env,
			"--server-bin", newBin, "--cli-bin", stub, "--allow-unsigned")
		if rc != 2 {
			t.Fatalf("edge 行截到 %q 后必须 exit 2（不得当无行放行）：rc=%d out=%s", cut, rc, out)
		}
		if !strings.Contains(out, "edge gate FAILED") || !strings.Contains(out, "截断") {
			t.Fatalf("截到 %q 必须报 TRUNCATED 截断：%s", cut, out)
		}
		if strings.Contains(out, "edge gate skipped") {
			t.Fatalf("截到 %q 不得 WARN 成无 edge 行：%s", cut, out)
		}
	}

	// 行前截断：报告在 config.edge_mode 行之前就断了，awk 找不到该行。
	// 旧实现「schema 在但无 edge 行 → WARN 放行」正是这里的假绿；现按截断拒。
	for _, cut := range []string{"schema", "http_addr"} {
		stub := fakeEdgeCLIPreRowTruncated(t, f.binDir, "yiban-cli-prerow-cut-"+cut, cut)
		out, rc := runScript(t, scriptPath(t, "update.sh"), f.env,
			"--server-bin", newBin, "--cli-bin", stub, "--allow-unsigned")
		if rc != 2 {
			t.Fatalf("edge 行前截到 %q 必须 exit 2（不得冒充旧件）：rc=%d out=%s", cut, rc, out)
		}
		if !strings.Contains(out, "edge gate FAILED") {
			t.Fatalf("edge 行前截断必须拒：%s", out)
		}
		if strings.Contains(out, "edge gate skipped") {
			t.Fatalf("截到 %q 不得 WARN 成 pre-edge 旧件：%s", cut, out)
		}
	}
	if _, err := os.Stat(filepath.Join(f.root, "var/lib/yiban-updater")); err == nil {
		t.Fatalf("边缘门拦下后不得创建状态目录")
	}
	if n := len(f.backupDirs(t)); n != 0 {
		t.Fatalf("边缘门拦下后不得产生备份，got %d", n)
	}
}

// TestUpdateShEdgeGateWarnings 钉三条 WARN 放行路径（不误伤正常升级）：
// 新件报告没有 config.edge_mode 行（早于边缘判据的发布件）⇒ edge gate
// skipped；新件 selfcheck 静默无输出（rc=0 且无 stdout/stderr）⇒ cannot
// judge 并明说不是绿；未给 --cli-bin 无新件可跑 ⇒ no --cli-bin given 并
// 提示补键。三者 rc 仍为 0。
func TestUpdateShEdgeGateWarnings(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	newBin := fakeBin(t, f.binDir, "yiban-server-new", "echo NEW\n")

	preEdge := fakeUpdateCLI(t, f.binDir, "yiban-cli-preedge", "")
	out, rc := runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--cli-bin", preEdge, "--allow-unsigned")
	if rc != 0 {
		t.Fatalf("pre-edge 新件不得拦升级：rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "edge gate skipped") {
		t.Fatalf("必须 WARN 说明无 edge 行：%s", out)
	}

	out, rc = runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--allow-unsigned")
	if rc != 0 {
		t.Fatalf("缺 --cli-bin 不得拦升级：rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "no --cli-bin given") || !strings.Contains(out, "YIBAN_EDGE_MODE") {
		t.Fatalf("必须 WARN 并提示补键：%s", out)
	}

	// 放最后：每次完整升级都会把 --cli-bin 桩装成「已装 CLI」，主门下一轮
	// 用的就是它——静默桩会把后续任何一轮的主门带崩，本用例内它必须收尾。
	silent := fakeBin(t, f.binDir, "yiban-cli-silent", "exit 0\n")
	out, rc = runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--cli-bin", silent, "--allow-unsigned")
	if rc != 0 {
		t.Fatalf("静默无输出的新件不得拦升级（但必须明说不是绿）：rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "no report at all") || !strings.Contains(out, "NOT green") {
		t.Fatalf("静默桩必须 WARN 判不了且不是绿：%s", out)
	}
}

// TestUpdateShSelfcheckOnlyIsReadOnly 钉 --selfcheck-only：不取锁、不写文件，
// 退出码跟自检结论走（PASS=0，FAIL=2）。
func TestUpdateShSelfcheckOnlyIsReadOnly(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	out, rc := runScript(t, scriptPath(t, "update.sh"), f.env, "--selfcheck-only")
	if rc != 0 {
		t.Fatalf("PASS 报告：rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "selfcheck: 1 过 / 0 败 / 0 跳") {
		t.Fatalf("必须打印人读摘要：%s", out)
	}
	if _, err := os.Stat(filepath.Join(f.root, "var/lib/yiban-updater")); err == nil {
		t.Fatalf("--selfcheck-only 不得写状态目录")
	}
	if _, err := os.Stat(filepath.Join(f.root, "usr/local/bin/yiban-server.lock")); err == nil {
		t.Fatalf("--selfcheck-only 不得取锁（会写安装位）")
	}
}

// TestUpdateShRequiresCreatedbUnlessRestoreDisabled 钉预检：
// 没有 CREATEDB 且未给 --no-restore-db ⇒ exit 2，不进备份、不停服；
// 显式 --no-restore-db 才放行。
func TestUpdateShRequiresCreatedbUnlessRestoreDisabled(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	if err := os.WriteFile(f.env["U2_NO_CREATEDB"], []byte("x"), 0o644); err != nil {
		t.Fatalf("arm no-createdb: %v", err)
	}
	newBin := fakeBin(t, f.binDir, "yiban-server-new", "echo NEW\n")

	out, rc := runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--allow-unsigned")
	if rc != 2 {
		t.Fatalf("无 CREATEDB 必须 exit 2：rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "CREATEDB") || !strings.Contains(out, "--no-restore-db") {
		t.Fatalf("失败必须点名 CREATEDB 与逃生口：%s", out)
	}
	if body, err := os.ReadFile(f.sysctlLo); err == nil && strings.Contains(string(body), "stop") {
		t.Fatalf("预检失败不得停服：\n%s", body)
	}
	if n := len(f.backupDirs(t)); n != 0 {
		t.Fatalf("预检失败不得产生备份，got %d", n)
	}

	out, rc = runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--allow-unsigned", "--no-restore-db")
	if rc != 0 {
		t.Fatalf("显式 --no-restore-db 必须放行：rc=%d out=%s", rc, out)
	}
}

// TestUpdateShBackupLayoutStateAndRetention 钉统一备份的落位/权限/保留与状态文件。
func TestUpdateShBackupLayoutStateAndRetention(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	newBin := fakeBin(t, f.binDir, "yiban-server-new", "echo NEW\n")
	args := []string{"--server-bin", newBin, "--allow-unsigned", "--keep-backups", "2"}

	for i := 0; i < 3; i++ {
		out, rc := runScript(t, scriptPath(t, "update.sh"), f.env, args...)
		if rc != 0 {
			t.Fatalf("第 %d 轮升级失败：rc=%d out=%s", i+1, rc, out)
		}
	}

	dirs := f.backupDirs(t)
	if len(dirs) != 2 {
		t.Fatalf("--keep-backups 2 应保留 2 份备份，got %d: %v", len(dirs), dirs)
	}
	latest := dirs[len(dirs)-1]
	for _, name := range []string{"db.dump", "db.list", "db-schema.txt", "env.backup",
		"SHA256SUMS", "bin/yiban-server", "bin/yiban-cli"} {
		if _, err := os.Stat(filepath.Join(latest, name)); err != nil {
			t.Fatalf("备份缺 %s: %v", name, err)
		}
	}
	// 目录 0700、文件 0600：备份含凭据密文与审计行。
	if info, err := os.Stat(latest); err != nil {
		t.Fatalf("stat backup dir: %v", err)
	} else if perm := info.Mode().Perm(); perm != 0o700 {
		t.Fatalf("备份目录权限 = %04o, want 0700", perm)
	}
	for _, name := range []string{"db.dump", "db.list", "db-schema.txt", "env.backup", "SHA256SUMS"} {
		if info, err := os.Stat(filepath.Join(latest, name)); err != nil {
			t.Fatalf("stat %s: %v", name, err)
		} else if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("%s 权限 = %04o, want 0600", name, perm)
		}
	}
	// server.env 快照里必须有 DSN 原文（回滚会改写它，人工回退要用）。
	if body := readAll(t, filepath.Join(latest, "env.backup")); !strings.Contains(body, "YIBAN_DATABASE_URL=") {
		t.Fatalf("env.backup 不含 server.env 原文：\n%s", body)
	}
	// db-schema.txt 记库名，状态里也有 db_name_before。
	if body := readAll(t, filepath.Join(latest, "db-schema.txt")); !strings.Contains(body, "database=yiban") {
		t.Fatalf("db-schema.txt 缺 database=：\n%s", body)
	}
	// 状态文件：字段齐、0600、success/0。
	doc := f.readState(t)
	if doc["db_name_before"] != "yiban" {
		t.Fatalf("状态 db_name_before 应为 yiban：%v", doc)
	}
	if doc["result"] != "success" || doc["exit_code"].(float64) != 0 {
		t.Fatalf("状态文件应记 success/0：%v", doc)
	}
	for _, key := range []string{"update_id", "started_at", "finished_at", "phase",
		"version_from", "version_to", "backup_dir", "db_name_before", "db_name_after",
		"db_schema_before", "db_schema_after", "db_restore"} {
		if _, ok := doc[key]; !ok {
			t.Fatalf("状态文件缺字段 %s：%v", key, doc)
		}
	}
	if info, err := os.Stat(f.statePath()); err != nil {
		t.Fatalf("stat state: %v", err)
	} else if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("状态文件权限 = %04o, want 0600", perm)
	}
	if body := readAll(t, filepath.Join(f.root, "var/lib/yiban-updater/state/update.log")); !strings.Contains(body, "result=success") {
		t.Fatalf("update.log 缺结果行：\n%s", body)
	}
}

// TestUpdateShRestoresDatabaseToNewDatabase 钉数据库回滚成功路径：
// 迁移把库从 16 推到 17、健康失败 ⇒ 恢复 pre-migrate 备份到新库、
// 原子切 server.env 的 DSN、起旧件；原库不删不改。
func TestUpdateShRestoresDatabaseToNewDatabase(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	newBin := fakeBin(t, f.binDir, "yiban-server-new", "echo NEW\n")
	newCLI := f.newBCLI(t)

	out, rc := runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--cli-bin", newCLI, "--allow-unsigned")
	if rc != 1 {
		t.Fatalf("回滚成功应 exit 1：rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "db restore") || !strings.Contains(out, "rolled back") {
		t.Fatalf("必须走数据库恢复与回滚分支：%s", out)
	}
	doc := f.readState(t)
	if doc["db_restore"] != "restored" {
		t.Fatalf("状态文件 db_restore 应为 restored：%v", doc)
	}
	target, _ := doc["db_restore_target"].(string)
	if !strings.HasPrefix(target, "yiban_restore_") {
		t.Fatalf("恢复目标库名不对：%q", target)
	}
	envBody := readAll(t, filepath.Join(f.root, "etc/yiban/server.env"))
	if !strings.Contains(envBody, "/"+target+"?") {
		t.Fatalf(".env 的 DSN 未切到新库：\n%s", envBody)
	}
	if got := strings.Count(envBody, "YIBAN_DATABASE_URL="); got != 1 {
		t.Fatalf("DSN 必须只出现一次，got %d:\n%s", got, envBody)
	}
	// 原库保留：只允许 CREATE DATABASE，绝不允许 DROP。
	log := readAll(t, f.callLog)
	if !strings.Contains(log, "created") || !strings.Contains(log, "restored") {
		t.Fatalf("缺少建库/恢复调用：\n%s", log)
	}
	if strings.Contains(log, "DROP DATABASE") {
		t.Fatalf("不得删除原库：\n%s", log)
	}
	// 旧件（server 与 cli）都回到安装位。
	if body := readAll(t, filepath.Join(f.root, "usr/local/bin/yiban-server")); !strings.Contains(body, "OLD-SERVER") {
		t.Fatalf("安装位必须是旧 server：\n%s", body)
	}
	if out, rc := runScript(t, filepath.Join(f.root, "usr/local/bin/yiban-cli"), map[string]string{}, "selfcheck", "--json"); rc != 0 {
		t.Fatalf("回滚后安装位 CLI 必须支持 selfcheck（否则下一次门会红）：rc=%d out=%s", rc, out)
	}
	// 服务被停过又起回来。
	if body := readAll(t, f.sysctlLo); !strings.Contains(body, "stop") || !strings.Contains(body, "start") {
		t.Fatalf("回滚必须停服再起服：\n%s", body)
	}
}

// TestUpdateShRestoreFailureStopsAndAsksForManualAction 钉恢复失败：
// exit 2 + manual action，.env 不动，旧件不启动（库状态未知）。
func TestUpdateShRestoreFailureStopsAndAsksForManualAction(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	if err := os.WriteFile(f.env["U2_RESTORE_FAIL"], []byte("x"), 0o644); err != nil {
		t.Fatalf("arm restore fail: %v", err)
	}
	newBin := fakeBin(t, f.binDir, "yiban-server-new", "echo NEW\n")
	newCLI := f.newBCLI(t)

	out, rc := runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--cli-bin", newCLI, "--allow-unsigned")
	if rc != 2 {
		t.Fatalf("恢复失败必须 exit 2：rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "manual action required") {
		t.Fatalf("必须打印 manual action：%s", out)
	}
	if !strings.Contains(out, "db restore FAILED") {
		t.Fatalf("必须点名数据库恢复失败：%s", out)
	}
	doc := f.readState(t)
	if doc["db_restore"] != "failed" {
		t.Fatalf("状态文件 db_restore 应为 failed：%v", doc)
	}
	// M6：CREATE DATABASE 已成功但恢复失败 → 目标名必须记在状态里，
	// manual action 也必须给出真名（占位名会让人工撞名或找不到库）。
	target, _ := doc["db_restore_target"].(string)
	if !strings.HasPrefix(target, "yiban_restore_") {
		t.Fatalf("恢复失败时 db_restore_target 必须是真库名，got %q", target)
	}
	if !strings.Contains(out, target) {
		t.Fatalf("manual action 必须点出真实目标库 %q：%s", target, out)
	}
	envBody := readAll(t, filepath.Join(f.root, "etc/yiban/server.env"))
	if strings.Contains(envBody, "yiban_restore_") {
		t.Fatalf("恢复失败不得改 server.env：\n%s", envBody)
	}
	// 最后一条 systemctl 必须是 stop：库状态未知时不自动起旧件。
	log := readAll(t, f.sysctlLo)
	lines := strings.Split(strings.TrimSpace(log), "\n")
	if len(lines) == 0 || !strings.HasPrefix(lines[len(lines)-1], "systemctl stop") {
		t.Fatalf("恢复失败后不得启动旧件：\n%s", log)
	}
}

// ---- 审查补测（HIGH/MEDIUM 逐项） ------------------------------------------

// useFailingStart 把假 systemctl 换成「前 n 次 start 失败」的版本。
// start 失败是 HIGH 1 的靶子：update.sh 必须走回滚，不能让新二进制留在
// 安装位、服务停着却退 1。
func (f *u2Fixture) useFailingStart(t *testing.T, n int) {
	t.Helper()
	counter := filepath.Join(t.TempDir(), "start-fail-left")
	if err := os.WriteFile(counter, []byte(strconv.Itoa(n)), 0o644); err != nil {
		t.Fatalf("seed start counter: %v", err)
	}
	f.sysctl = fakeBin(t, f.binDir, "systemctl", `
echo "systemctl $*" >> "`+f.sysctlLo+`"
case "$1" in
  start)
    left="$(cat "`+counter+`" 2>/dev/null || echo 0)"
    if [ "${left:-0}" -gt 0 ]; then
      echo $((left - 1)) > "`+counter+`"
      echo "systemctl: start failed (injected)" >&2
      exit 1
    fi
    ;;
esac
exit 0
`)
	f.env["SYSTEMCTL"] = f.sysctl
}

// TestUpdateShSystemctlStartFailureRollsBack 钉 HIGH 1：
// start 失败绝不能裸退（set -e）把新二进制留在安装位；必须回滚旧件。
//
//	分支一：只有第一次 start 失败 → 回滚成功 → exit 1、安装位是旧件。
//	分支二：start 一直失败 + 探活也失败 → exit 2、打印 manual action。
func TestUpdateShSystemctlStartFailureRollsBack(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	f.useFailingStart(t, 1)
	newBin := fakeBin(t, f.binDir, "yiban-server-new", "echo NEW\n")
	oldBody := readAll(t, filepath.Join(f.root, "usr/local/bin/yiban-server"))

	out, rc := runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--allow-unsigned")
	if rc != 1 {
		t.Fatalf("start 失败但回滚成功应 exit 1：rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "start FAILED after the swap") {
		t.Fatalf("必须点名 start 失败：%s", out)
	}
	if !strings.Contains(out, "rolled back") {
		t.Fatalf("必须走回滚：%s", out)
	}
	if got := readAll(t, filepath.Join(f.root, "usr/local/bin/yiban-server")); got != oldBody {
		t.Fatalf("安装位必须是旧件（新件不能留下）：\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(f.root, "usr/local/bin/yiban-server.bak")); err == nil {
		t.Fatalf(".bak 应已换回安装位（不应残留）")
	}
	doc := f.readState(t)
	if doc["result"] != "failed" || doc["exit_code"].(float64) != 1 {
		t.Fatalf("状态应为 failed/1：%v", doc)
	}

	// 分支二：start 恒失败 + 探活恒失败 → 回滚不回来，exit 2。
	f2 := newU2Fixture(t)
	f2.useFailingStart(t, 99)
	healthFail := filepath.Join(t.TempDir(), "health-fail")
	if err := os.WriteFile(healthFail, []byte("x"), 0o644); err != nil {
		t.Fatalf("arm health fail: %v", err)
	}
	fakeUpdateCLI(t, filepath.Join(f2.root, "usr/local/bin"), "yiban-cli", `  migrate) exit 0 ;;
  healthcheck) [ -f "$FAKE_HEALTH_FAIL" ] && exit 1; exit 0 ;;`)
	f2.env["FAKE_HEALTH_FAIL"] = healthFail
	newBin2 := fakeBin(t, f2.binDir, "yiban-server-new", "echo NEW\n")
	out, rc = runScript(t, scriptPath(t, "update.sh"), f2.env,
		"--server-bin", newBin2, "--allow-unsigned")
	if rc != 2 {
		t.Fatalf("回滚后仍不健康应 exit 2：rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "manual action required") {
		t.Fatalf("必须打印 manual action：%s", out)
	}
}

// TestUpdateShFirstUIInstallRollsBackOnHealthFailure 钉 HIGH 2：
// 首次装页面（没有旧 ui 目录）时健康失败，必须删掉新页面并撤掉本轮写的
// YIBAN_UI_DIR——旧二进制配新页面是明确禁止的混装。
func TestUpdateShFirstUIInstallRollsBackOnHealthFailure(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	// 只装 API：.env 里没有 YIBAN_UI_DIR，也没有 ui 目录。
	if err := os.WriteFile(filepath.Join(f.root, "etc/yiban/server.env"),
		[]byte("YIBAN_DATABASE_URL=postgres://yiban:"+u2CanaryPassword+"@127.0.0.1:5432/yiban?sslmode=disable\n"),
		0o600); err != nil {
		t.Fatalf("write env: %v", err)
	}
	newBin := fakeBin(t, f.binDir, "yiban-server-new", "echo NEW\n")
	// 新版：迁移成功、探活恒失败 → 换件后必失败。
	newCLI := fakeUpdateCLI(t, f.binDir, "yiban-cli-new", `  migrate) exit 0 ;;
  healthcheck) exit 1 ;;`)
	ui := writeUIDistDir(t, "first-ui")

	out, rc := runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--cli-bin", newCLI, "--ui-dir", ui, "--allow-unsigned")
	if rc != 1 {
		t.Fatalf("回滚成功应 exit 1：rc=%d out=%s", rc, out)
	}
	uiDir := filepath.Join(f.root, "var/lib/yiban/ui")
	if _, err := os.Stat(uiDir); err == nil {
		t.Fatalf("首次安装回滚后不得留下新页面目录：%s", uiDir)
	}
	if body := readAll(t, filepath.Join(f.root, "etc/yiban/server.env")); strings.Contains(body, "YIBAN_UI_DIR=") {
		t.Fatalf("首次安装回滚后必须撤掉 YIBAN_UI_DIR：\n%s", body)
	}
	if _, err := os.Stat(uiDir + ".new"); err == nil {
		t.Fatalf("不得残留 ui.new")
	}
	if out, _ := runScript(t, filepath.Join(f.root, "usr/local/bin/yiban-cli"),
		map[string]string{}, "selfcheck", "--json"); !strings.Contains(out, "schema_version") {
		t.Fatalf("回滚后安装位 CLI 必须是旧件（能跑 selfcheck）：%s", out)
	}
}

// TestUpdateShSelfcheckGatePassesBackupDir 钉 HIGH 3 的接线：
// 自检门必须显式传 --backup-dir（判权对象＝真正写入的备份根），
// 不能吃 U1 的历史缺省（老机上那是 root 0700 的 pre-migrate）。
func TestUpdateShSelfcheckGatePassesBackupDir(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	newBin := fakeBin(t, f.binDir, "yiban-server-new", "echo NEW\n")
	out, rc := runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--allow-unsigned")
	if rc != 0 {
		t.Fatalf("update rc=%d out=%s", rc, out)
	}
	args := readAll(t, f.env["FAKE_SELFCHECK_ARGS"])
	wantBackup := filepath.Join(f.root, "var/lib/yiban-updater/backups")
	if !strings.Contains(args, "--backup-dir "+wantBackup) {
		t.Fatalf("自检门没有传 --backup-dir %s：\n%s", wantBackup, args)
	}
	if strings.Contains(args, "pre-migrate") {
		t.Fatalf("自检门仍在用历史 pre-migrate 目录：\n%s", args)
	}
}

// TestUpdateShKeepsPasswordOutOfArgv 钉 HIGH 4：
// 所有 psql/pg_dump/pg_restore 的 argv 都不含 DSN 口令；口令只经 0600
// 的 PGPASSFILE 传给 libpq，进程退出后该文件被删。
func TestUpdateShKeepsPasswordOutOfArgv(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	newBin := fakeBin(t, f.binDir, "yiban-server-new", "echo NEW\n")
	// 走一次带数据库回滚的失败路径：迁移推进一档、健康失败 →
	// psql/pg_dump/pg_restore 都会被调用（argv 才有可判材料）。
	newCLI := f.newBCLI(t)
	out, rc := runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--cli-bin", newCLI, "--allow-unsigned")
	if rc != 1 {
		t.Fatalf("回滚成功应 exit 1：rc=%d out=%s", rc, out)
	}
	argvLog := readAll(t, f.env["U2_ARGV_LOG"])
	if strings.Contains(argvLog, u2CanaryPassword) {
		t.Fatalf("pg 客户端 argv 泄漏了口令：\n%s", argvLog)
	}
	if !strings.Contains(argvLog, "postgres://yiban@") {
		t.Fatalf("argv 里应保留去掉口令的 DSN（证明走的是同一连接串）：\n%s", argvLog)
	}
	if !strings.Contains(argvLog, "pgpass=") || strings.Contains(argvLog, "pgpass=<unset>") {
		t.Fatalf("psql 必须拿到 PGPASSFILE：\n%s", argvLog)
	}
	// pgpass 文件在退出后必须删掉（含带口令的副本）。
	for _, line := range strings.Split(argvLog, "\n") {
		idx := strings.Index(line, "pgpass=")
		if idx < 0 {
			continue
		}
		path := line[idx+len("pgpass="):]
		if strings.Contains(path, " ") {
			path = path[:strings.Index(path, " ")]
		}
		if path == "" || path == "<unset>" {
			continue
		}
		// 文件在暂存目录里，随暂存目录一起删。
		if _, err := os.Stat(path); err == nil {
			t.Fatalf("pgpass 文件退出后仍在：%s", path)
		}
	}
}

// TestUpdateShMissingFlagValueIsUsageError 钉 MEDIUM 5：
// 缺值/空值必须是用法错误（exit 2），不是 ${2:?} 的 1。
func TestUpdateShMissingFlagValueIsUsageError(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	for _, args := range [][]string{
		{"--server-bin"},
		{"--server-bin", "", "--allow-unsigned"},
		{"--server-bin", "/bin/true", "--allow-unsigned", "--keep-backups"},
		{"--server-bin", "/bin/true", "--allow-unsigned", "--backup-dir", ""},
	} {
		out, rc := runScript(t, scriptPath(t, "update.sh"), f.env, args...)
		if rc != 2 {
			t.Fatalf("%v 缺值应 exit 2：rc=%d out=%s", args, rc, out)
		}
	}
}

// useFailingStop 把假 systemctl 换成「stop 恒失败」的版本。
func (f *u2Fixture) useFailingStop(t *testing.T) {
	t.Helper()
	f.sysctl = fakeBin(t, f.binDir, "systemctl", `
echo "systemctl $*" >> "`+f.sysctlLo+`"
case "$1" in
  stop) echo "systemctl: stop failed (injected)" >&2; exit 1 ;;
esac
exit 0
`)
	f.env["SYSTEMCTL"] = f.sysctl
}

// TestUpdateShStopFailureAbortsWith2 钉 MEDIUM：
// 停服失败什么都没换 ⇒ exit 2（不是 1，也不是裸退），安装位与状态都留证据。
func TestUpdateShStopFailureAbortsWith2(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	f.useFailingStop(t)
	newBin := fakeBin(t, f.binDir, "yiban-server-new", "echo NEW\n")
	oldBody := readAll(t, filepath.Join(f.root, "usr/local/bin/yiban-server"))

	out, rc := runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--allow-unsigned")
	if rc != 2 {
		t.Fatalf("停服失败应 exit 2：rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "cannot stop") {
		t.Fatalf("必须点名停服失败：%s", out)
	}
	if got := readAll(t, filepath.Join(f.root, "usr/local/bin/yiban-server")); got != oldBody {
		t.Fatalf("停服失败不得换件：\n%s", got)
	}
	doc := f.readState(t)
	if doc["result"] != "aborted" || doc["exit_code"].(float64) != 2 {
		t.Fatalf("状态应为 aborted/2：%v", doc)
	}
	if _, err := os.Stat(filepath.Join(f.root, "usr/local/bin/yiban-server.bak")); err == nil {
		t.Fatalf("停服失败不得产生 .bak")
	}
}

// TestUpdateShRejectsSharedBackupDir 钉 MEDIUM：
// --backup-dir 会被 chmod 0700，共享/系统目录必须拒绝（exit 2，且不开始）。
func TestUpdateShRejectsSharedBackupDir(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	newBin := fakeBin(t, f.binDir, "yiban-server-new", "echo NEW\n")
	// 后三条是 `..` 绕道：归一化后分别指向 /etc、/etc、/etc，必须直接拒。
	for _, dir := range []string{
		"/", "/tmp", "/var/backups", "/home", "/etc", "/var/log",
		"/tmp/../etc", "/srv/../etc", "/var/lib/yiban-updater/../etc",
	} {
		out, rc := runScript(t, scriptPath(t, "update.sh"), f.env,
			"--server-bin", newBin, "--allow-unsigned", "--backup-dir", dir)
		if rc != 2 {
			t.Fatalf("--backup-dir %s 应 exit 2：rc=%d out=%s", dir, rc, out)
		}
		if !strings.Contains(out, "shared/system directory") &&
			!strings.Contains(out, "refusing backup root path") &&
			!strings.Contains(out, "must not contain '..'") {
			t.Fatalf("--backup-dir %s 的拒绝必须说明原因：%s", dir, out)
		}
	}
}

// TestUpdateShPasswordlessDSNWritesNoPgpass 钉 MEDIUM：
// 无口令 DSN 不得写出（错误内容的）PGPASSFILE；argv 里也不该出现口令。
func TestUpdateShPasswordlessDSNWritesNoPgpass(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	if err := os.WriteFile(filepath.Join(f.root, "etc/yiban/server.env"),
		[]byte("YIBAN_DATABASE_URL=postgres://yiban@127.0.0.1:5432/yiban?sslmode=disable\n"), 0o600); err != nil {
		t.Fatalf("write env: %v", err)
	}
	newBin := fakeBin(t, f.binDir, "yiban-server-new", "echo NEW\n")
	out, rc := runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--allow-unsigned")
	if rc != 0 {
		t.Fatalf("无口令 DSN 应正常升级：rc=%d out=%s", rc, out)
	}
	argvLog := readAll(t, f.env["U2_ARGV_LOG"])
	if strings.Contains(argvLog, "pgpass=/") {
		t.Fatalf("无口令 DSN 不应写 PGPASSFILE：\n%s", argvLog)
	}
	if !strings.Contains(argvLog, "postgres://yiban@") {
		t.Fatalf("argv 应保留去掉口令的 DSN：\n%s", argvLog)
	}
}

// TestUpdateShStripsQueryPassword 钉 HIGH（H4 残留）：
// URI 查询串里的 ?password= 同样是秘密，必须摘掉并走 PGPASSFILE。
func TestUpdateShStripsQueryPassword(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	dsn := "postgres://yiban@127.0.0.1:5432/yiban?password=" + u2CanaryPassword + "&sslmode=disable"
	if err := os.WriteFile(filepath.Join(f.root, "etc/yiban/server.env"),
		[]byte("YIBAN_DATABASE_URL="+dsn+"\n"), 0o600); err != nil {
		t.Fatalf("write env: %v", err)
	}
	newBin := fakeBin(t, f.binDir, "yiban-server-new", "echo NEW\n")
	out, rc := runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--allow-unsigned")
	if rc != 0 {
		t.Fatalf("update rc=%d out=%s", rc, out)
	}
	argvLog := readAll(t, f.env["U2_ARGV_LOG"])
	if strings.Contains(argvLog, u2CanaryPassword) {
		t.Fatalf("查询串里的口令泄漏到 argv：\n%s", argvLog)
	}
	if !strings.Contains(argvLog, "sslmode=disable") {
		t.Fatalf("其余查询参数必须保留：\n%s", argvLog)
	}
	if strings.Contains(argvLog, "password=") {
		t.Fatalf("argv 仍带 password= 参数：\n%s", argvLog)
	}
	if !strings.Contains(argvLog, "pgpass=/") {
		t.Fatalf("查询串口令必须走 PGPASSFILE：\n%s", argvLog)
	}
}

// TestUpdateShStripsQueryPasswordWithoutUserinfo 钉 HIGH（H4 复查）：
// 没有 userinfo 的 DSN 也可能把口令写在查询串里
// （postgres://host:port/db?password=...）。这种形态同样必须摘掉。
func TestUpdateShStripsQueryPasswordWithoutUserinfo(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	dsn := "postgres://127.0.0.1:5432/yiban?password=" + u2CanaryPassword + "&sslmode=disable"
	if err := os.WriteFile(filepath.Join(f.root, "etc/yiban/server.env"),
		[]byte("YIBAN_DATABASE_URL="+dsn+"\n"), 0o600); err != nil {
		t.Fatalf("write env: %v", err)
	}
	newBin := fakeBin(t, f.binDir, "yiban-server-new", "echo NEW\n")
	out, rc := runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--allow-unsigned")
	if rc != 0 {
		t.Fatalf("update rc=%d out=%s", rc, out)
	}
	argvLog := readAll(t, f.env["U2_ARGV_LOG"])
	if strings.Contains(argvLog, u2CanaryPassword) || strings.Contains(argvLog, "password=") {
		t.Fatalf("无 userinfo 的 ?password= 泄漏到 argv：\n%s", argvLog)
	}
	if !strings.Contains(argvLog, "sslmode=disable") {
		t.Fatalf("其余查询参数必须保留：\n%s", argvLog)
	}
	if !strings.Contains(argvLog, "pgpass=/") {
		t.Fatalf("查询串口令必须走 PGPASSFILE：\n%s", argvLog)
	}
}

// TestUpdateShStripsQueryPasswordWithoutPath 钉 H4（复审五轮）：
// 连路径段都没有的 URI（postgres://host:port?password=...）也必须解析查询串，
// 否则口令原样留在 psql/pg_dump 的 argv 里。
func TestUpdateShStripsQueryPasswordWithoutPath(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	dsn := "postgres://127.0.0.1:5432?password=" + u2CanaryPassword + "&sslmode=disable"
	if err := os.WriteFile(filepath.Join(f.root, "etc/yiban/server.env"),
		[]byte("YIBAN_DATABASE_URL="+dsn+"\n"), 0o600); err != nil {
		t.Fatalf("write env: %v", err)
	}
	newBin := fakeBin(t, f.binDir, "yiban-server-new", "echo NEW\n")
	out, rc := runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--allow-unsigned")
	if rc != 0 {
		t.Fatalf("update rc=%d out=%s", rc, out)
	}
	argvLog := readAll(t, f.env["U2_ARGV_LOG"])
	if strings.Contains(argvLog, u2CanaryPassword) || strings.Contains(argvLog, "password=") {
		t.Fatalf("无路径段的 ?password= 泄漏到 argv：\n%s", argvLog)
	}
	if !strings.Contains(argvLog, "sslmode=disable") {
		t.Fatalf("其余查询参数必须保留：\n%s", argvLog)
	}
	if !strings.Contains(argvLog, "pgpass=/") {
		t.Fatalf("查询串口令必须走 PGPASSFILE：\n%s", argvLog)
	}
}

// TestUpdateShRejectsWritableBackupParent 钉 MEDIUM-5：
// 只查叶子不够——/tmp/evil/backups 的父目录谁都能写，服务用户能把 evil 换名。
func TestUpdateShRejectsWritableBackupParent(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	newBin := fakeBin(t, f.binDir, "yiban-server-new", "echo NEW\n")
	for _, dir := range []string{"/tmp/yiban-evil/backups", "/var/tmp/yiban-evil/backups"} {
		out, rc := runScript(t, scriptPath(t, "update.sh"), f.env,
			"--server-bin", newBin, "--allow-unsigned", "--backup-dir", dir)
		if rc != 2 {
			t.Fatalf("--backup-dir %s 的父目录可写，必须 exit 2：rc=%d out=%s", dir, rc, out)
		}
		if !strings.Contains(out, "parent") {
			t.Fatalf("拒绝必须点名父目录：%s", out)
		}
	}
}

// TestUpdateShAcceptsUpdaterBackupRoot 钉 MEDIUM：更新器自己的备份根
// （/var/lib/yiban-updater/backups）必须被 --backup-dir 接受，防名单误伤。
func TestUpdateShAcceptsUpdaterBackupRoot(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	newBin := fakeBin(t, f.binDir, "yiban-server-new", "echo NEW\n")
	root := filepath.Join(f.root, "var/lib/yiban-updater/backups")
	out, rc := runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--allow-unsigned", "--backup-dir", root)
	if rc != 0 {
		t.Fatalf("默认更新器备份根必须被接受：rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "backup: "+root) {
		t.Fatalf("备份应落在 %s：%s", root, out)
	}
	// 服务用户的 HOME 子目录必须被拒（那里归服务用户，它能换名/替换）。
	home := filepath.Join(f.root, "var/lib/yiban")
	out, rc = runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--allow-unsigned", "--backup-dir", home)
	if rc != 2 {
		t.Fatalf("服务用户目录做备份根应 exit 2：rc=%d out=%s", rc, out)
	}
}

// TestUpdateShRejectsSymlinkedStateDir 钉 HIGH-3：
// 状态目录被换成软链时，root 的 >> / chmod 会跟随到别处（例如 /etc/passwd）。
// 必须在写入之前 exit 2。
func TestUpdateShRejectsSymlinkedStateDir(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	updater := filepath.Join(f.root, "var/lib/yiban-updater")
	if err := os.MkdirAll(updater, 0o700); err != nil {
		t.Fatalf("mkdir updater root: %v", err)
	}
	evil := filepath.Join(f.root, "evil-target")
	if err := os.MkdirAll(evil, 0o755); err != nil {
		t.Fatalf("mkdir evil: %v", err)
	}
	if err := os.Symlink(evil, filepath.Join(updater, "state")); err != nil {
		t.Skipf("SKIP: 本平台不支持符号链接：%v", err)
	}
	newBin := fakeBin(t, f.binDir, "yiban-server-new", "echo NEW\n")
	out, rc := runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--allow-unsigned")
	if rc != 2 {
		t.Fatalf("软链状态目录必须 exit 2：rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "symlinked updater directory") {
		t.Fatalf("必须点名软链：%s", out)
	}
	if _, err := os.Stat(filepath.Join(evil, "update.log")); err == nil {
		t.Fatalf("root 不得顺着软链写日志（%s/update.log 被创建）", evil)
	}
	// M6 变体：目标里预置 result=running 的状态文件，EXIT trap 也不得写穿。
	planted := []byte("{\n  \"result\": \"running\"\n}\n")
	if err := os.WriteFile(filepath.Join(evil, "update-state.json"), planted, 0o600); err != nil {
		t.Fatalf("plant state: %v", err)
	}
	out, rc = runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--allow-unsigned")
	if rc != 2 {
		t.Fatalf("软链状态目录（预置 running）必须 exit 2：rc=%d out=%s", rc, out)
	}
	if got := readAll(t, filepath.Join(evil, "update-state.json")); got != string(planted) {
		t.Fatalf("root 顺着软链改了预置状态文件：\n%s", got)
	}
}

// TestUpdateShReplacesPlantedUISymlink 钉 HIGH（复审六轮）：
// 服务用户能把 $SERVICE_HOME/ui 预置成软链；root 的 cp/chmod 若顺着它走，
// 会把 /root 或旧备份写坏。落位必须走 root 独占暂存目录 + mv -T 原子替换。
func TestUpdateShReplacesPlantedUISymlink(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	victim := filepath.Join(f.root, "victim")
	sub := filepath.Join(victim, "sub")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatalf("mkdir victim: %v", err)
	}
	secret := filepath.Join(victim, "index.html")
	if err := os.WriteFile(secret, []byte("VICTIM"), 0o600); err != nil {
		t.Fatalf("write victim: %v", err)
	}
	hidden := filepath.Join(sub, "keep.txt")
	if err := os.WriteFile(hidden, []byte("KEEP"), 0o600); err != nil {
		t.Fatalf("write victim sub: %v", err)
	}
	if err := os.Chmod(sub, 0o700); err != nil {
		t.Fatalf("chmod victim sub: %v", err)
	}
	uiDir := filepath.Join(f.root, "var/lib/yiban/ui")
	if err := os.MkdirAll(filepath.Dir(uiDir), 0o755); err != nil {
		t.Fatalf("mkdir ui parent: %v", err)
	}
	if err := os.Symlink(victim, uiDir); err != nil {
		t.Skipf("SKIP: 本平台不支持符号链接：%v", err)
	}
	newBin := fakeBin(t, f.binDir, "yiban-server-new", "echo NEW\n")
	newUI := writeUIDistDir(t, "new-ui")

	out, rc := runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--ui-dir", newUI, "--allow-unsigned")
	if rc != 0 {
		t.Fatalf("update rc=%d out=%s", rc, out)
	}
	if info, err := os.Lstat(uiDir); err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("安装位 ui 必须是真实目录：err=%v", err)
	}
	if body := readAll(t, filepath.Join(uiDir, "index.html")); !strings.Contains(body, "new-ui") {
		t.Fatalf("页面没有落位：\n%s", body)
	}
	// 受害目录：字节与权限都不能被动过。
	if body := readAll(t, secret); body != "VICTIM" {
		t.Fatalf("软链目标被改写：%q", body)
	}
	if body := readAll(t, hidden); body != "KEEP" {
		t.Fatalf("软链目标子文件被改写：%q", body)
	}
	if info, err := os.Stat(secret); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("软链目标文件权限被改：%v", err)
	}
	if info, err := os.Stat(sub); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("软链目标子目录权限被改：%v", err)
	}
	// 预置软链直接摘掉，不进 .bak（否则回滚会把它换回来）。
	if info, err := os.Lstat(uiDir + ".bak"); err == nil && info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("ui.bak 不得是预置软链")
	}
}

// TestUpdateShMissingBackupCLIKeepsManualAction 钉 MEDIUM（复审六轮）：
// 备份里没有 CLI 时，回滚不能把新 CLI 留在安装位却退 1——按「CLI 未回滚」
// 收口：manual action + exit 2。
func TestUpdateShMissingBackupCLIKeepsManualAction(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	// 已装 CLI 删掉：备份阶段就没有 bin/yiban-cli 可抄。
	if err := os.Remove(filepath.Join(f.root, "usr/local/bin/yiban-cli")); err != nil {
		t.Fatalf("remove installed cli: %v", err)
	}
	// 自检门走 PATH 里的桩（同一份 JSON 输出能力）。
	fakeUpdateCLI(t, f.binDir, "yiban-cli", "")
	// 新版 CLI：迁移成功；第一次探活失败（之后成功），让回滚走到 CLI 分支。
	counter := filepath.Join(t.TempDir(), "probe")
	newCLI := fakeUpdateCLI(t, f.binDir, "yiban-cli-new", `  migrate) exit 0 ;;
  healthcheck)
    if [ ! -f "`+counter+`" ]; then : > "`+counter+`"; exit 1; fi
    exit 0
    ;;`)
	newBin := fakeBin(t, f.binDir, "yiban-server-new", "echo NEW\n")

	out, rc := runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--cli-bin", newCLI, "--allow-unsigned")
	if rc != 2 {
		t.Fatalf("备份缺 CLI 应 exit 2：rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "backup has no yiban-cli") {
		t.Fatalf("必须点名备份缺 CLI：%s", out)
	}
	if !strings.Contains(out, "backup cli was NOT restored") {
		t.Fatalf("必须点明 CLI 未回滚：%s", out)
	}
	if !strings.Contains(out, "manual action required") {
		t.Fatalf("必须打印 manual action：%s", out)
	}
	// 安装位 CLI 仍是本轮换上的新版（没有被换成「无」）。
	if body := readAll(t, filepath.Join(f.root, "usr/local/bin/yiban-cli")); !strings.Contains(body, "probe") {
		t.Fatalf("安装位 CLI 应保持本轮换上的新版：\n%s", body)
	}
	// 旧 server 已换回并健康（回滚走完了）。
	if body := readAll(t, filepath.Join(f.root, "usr/local/bin/yiban-server")); !strings.Contains(body, "OLD-SERVER") {
		t.Fatalf("旧 server 应已换回：\n%s", body)
	}
}

// TestUpdateShPhotosTarDoesNotFollowSymlinks 钉复审建议：
// 照片目录内部的软链只存链接本身，不把软链指向的 root-only 文件读进备份。
func TestUpdateShPhotosTarDoesNotFollowSymlinks(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	photos := filepath.Join(f.root, "var/lib/yiban/photos")
	if err := os.MkdirAll(photos, 0o755); err != nil {
		t.Fatalf("mkdir photos: %v", err)
	}
	if err := os.WriteFile(filepath.Join(photos, "a.jpg"), []byte("PHOTO"), 0o600); err != nil {
		t.Fatalf("write photo: %v", err)
	}
	secret := filepath.Join(f.root, "outside-secret.txt")
	if err := os.WriteFile(secret, []byte("TOPSECRET"), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	if err := os.Symlink(secret, filepath.Join(photos, "link.txt")); err != nil {
		t.Skipf("SKIP: 本平台不支持符号链接：%v", err)
	}
	f.env["YIBAN_PHOTO_DIR"] = photos
	newBin := fakeBin(t, f.binDir, "yiban-server-new", "echo NEW\n")
	out, rc := runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--allow-unsigned")
	if rc != 0 {
		t.Fatalf("update rc=%d out=%s", rc, out)
	}
	dirs := f.backupDirs(t)
	if len(dirs) != 1 {
		t.Fatalf("应只有一份备份，got %v", dirs)
	}
	tarPath := filepath.Join(dirs[0], "photos.tar")
	linkBody, err := exec.Command("tar", "-xOf", tarPath, "photos/link.txt").Output()
	if err != nil {
		t.Fatalf("tar -xOf (link): %v", err)
	}
	if strings.Contains(string(linkBody), "TOPSECRET") {
		t.Fatalf("photos.tar 跟随软链读进了 root-only 文件：%q", string(linkBody))
	}
	// 真实照片必须在包里。
	photoBody, err := exec.Command("tar", "-xOf", tarPath, "photos/a.jpg").Output()
	if err != nil {
		t.Fatalf("tar -xOf (photo): %v", err)
	}
	if !strings.Contains(string(photoBody), "PHOTO") {
		t.Fatalf("photos.tar 缺真实照片：%q", string(photoBody))
	}
}

// TestUpdateShPhotosSymlinkWithTrailingSlash 钉复审 M1（尾斜杠回归）：
// YIBAN_PHOTO_DIR 带尾斜杠时 [ -L ] 为假，之前不会解析软链，photos.tar
// 只剩链接本身（照片静默缺失）。现在无条件 readlink -f。
func TestUpdateShPhotosSymlinkWithTrailingSlash(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	store := filepath.Join(f.root, "photo-store")
	if err := os.MkdirAll(store, 0o755); err != nil {
		t.Fatalf("mkdir store: %v", err)
	}
	if err := os.WriteFile(filepath.Join(store, "a.jpg"), []byte("PHOTO"), 0o600); err != nil {
		t.Fatalf("write photo: %v", err)
	}
	link := filepath.Join(f.root, "var/lib/yiban/photos")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatalf("mkdir photos parent: %v", err)
	}
	if err := os.Symlink(store, link); err != nil {
		t.Skipf("SKIP: 本平台不支持符号链接：%v", err)
	}
	// 尾斜杠形态：旧实现 [ -L "$dir" ] 为假，软链不解析。
	f.env["YIBAN_PHOTO_DIR"] = link + "/"
	newBin := fakeBin(t, f.binDir, "yiban-server-new", "echo NEW\n")
	out, rc := runScript(t, scriptPath(t, "update.sh"), f.env,
		"--server-bin", newBin, "--allow-unsigned")
	if rc != 0 {
		t.Fatalf("update rc=%d out=%s", rc, out)
	}
	dirs := f.backupDirs(t)
	if len(dirs) != 1 {
		t.Fatalf("应只有一份备份，got %v", dirs)
	}
	tarPath := filepath.Join(dirs[0], "photos.tar")
	body, err := exec.Command("tar", "-xOf", tarPath, "photo-store/a.jpg").Output()
	if err != nil {
		t.Fatalf("photos.tar 里没有真实照片（尾斜杠软链未解析？）：%v", err)
	}
	if !strings.Contains(string(body), "PHOTO") {
		t.Fatalf("photos.tar 内容不对：%q", string(body))
	}
}

// TestUpdateShRejectsPhotoDirResolvingToSensitiveTargets 钉复审 M2：
// 照片目录解析后如果是状态/备份根或系统目录，root 会把 root-only 文件
// tar 进备份（0600 挡不住 tar -xOf）。必须在备份前置失败。
func TestUpdateShRejectsPhotoDirResolvingToSensitiveTargets(t *testing.T) {
	requireBash(t)
	f := newU2Fixture(t)
	link := filepath.Join(f.root, "var/lib/yiban/photos")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatalf("mkdir photos parent: %v", err)
	}
	stateDir := filepath.Join(f.root, "var/lib/yiban-updater/state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("mkdir state: %v", err)
	}
	newBin := fakeBin(t, f.binDir, "yiban-server-new", "echo NEW\n")

	for _, target := range []string{stateDir, "/etc"} {
		if err := os.Remove(link); err != nil && !os.IsNotExist(err) {
			t.Fatalf("remove link: %v", err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("SKIP: 本平台不支持符号链接：%v", err)
		}
		f.env["YIBAN_PHOTO_DIR"] = link
		out, rc := runScript(t, scriptPath(t, "update.sh"), f.env,
			"--server-bin", newBin, "--allow-unsigned")
		if rc != 2 {
			t.Fatalf("照片目录指向 %s 应 exit 2：rc=%d out=%s", target, rc, out)
		}
		if !strings.Contains(out, "photo dir resolves to a system/updater directory") {
			t.Fatalf("必须点名解析目标：%s", out)
		}
		if n := len(f.backupDirs(t)); n != 0 {
			t.Fatalf("失败轮不得留下备份目录，got %d", n)
		}
	}
}
