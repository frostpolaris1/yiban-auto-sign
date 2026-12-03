package main

// install.sh / update.sh 的干跑 e2e。
//
// # 功能
// 假根目录（YIBAN_INSTALL_ROOT）+ 假 systemctl（SYSTEMCTL）+
// 假二进制：断言文件树落位、systemd 调用序列、健康检查重试、
// 以及 update 的迁移失败回滚分支。
// 无签名调用点显式带 --allow-unsigned：默认强制验签（E-3）的逃生口。
// 本文件**不**装真服务、**不**碰真 /etc、**不**要求 root。
//
// # 口径
// Windows 无 bash 与 POSIX 文件语义，整文件跳过并打印原因。

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// scriptPath 返回 deploy/baremetal 下脚本的绝对路径。
func scriptPath(t *testing.T, name string) string {
	t.Helper()
	p, err := filepath.Abs(filepath.Join("..", "..", "..", "deploy", "baremetal", name))
	if err != nil {
		t.Fatalf("resolve script: %v", err)
	}
	return p
}

// requireBash 在非 unix 平台显性跳过。
func requireBash(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("SKIP: Windows 没有 bash 与 POSIX 文件语义，干跑 e2e 无法构造")
	}
}

// runScript 执行 bash 脚本并返回 stdout+stderr 与退出码。
// env 追加在进程环境之后：同名键以后写的为准。
func runScript(t *testing.T, script string, env map[string]string, args ...string) (string, int) {
	t.Helper()
	// 用固定 umask 起脚本：测试机（尤其 sudo -u）可能继承 0002，
	// 让 mkdir 产生的父目录变成组可写，update.sh 的备份路径守卫会正确拒绝。
	cmd := exec.Command("bash", append([]string{"-c", "umask 022; exec bash \"$@\"", "bash", script}, args...)...)
	cmd.Env = os.Environ()
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	rc := 0
	if exit, ok := err.(*exec.ExitError); ok {
		rc = exit.ExitCode()
	} else if err != nil {
		t.Fatalf("run %s: %v", script, err)
	}
	return buf.String(), rc
}

// fakeBin 写一个可执行的 shell 脚本当假二进制。
func fakeBin(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatalf("write fake bin %s: %v", name, err)
	}
	return p
}

// readAll 读文件树断言用的文件内容。
func readAll(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(body)
}

// selfcheckPassJSON 是一份「全 PASS」的自检报告（U1 的 --json 形状）。
// 用 MarshalIndent 的缩进形状：name/status/detail 各占一行，
// update.sh 的失败摘要按行解析。
const selfcheckPassJSON = `{
  "schema_version": 1,
  "generated_at": "2026-11-04T00:00:00Z",
  "build": {
    "version": "0.0.0-test",
    "commit": "test",
    "build_time": "test"
  },
  "checks": [
    {
      "name": "config.dsn",
      "status": "PASS",
      "detail": "已设置"
    }
  ],
  "summary": {
    "pass": 1,
    "fail": 0,
    "skip": 0,
    "exit_code": 0
  }
}`

// installFakeUpdateCLI 在安装位放一个已装的 yiban-cli 桩。
// U2 起 update.sh 在停服前跑 `yiban-cli selfcheck --json`（fail-closed），
// 干跑用例必须让这一步可判：桩返回一份 schema_version=1 的全 PASS 报告。
// 其余子命令给安全缺省（migrate/healthcheck/backup 成功）；
// 需要失败行为的用例用 fakeUpdateCLI 覆盖 migrate/healthcheck。
func installFakeUpdateCLI(t *testing.T, root string) string {
	t.Helper()
	return fakeUpdateCLI(t, filepath.Join(root, "usr/local/bin"), "yiban-cli", "")
}

// fakeUpdateCLI 写一个 yiban-cli 桩：selfcheck/version/backup 固定行为，
// extra 是额外的 case 分支（migrate/healthcheck 等），直接拼在 `case "$1" in`
// 之内。升级成功后新版 CLI 会落到安装位，所以 --cli-bin 桩也必须能跑
// selfcheck（第二次运行时它是「已安装」的那一份）。
func fakeUpdateCLI(t *testing.T, dir, name, extra string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir fake cli dir: %v", err)
	}
	body := `case "$1" in
  selfcheck)
    if [ -n "${FAKE_SELFCHECK_ARGS:-}" ]; then printf '%s\n' "$*" >> "$FAKE_SELFCHECK_ARGS"; fi
    case "$2" in
      --json) cat <<'JSON'
` + selfcheckPassJSON + `
JSON
        exit 0 ;;
      --record-keys) echo "recorded"; exit 0 ;;
    esac ;;
` + extra + `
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

// fakePgTools 装备份/预检链路需要的三个 pg 客户端桩：
// pg_dump 按 --file= 建出转储；pg_restore --list 打印一段 TOC；
// psql 回答 CREATEDB、goose 版本与 public 基表数。
func fakePgTools(t *testing.T, dir string) {
	t.Helper()
	fakePgDump(t, dir)
	fakeBin(t, dir, "pg_restore", `
for a in "$@"; do
  case "$a" in
    --list) echo "; TOC"; echo "1; 1259 16385 TABLE public users yiban"; exit 0 ;;
  esac
done
exit 0
`)
	fakeBin(t, dir, "psql", `
case "$*" in
  *rolcreatedb*) echo t ;;
  *goose_db_version*) echo 16 ;;
  *information_schema.tables*) echo 20 ;;
  *current_database*) printf 'yiban' ;;
  *) echo 0 ;;
esac
exit 0
`)
}

func TestInstallShDryRun(t *testing.T) {
	requireBash(t)
	root := t.TempDir()
	sysctlLog := filepath.Join(t.TempDir(), "systemctl.log")
	binDir := t.TempDir()
	serverBin := fakeBin(t, binDir, "yiban-server", "while :; do sleep 1; done")
	cliBin := fakeBin(t, binDir, "yiban-cli", `
case "$1" in
  healthcheck) [ -f "$FAKE_HEALTH_OK" ] && exit 0 || exit 1 ;;
  migrate) echo "schema version 16" ;;
esac
exit 0
`)
	healthFlag := filepath.Join(t.TempDir(), "health-ok")

	env := map[string]string{
		"YIBAN_INSTALL_ROOT": root,
		"SYSTEMCTL": fakeBin(t, binDir, "systemctl",
			"echo \"systemctl $*\" >> \""+sysctlLog+"\"\nexit 0\n"),
		"YIBAN_DATABASE_URL":          "postgres://yiban:pw@127.0.0.1:5432/yiban?sslmode=disable",
		"FAKE_HEALTH_OK":              healthFlag,
		"PATH":                        binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"YIBAN_HEALTH_RETRIES":        "3",
		"YIBAN_HEALTH_RETRY_INTERVAL": "0",
	}

	// 第一次：健康检查不打标 → 安装应重试后失败（退出非 0）但文件树已落位。
	out, rc := runScript(t, scriptPath(t, "install.sh"), env,
		"--server-bin", serverBin, "--cli-bin", cliBin)
	if rc == 0 {
		t.Fatalf("healthcheck not reachable, install must fail; out=%s", out)
	}
	firstOut := out

	// 文件树断言。
	for _, p := range []string{
		filepath.Join(root, "usr/local/bin/yiban-server"),
		filepath.Join(root, "usr/local/bin/yiban-cli"),
		filepath.Join(root, "etc/yiban/server.env"),
		filepath.Join(root, "etc/yiban/server.env.example"),
		filepath.Join(root, "etc/systemd/system/yiban.service"),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("install tree missing %s: %v\nout=%s", p, err, out)
		}
	}
	// 安装位不得再有运行名册：名册随二进制嵌入。
	if _, err := os.Stat(filepath.Join(root, "etc/yiban/registry.json")); err == nil {
		t.Fatal("install.sh 不得再安装 /etc/yiban/registry.json（名册已随二进制嵌入）")
	}
	// 运行模板必须与仓库内那份逐字节一致：运维照它补键。
	wantExample, err := os.ReadFile(filepath.Join("..", "..", "..", "deploy", "baremetal", "server.env.example"))
	if err != nil {
		t.Fatalf("read server.env template: %v", err)
	}
	if got := []byte(readAll(t, filepath.Join(root, "etc/yiban/server.env.example"))); !bytes.Equal(got, wantExample) {
		t.Fatalf("安装的 server.env.example 与 deploy/baremetal/server.env.example 不一致（%d vs %d 字节）", len(got), len(wantExample))
	}
	// 模板不含密钥：秘密键必须是空值。
	exampleBody := readAll(t, filepath.Join(root, "etc/yiban/server.env.example"))
	for _, key := range []string{"YIBAN_HASH_PEPPER=", "YIBAN_CREDENTIAL_KEY=", "YIBAN_MAIL_PASS="} {
		if !strings.Contains(exampleBody, key+"\n") {
			t.Fatalf("server.env.example 的 %s 必须留空:\n%s", key, exampleBody)
		}
	}
	envBody := readAll(t, filepath.Join(root, "etc/yiban/server.env"))
	for _, key := range []string{"YIBAN_ENV=", "YIBAN_HASH_PEPPER=", "YIBAN_CREDENTIAL_KEY=", "YIBAN_DATABASE_URL="} {
		if !strings.Contains(envBody, key) {
			t.Fatalf("server.env missing %s:\n%s", key, envBody)
		}
	}
	unit := readAll(t, filepath.Join(root, "etc/systemd/system/yiban.service"))
	if !strings.Contains(unit, "ExecStart=/usr/local/bin/yiban-server") ||
		!strings.Contains(unit, "User=yiban") ||
		!strings.Contains(unit, "EnvironmentFile=/etc/yiban/server.env") {
		t.Fatalf("unit file shape wrong:\n%s", unit)
	}
	log := readAll(t, sysctlLog)
	if !strings.Contains(log, "daemon-reload") ||
		!strings.Contains(log, "enable yiban.service") ||
		!strings.Contains(log, "restart yiban.service") {
		t.Fatalf("systemctl sequence missing steps:\n%s", log)
	}
	// 密钥值不得出现在 stdout：只允许路径与指纹（首配那次才有指纹）。
	for _, line := range strings.Split(envBody, "\n") {
		for _, key := range []string{"YIBAN_HASH_PEPPER=", "YIBAN_CREDENTIAL_KEY="} {
			if strings.HasPrefix(line, key) {
				secret := strings.TrimPrefix(line, key)
				if secret != "" && strings.Contains(firstOut, secret) {
					t.Fatalf("install printed the value of %s (must print only a fingerprint)", key)
				}
			}
		}
	}
	if !strings.Contains(firstOut, "values are NOT printed") ||
		!strings.Contains(firstOut, "secret fingerprint YIBAN_HASH_PEPPER sha256:") {
		t.Fatalf("install must report the destination and fingerprints, not values; out=%s", firstOut)
	}

	// 第二次：健康检查放行 → 安装应走完并退出 0。
	touchHealthFlag(t, healthFlag)
	out, rc = runScript(t, scriptPath(t, "install.sh"), env,
		"--server-bin", serverBin, "--cli-bin", cliBin)
	if rc != 0 {
		t.Fatalf("install with healthy probe: rc=%d out=%s", rc, out)
	}
	// 部署的最后一步必须被点名：干净库还没有可登录账号。
	if !strings.Contains(out, "user create-master") {
		t.Fatalf("install must print the create-master next step; out=%s", out)
	}
	// 提示必须给出环境载入方式：.env 是 0600 root-only，
	// 新开的 shell 里 YIBAN_* 未设置，直接跑 create-master 会报缺 DSN。
	if !strings.Contains(out, "set -a; . /etc/yiban/server.env; set +a") {
		t.Fatalf("install must print how to load /etc/yiban/server.env before create-master; out=%s", out)
	}
	// 口令只走管道：推荐用法不得把口令、DSN、pepper 写进 argv。
	if !strings.Contains(out, "--password-stdin") {
		t.Fatalf("install must recommend --password-stdin; out=%s", out)
	}
	for _, bad := range []string{"--password <", "--dsn <", "--pepper <"} {
		if strings.Contains(out, bad) {
			t.Fatalf("install must not recommend argv secrets (%q); out=%s", bad, out)
		}
	}
	// 安装单元必须打印一条 create-master 命令：判定是「有管道 + 子命令」同一行。
	if !strings.Contains(out, "| yiban-cli user create-master") {
		t.Fatalf("install must print the piped create-master command; out=%s", out)
	}
}

// TestInstallShSecuresExistingEnv 钉住已有 server.env 的权限。
// 预置 0644 的 server.env：安装后必须是 0600，否则同机其他用户可读密钥。
func TestInstallShSecuresExistingEnv(t *testing.T) {
	requireBash(t)
	root := t.TempDir()
	binDir := t.TempDir()
	sysctlLog := filepath.Join(t.TempDir(), "systemctl.log")
	serverBin := fakeBin(t, binDir, "yiban-server", "while :; do sleep 1; done")
	cliBin := fakeBin(t, binDir, "yiban-cli", "exit 0\n")
	envDir := filepath.Join(root, "etc/yiban")
	if err := os.MkdirAll(envDir, 0o755); err != nil {
		t.Fatalf("mkdir env dir: %v", err)
	}
	envPath := filepath.Join(envDir, "server.env")
	if err := os.WriteFile(envPath, []byte("YIBAN_ENV=production\n"), 0o644); err != nil {
		t.Fatalf("write server.env: %v", err)
	}
	// 确保预置位确实是 0644：umask 可能压掉组/其他位。
	if err := os.Chmod(envPath, 0o644); err != nil {
		t.Fatalf("chmod server.env: %v", err)
	}

	env := map[string]string{
		"YIBAN_INSTALL_ROOT": root,
		"SYSTEMCTL": fakeBin(t, binDir, "systemctl",
			"echo \"systemctl $*\" >> \""+sysctlLog+"\"\nexit 0\n"),
		"YIBAN_DATABASE_URL": "postgres://yiban:pw@127.0.0.1:5432/yiban",
		"PATH":               binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
	}
	if out, rc := runScript(t, scriptPath(t, "install.sh"), env,
		"--server-bin", serverBin, "--cli-bin", cliBin); rc != 0 {
		t.Fatalf("install rc=%d out=%s", rc, out)
	}
	info, err := os.Stat(envPath)
	if err != nil {
		t.Fatalf("stat server.env: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf(".env 权限 = %04o，want 0600（已有文件也必须收紧）", perm)
	}
}

func touchHealthFlag(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("ok"), 0o644); err != nil {
		t.Fatalf("touch health flag: %v", err)
	}
}

// TestInstallShPhotoDirAllowlist 钉住 YIBAN_PHOTO_DIR 的白名单：
// 只有 /var/lib/yiban/ 下的真实子目录能进 ReadWritePaths 与 chown。
// 拒绝必须发生在写 unit/建目录/chown 之前（这里用 dry-run 断言 unit 未生成；
// 真 root 的“无 chown”由 deploy-baremetal-e2e 的 B6c 断言属主未变）。
func TestInstallShPhotoDirAllowlist(t *testing.T) {
	requireBash(t)
	bad := []struct {
		name  string
		photo string
	}{
		{"home", "/home"},
		{"root", "/root"},
		{"run-user", "/run/user"},
		{"tmp", "/tmp"},
		{"var-tmp", "/var/tmp"},
		{"dev-shm", "/dev/shm"},
		{"etc", "/etc"},
		{"usr", "/usr"},
		{"opt", "/opt"},
		{"srv", "/srv"},
		{"var-log", "/var/log"},
		{"service-home", "/var/lib/yiban"},
		{"updater-root", "/var/lib/yiban-updater"},
		{"dotdot-escape", "/var/lib/yiban/photos/../.."},
	}
	for _, tc := range bad {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			root, env, serverBin, cliBin := installDryRunEnv(t, tc.photo, false)
			out, rc := installDryRun(t, env, serverBin, cliBin)
			if rc != 2 {
				t.Fatalf("YIBAN_PHOTO_DIR=%s: rc=%d, want 2\nout=%s", tc.photo, rc, out)
			}
			if _, err := os.Stat(filepath.Join(root, "etc/systemd/system/yiban.service")); err == nil {
				t.Fatalf("YIBAN_PHOTO_DIR=%s: unit written despite rejection", tc.photo)
			}
		})
	}
	t.Run("reject_symlink", func(t *testing.T) {
		root, env, serverBin, cliBin := installDryRunEnv(t, "/var/lib/yiban/photos", true)
		out, rc := installDryRun(t, env, serverBin, cliBin)
		if rc != 2 {
			t.Fatalf("symlinked photo dir: rc=%d, want 2\nout=%s", rc, out)
		}
		if _, err := os.Stat(filepath.Join(root, "etc/systemd/system/yiban.service")); err == nil {
			t.Fatal("unit written despite symlinked photo dir")
		}
	})
	t.Run("accept_default", func(t *testing.T) {
		root, env, serverBin, cliBin := installDryRunEnv(t, "/var/lib/yiban/photos", false)
		out, rc := installDryRun(t, env, serverBin, cliBin)
		if rc != 0 {
			t.Fatalf("default photo dir: rc=%d, want 0\nout=%s", rc, out)
		}
		unit := readAll(t, filepath.Join(root, "etc/systemd/system/yiban.service"))
		if !strings.Contains(unit, "ReadWritePaths=-/var/lib/yiban/photos") {
			t.Fatalf("unit missing ReadWritePaths for the accepted dir:\n%s", unit)
		}
		if info, err := os.Stat(filepath.Join(root, "var/lib/yiban/photos")); err != nil || !info.IsDir() {
			t.Fatalf("photo dir not created: %v", err)
		}
	})
}

// installDryRunEnv 造一份预置 server.env 与假二进制；photo 写进 YIBAN_PHOTO_DIR。
// symlink=true 时在干跑前缀下把 photos 做成指向 etc 的软链。
func installDryRunEnv(t *testing.T, photo string, symlink bool) (string, map[string]string, string, string) {
	t.Helper()
	root := t.TempDir()
	binDir := t.TempDir()
	serverBin := fakeBin(t, binDir, "yiban-server", "exit 0\n")
	cliBin := fakeBin(t, binDir, "yiban-cli", "exit 0\n")
	envDir := filepath.Join(root, "etc/yiban")
	if err := os.MkdirAll(envDir, 0o755); err != nil {
		t.Fatalf("mkdir env dir: %v", err)
	}
	if symlink {
		if err := os.MkdirAll(filepath.Join(root, "var/lib/yiban"), 0o755); err != nil {
			t.Fatalf("mkdir photo parent: %v", err)
		}
		if err := os.Symlink(filepath.Join(root, "etc"), filepath.Join(root, "var/lib/yiban/photos")); err != nil {
			t.Fatalf("symlink photo dir: %v", err)
		}
	}
	body := "YIBAN_DATABASE_URL=postgres://yiban:pw@127.0.0.1:5432/yiban\n" +
		"YIBAN_HASH_PEPPER=" + strings.Repeat("a", 64) + "\n" +
		"YIBAN_CREDENTIAL_KEY=" + strings.Repeat("A", 43) + "=\n" +
		"YIBAN_PHOTO_DIR=" + photo + "\n"
	if err := os.WriteFile(filepath.Join(envDir, "server.env"), []byte(body), 0o600); err != nil {
		t.Fatalf("write server.env: %v", err)
	}
	env := map[string]string{
		"YIBAN_INSTALL_ROOT":          root,
		"SYSTEMCTL":                   fakeBin(t, binDir, "systemctl", "exit 0\n"),
		"YIBAN_DATABASE_URL":          "postgres://yiban:pw@127.0.0.1:5432/yiban",
		"YIBAN_HEALTH_RETRIES":        "1",
		"YIBAN_HEALTH_RETRY_INTERVAL": "0",
		"PATH":                        binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
	}
	return root, env, serverBin, cliBin
}

func installDryRun(t *testing.T, env map[string]string, serverBin, cliBin string) (string, int) {
	t.Helper()
	return runScript(t, scriptPath(t, "install.sh"), env,
		"--server-bin", serverBin, "--cli-bin", cliBin)
}

func TestInstallShRejectsMissingBinary(t *testing.T) {
	requireBash(t)
	root := t.TempDir()
	cliBin := fakeBin(t, t.TempDir(), "yiban-cli", "exit 0\n")
	out, rc := runScript(t, scriptPath(t, "install.sh"),
		map[string]string{
			"YIBAN_INSTALL_ROOT": root,
			"SYSTEMCTL":          fakeBin(t, t.TempDir(), "systemctl", "exit 0\n"),
			"YIBAN_DATABASE_URL": "postgres://yiban:pw@127.0.0.1:5432/yiban",
		},
		"--server-bin", "/no/such/yiban-server", "--cli-bin", cliBin)
	if rc == 0 {
		t.Fatalf("missing server binary must fail; out=%s", out)
	}
	if !strings.Contains(out, "yiban-server") {
		t.Fatalf("error must name the missing binary: %s", out)
	}
}

func TestUpdateShRollsBackOnFailedMigration(t *testing.T) {
	requireBash(t)
	root := t.TempDir()
	sysctlLog := filepath.Join(t.TempDir(), "systemctl.log")
	binDir := t.TempDir()
	oldBody := "echo OLD-SERVER\n"
	newBody := "echo NEW-SERVER\n"
	installed := filepath.Join(root, "usr/local/bin/yiban-server")
	if err := os.MkdirAll(filepath.Dir(installed), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(installed, []byte("#!/bin/sh\n"+oldBody), 0o755); err != nil {
		t.Fatalf("seed installed: %v", err)
	}
	// 已装页面与 server.env：失败路径必须保持旧页面。
	oldUIDir := filepath.Join(root, "var/lib/yiban/ui")
	if err := os.MkdirAll(oldUIDir, 0o755); err != nil {
		t.Fatalf("mkdir old ui: %v", err)
	}
	if err := os.WriteFile(filepath.Join(oldUIDir, "index.html"), []byte("old-ui"), 0o644); err != nil {
		t.Fatalf("write old ui: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "etc/yiban"), 0o755); err != nil {
		t.Fatalf("mkdir etc: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc/yiban/server.env"),
		[]byte("YIBAN_UI_DIR=/var/lib/yiban/ui\n"), 0o600); err != nil {
		t.Fatalf("write env: %v", err)
	}
	newUI := writeUIDistDir(t, "new-ui")
	newBin := fakeBin(t, binDir, "yiban-server-new", newBody)
	// U2 起停服前有自检门与统一备份：装已装 CLI 桩与 pg 客户端桩。
	installFakeUpdateCLI(t, root)
	fakePgTools(t, binDir)
	// 假 cli：migrate 在打标文件存在时失败；healthcheck 成功。
	migrateFail := filepath.Join(t.TempDir(), "migrate-fail")
	cliBin := fakeBin(t, binDir, "yiban-cli", `
case "$1" in
  migrate) [ -f "$FAKE_MIGRATE_FAIL" ] && exit 1; exit 0 ;;
  healthcheck) exit 0 ;;
esac
exit 0
`)
	env := map[string]string{
		"YIBAN_INSTALL_ROOT": root,
		"SYSTEMCTL": fakeBin(t, binDir, "systemctl",
			"echo \"systemctl $*\" >> \""+sysctlLog+"\"\nexit 0\n"),
		"FAKE_MIGRATE_FAIL":  migrateFail,
		"YIBAN_DATABASE_URL": "postgres://yiban:pw@127.0.0.1:5432/yiban?sslmode=disable",
		"PATH":               binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
	}
	if err := os.WriteFile(migrateFail, []byte("x"), 0o644); err != nil {
		t.Fatalf("arm migrate fail: %v", err)
	}

	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newBin, "--cli-bin", cliBin,
		"--ui-dir", newUI, "--allow-unsigned")
	if rc == 0 {
		t.Fatalf("failed migration must fail the update; out=%s", out)
	}
	// 失败路径不得留下暂存件：.new 是下次安装的直接输入，残留会掩盖失败。
	if _, err := os.Stat(installed + ".new"); err == nil {
		t.Fatalf("failed migration must not leave %s.new", installed)
	}
	if _, err := os.Stat(filepath.Join(root, "usr/local/bin/yiban-cli.new")); err == nil {
		t.Fatalf("failed migration must not leave yiban-cli.new")
	}
	// 回滚断言：安装位仍是旧二进制。
	if body := readAll(t, installed); !strings.Contains(body, oldBody) {
		t.Fatalf("installed binary must be rolled back to old:\n%s", body)
	}
	log := readAll(t, sysctlLog)
	if !strings.Contains(log, "stop") || !strings.Contains(log, "start") {
		t.Fatalf("rollback must stop then start the service:\n%s", log)
	}
	// 迁移失败时页面不得先动：旧页面原样，暂存目录被清掉。
	if body := readAll(t, filepath.Join(oldUIDir, "index.html")); !strings.Contains(body, "old-ui") {
		t.Fatalf("failed migration must keep the old ui:\n%s", body)
	}
	if _, err := os.Stat(oldUIDir + ".new"); err == nil {
		t.Fatalf("failed migration must not leave %s.new", oldUIDir)
	}

	// 成功分支：撤掉失败标记 → 迁移通过 → 新二进制就位，旧件留 .bak。
	if err := os.Remove(migrateFail); err != nil {
		t.Fatalf("disarm migrate fail: %v", err)
	}
	out, rc = runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newBin, "--cli-bin", cliBin,
		"--ui-dir", newUI, "--allow-unsigned")
	if rc != 0 {
		t.Fatalf("successful update: rc=%d out=%s", rc, out)
	}
	if body := readAll(t, installed); !strings.Contains(body, newBody) {
		t.Fatalf("installed binary must be the new one:\n%s", body)
	}
	bak := installed + ".bak"
	if body := readAll(t, bak); !strings.Contains(body, oldBody) {
		t.Fatalf("old binary must be kept at %s:\n%s", bak, body)
	}
	// 成功时新页面生效，旧页面留 ui.bak。
	if body := readAll(t, filepath.Join(oldUIDir, "index.html")); !strings.Contains(body, "new-ui") {
		t.Fatalf("successful update must activate the new ui:\n%s", body)
	}
	if body := readAll(t, filepath.Join(oldUIDir+".bak", "index.html")); !strings.Contains(body, "old-ui") {
		t.Fatalf("previous ui must be kept at ui.bak:\n%s", body)
	}
}

// ---- update.sh 签名发布物接线（干跑，docs/dev/release-signing.md）----
//
// 被测性质：给了 --manifest/--signature/--pubkey 时，update.sh 在任何文件
// 替换之前验签＋对账 sha256；失败必须点名 (step: signing) 且不碰旧件、
// 不停服务；三件只给一件是用法错误。清单与签名由仓库的
// scripts/release/make-manifest.sh 与 sign.sh 现场生成（顺带钉这两个
// 脚本可用）；密钥用 openssl 现场生成，不留任何仓库痕迹。

// requireOpenssl 在缺 openssl 的环境显性跳过（跳过 ≠ 绿：原因必须可见）。
func requireOpenssl(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("SKIP: openssl 不在 PATH，签名干跑 e2e 无法构造")
	}
}

// 迁移前快照：有 DSN 时先 pg_dump 再 migrate；
// 快照失败即中止，迁移一次都不跑。
func TestUpdateShSnapshotsBeforeMigrate(t *testing.T) {
	requireBash(t)
	root := t.TempDir()
	binDir := t.TempDir()
	callLog := filepath.Join(t.TempDir(), "calls.log")
	installed := filepath.Join(root, "usr/local/bin/yiban-server")
	if err := os.MkdirAll(filepath.Dir(installed), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(installed, []byte("#!/bin/sh\necho OLD\n"), 0o755); err != nil {
		t.Fatalf("seed installed: %v", err)
	}
	installFakeUpdateCLI(t, root)
	newBin := fakeBin(t, binDir, "yiban-server-new", "echo NEW\n")
	cliBin := fakeUpdateCLI(t, binDir, "yiban-cli", `  migrate) echo migrate >> "$CALL_LOG"; exit 0 ;;
  healthcheck) exit 0 ;;`)
	// 假 pg_dump：记录调用，并按 --file= 建出目标文件。
	dumpBody := `
echo "pg_dump $*" >> "$CALL_LOG"
prev=""
for a in "$@"; do
  case "$a" in --file=*) prev="${a#--file=}" ;; esac
done
if [ -n "$prev" ]; then : > "$prev"; fi
exit 0
`
	pgDump := fakeBin(t, binDir, "pg_dump", dumpBody)
	fakeBin(t, binDir, "pg_restore", `
for a in "$@"; do
  case "$a" in --list) echo "; TOC"; echo "1; 1259 16385 TABLE public users yiban"; exit 0 ;; esac
done
exit 0
`)
	fakeBin(t, binDir, "psql", `
case "$*" in
  *rolcreatedb*) echo t ;;
  *goose_db_version*) echo 16 ;;
  *information_schema.tables*) echo 20 ;;
  *) echo 0 ;;
esac
exit 0
`)
	env := map[string]string{
		"YIBAN_INSTALL_ROOT": root,
		"SYSTEMCTL": fakeBin(t, binDir, "systemctl",
			"echo \"systemctl $*\" >> \""+callLog+"\"\nexit 0\n"),
		"CALL_LOG":           callLog,
		"YIBAN_DATABASE_URL": "postgres://snapshot-stub/db",
		"PATH":               binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
	}

	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newBin, "--cli-bin", cliBin, "--allow-unsigned")
	if rc != 0 {
		t.Fatalf("update: rc=%d out=%s", rc, out)
	}
	log := readAll(t, callLog)
	dumpAt, migrateAt := strings.Index(log, "pg_dump"), strings.Index(log, "migrate")
	if dumpAt < 0 || migrateAt < 0 || dumpAt > migrateAt {
		t.Fatalf("备份必须先于迁移：dump=%d migrate=%d\n%s", dumpAt, migrateAt, log)
	}
	dumps, err := filepath.Glob(filepath.Join(root, "var/lib/yiban-updater/backups/*/db.dump"))
	if err != nil || len(dumps) != 1 {
		t.Fatalf("统一备份里的 db.dump 缺失: %v %v", dumps, err)
	}
	// 转储含凭据密文：落盘期间就必须是 0600（umask 077），不是事后 chmod。
	if info, err := os.Stat(dumps[0]); err != nil {
		t.Fatalf("stat dump: %v", err)
	} else if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("转储权限 = %o, want 600", perm)
	}
	// 清单必须存在并覆盖转储：校验失败等于没有备份。
	if body := readAll(t, filepath.Join(filepath.Dir(dumps[0]), "SHA256SUMS")); !strings.Contains(body, "db.dump") {
		t.Fatalf("SHA256SUMS 未覆盖 db.dump:\n%s", body)
	}
	// 备份失败：中止升级；U2 的判据是**不停服、不迁移**（此前是停服后回滚）。
	if err := os.WriteFile(pgDump, []byte("#!/bin/sh\necho dump-failed >> \"$CALL_LOG\"\nexit 1\n"), 0o755); err != nil {
		t.Fatalf("break pg_dump: %v", err)
	}
	// 清空调用记录：只看第二轮，否则第一轮的 migrate 会被当成「失败后仍迁移」。
	if err := os.WriteFile(callLog, nil, 0o644); err != nil {
		t.Fatalf("reset call log: %v", err)
	}
	out, rc = runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newBin, "--cli-bin", cliBin, "--allow-unsigned")
	if rc != 2 {
		t.Fatalf("备份失败必须中止（rc=2）：rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "backup FAILED") {
		t.Fatalf("失败必须点名备份步骤：%s", out)
	}
	log = readAll(t, callLog)
	if strings.Contains(log, "migrate") {
		t.Fatalf("备份失败后不得跑迁移：\n%s", log)
	}
	if strings.Contains(log, "systemctl stop") {
		t.Fatalf("备份失败必须在停服之前中止：\n%s", log)
	}
	// 半成品备份目录不许留着：看着像备份比没有备份更危险。
	left, err := filepath.Glob(filepath.Join(root, "var/lib/yiban-updater/backups/*/db.dump"))
	if err != nil {
		t.Fatalf("glob backups: %v", err)
	}
	if len(left) != 1 {
		t.Fatalf("失败轮不应留下新的备份目录（只应保留第一轮的 1 份）：%v", left)
	}
}

// fakePgDump 装一个成功的 pg_dump 桩：不连数据库，按 --file= 建出目标文件。
// update.sh 在有 DSN 时要求快照；不需要断言快照的用例用它让流程走通。
func fakePgDump(t *testing.T, dir string) string {
	t.Helper()
	return fakeBin(t, dir, "pg_dump", `
prev=""
for a in "$@"; do
  case "$a" in --file=*) prev="${a#--file=}" ;; esac
done
if [ -n "$prev" ]; then : > "$prev"; fi
exit 0
`)
}

// releaseScriptsPath 返回 scripts/release 下脚本的绝对路径。
func releaseScriptsPath(t *testing.T, name string) string {
	t.Helper()
	p, err := filepath.Abs(filepath.Join("..", "..", "..", "scripts", "release", name))
	if err != nil {
		t.Fatalf("resolve release script: %v", err)
	}
	return p
}

// signedManifest 用 openssl 现场生成 Ed25519 密钥对，再调仓库的
// make-manifest.sh 与 sign.sh 产出清单与签名。返回三者路径。
func signedManifest(t *testing.T, dir string, files ...string) (manifest, sig, pub string) {
	t.Helper()
	key := filepath.Join(dir, "release-key.pem")
	pub = filepath.Join(dir, "release-pubkey.pem")
	if out, err := exec.Command("openssl", "genpkey", "-algorithm", "ED25519",
		"-out", key).CombinedOutput(); err != nil {
		t.Fatalf("openssl genpkey: %v\n%s", err, out)
	}
	if out, err := exec.Command("openssl", "pkey", "-in", key,
		"-pubout", "-out", pub).CombinedOutput(); err != nil {
		t.Fatalf("openssl pkey -pubout: %v\n%s", err, out)
	}
	manifest = filepath.Join(dir, "manifest.json")
	args := append([]string{"bash", releaseScriptsPath(t, "make-manifest.sh"), "9.9.9"}, files...)
	out, err := exec.Command(args[0], args[1:]...).Output()
	if err != nil {
		t.Fatalf("make-manifest.sh: %v\n%s", err, out)
	}
	if err := os.WriteFile(manifest, out, 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	sig = filepath.Join(dir, "manifest.sig")
	if out, err := exec.Command("bash", releaseScriptsPath(t, "sign.sh"),
		"--key", key, "--in", manifest, "--out", sig).CombinedOutput(); err != nil {
		t.Fatalf("sign.sh: %v\n%s", err, out)
	}
	return manifest, sig, pub
}

// pinnedFingerprint 算公钥文件内容的 SHA-256（小写十六进制），
// 即 update.sh 与 release-check.sh 比对的那枚信任锚指纹。
func pinnedFingerprint(t *testing.T, pub string) string {
	t.Helper()
	body, err := os.ReadFile(pub)
	if err != nil {
		t.Fatalf("read pubkey %s: %v", pub, err)
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// assertUntouchedAndNotStopped 钉住「校验失败不碰旧件」：
// 安装位字节不变、没有 .bak 或 .new 残留、服务从未被 stop。
func assertUntouchedAndNotStopped(t *testing.T, installed, oldBody, sysctlLog string) {
	t.Helper()
	if body := readAll(t, installed); body != oldBody {
		t.Fatalf("installed binary must be untouched:\n%s", body)
	}
	if _, err := os.Stat(installed + ".bak"); err == nil {
		t.Fatalf("no .bak may be created when verification fails")
	}
	if _, err := os.Stat(installed + ".new"); err == nil {
		t.Fatalf("staged %s.new must be cleaned up on failure", installed)
	}
	if logBytes, err := os.ReadFile(sysctlLog); err == nil &&
		strings.Contains(string(logBytes), "stop") {
		t.Fatalf("service must not be stopped before verification passes:\n%s", logBytes)
	}
}

// signingFixture 摆好干跑环境：假 systemctl 日志、已装旧 server 与假 cli。
// 返回 env 与 systemctl 日志路径。
func signingFixture(t *testing.T) (map[string]string, string) {
	t.Helper()
	root := t.TempDir()
	sysctlLog := filepath.Join(t.TempDir(), "systemctl.log")
	binDir := t.TempDir()
	installed := filepath.Join(root, "usr/local/bin/yiban-server")
	if err := os.MkdirAll(filepath.Dir(installed), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(installed, []byte("#!/bin/sh\necho OLD-SERVER\n"), 0o755); err != nil {
		t.Fatalf("seed installed: %v", err)
	}
	// 假 cli 只经 PATH 发现（update.sh 的 probe 与迁移都走安装位/PATH）；
	// 变量本身不参与断言。
	fakeBin(t, binDir, "yiban-cli", `
case "$1" in
  migrate) echo "schema version 99"; exit 0 ;;
  healthcheck) exit 0 ;;
esac
exit 0
`)
	// 自检门与统一备份的前置：安装位 CLI 能出 JSON 报告，PATH 里有 pg 客户端。
	installFakeUpdateCLI(t, root)
	fakePgTools(t, binDir)
	env := map[string]string{
		"YIBAN_INSTALL_ROOT": root,
		"SYSTEMCTL": fakeBin(t, binDir, "systemctl",
			"echo \"systemctl $*\" >> \""+sysctlLog+"\"\nexit 0\n"),
		"YIBAN_DATABASE_URL": "postgres://yiban:pw@127.0.0.1:5432/yiban?sslmode=disable",
		"PATH":               binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
	}
	return env, sysctlLog
}

func TestUpdateShVerifiesSignedManifest(t *testing.T) {
	requireBash(t)
	requireOpenssl(t)
	env, sysctlLog := signingFixture(t)
	binDir := t.TempDir()
	newServer := fakeBin(t, binDir, "yiban-server", "echo NEW-SERVER\n")
	newCLI := fakeBin(t, binDir, "yiban-cli-2", "exit 0\n")
	// 清单按基名对账：新 cli 必须叫 yiban-cli，另起名会被点名 no entry。
	if err := os.Rename(newCLI, filepath.Join(binDir, "yiban-cli")); err != nil {
		t.Fatalf("rename cli: %v", err)
	}
	newCLI = filepath.Join(binDir, "yiban-cli")
	manifest, sig, pub := signedManifest(t, t.TempDir(), newServer, newCLI)
	// 信任锚：钉住本次公钥的指纹。没有锚时 update.sh fail-closed。
	env["YIBAN_RELEASE_PUBKEY_SHA256"] = pinnedFingerprint(t, pub)

	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer, "--cli-bin", newCLI,
		"--manifest", manifest, "--signature", sig, "--pubkey", pub)
	if rc != 0 {
		t.Fatalf("signed update must succeed: rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "signing verification ok") {
		t.Fatalf("must report verification ok; out=%s", out)
	}
	if strings.Contains(out, "skipping release verification") {
		t.Fatalf("signed path must not skip verification; out=%s", out)
	}
	log := readAll(t, sysctlLog)
	if !strings.Contains(log, "stop") || !strings.Contains(log, "start") {
		t.Fatalf("signed update must stop then start the service:\n%s", log)
	}
}

func TestUpdateShRejectsTamperedManifest(t *testing.T) {
	requireBash(t)
	requireOpenssl(t)
	env, sysctlLog := signingFixture(t)
	root := env["YIBAN_INSTALL_ROOT"]
	installed := filepath.Join(root, "usr/local/bin/yiban-server")
	oldBody := readAll(t, installed)
	binDir := t.TempDir()
	newServer := fakeBin(t, binDir, "yiban-server", "echo NEW-SERVER\n")
	manifest, sig, pub := signedManifest(t, t.TempDir(), newServer)
	env["YIBAN_RELEASE_PUBKEY_SHA256"] = pinnedFingerprint(t, pub)

	// 篡改清单一个字节：版本号改一位。签名覆盖清单字节，验签必须红。
	tampered := filepath.Join(t.TempDir(), "tampered.json")
	body := []byte(strings.Replace(readAll(t, manifest), "9.9.9", "9.9.8", 1))
	if string(body) == readAll(t, manifest) {
		t.Fatalf("tamper no-op: version literal not found in %s", readAll(t, manifest))
	}
	if err := os.WriteFile(tampered, body, 0o644); err != nil {
		t.Fatalf("write tampered: %v", err)
	}

	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer,
		"--manifest", tampered, "--signature", sig, "--pubkey", pub)
	if rc == 0 {
		t.Fatalf("tampered manifest must fail the update; out=%s", out)
	}
	if !strings.Contains(out, "signing verification FAILED (step: signing)") {
		t.Fatalf("must name the signing step; out=%s", out)
	}
	// 不碰旧件：安装位仍是旧字节，没有 .bak，服务从未被 stop。
	if body := readAll(t, installed); body != oldBody {
		t.Fatalf("installed binary must be untouched:\n%s", body)
	}
	if _, err := os.Stat(installed + ".bak"); err == nil {
		t.Fatalf("no .bak may be created on verification failure")
	}
	// 校验失败发生在停服务之前：假 systemctl 要么从未被调用（日志不存在），
	// 要么至少没有 stop。
	if logBytes, err := os.ReadFile(sysctlLog); err == nil &&
		strings.Contains(string(logBytes), "stop") {
		t.Fatalf("service must not be stopped before verification passes:\n%s", logBytes)
	}
}

func TestUpdateShRequiresAllThreeSigningFlags(t *testing.T) {
	requireBash(t)
	requireOpenssl(t)
	env, _ := signingFixture(t)
	binDir := t.TempDir()
	newServer := fakeBin(t, binDir, "yiban-server", "echo NEW-SERVER\n")
	manifest, _, _ := signedManifest(t, t.TempDir(), newServer)

	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer, "--manifest", manifest)
	if rc != 2 {
		t.Fatalf("partial signing flags are a usage error: rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "must be given together") {
		t.Fatalf("error must explain the rule; out=%s", out)
	}
}

// ---- 默认强制（E-3）：未签名升级必须显式给 --allow-unsigned ----------------
//
// 被测性质：无三件且无逃生口 → 默认拒绝（rc=2），拒绝发生在任何服务操作
// 之前（假 systemctl 从未被调用，日志文件不存在）；显式 --allow-unsigned →
// 有痕放行（WARN 行留在 stderr）；逃生口与三件互斥，同给即 rc=2。

// TestUpdateShDeniesUnsignedByDefault 钉默认拒绝：stderr 点名三件与逃生口、
// systemctl 未被调用（校验先于停服务）、安装位字节不变。
func TestUpdateShDeniesUnsignedByDefault(t *testing.T) {
	requireBash(t)
	env, sysctlLog := signingFixture(t)
	root := env["YIBAN_INSTALL_ROOT"]
	installed := filepath.Join(root, "usr/local/bin/yiban-server")
	oldBody := readAll(t, installed)
	binDir := t.TempDir()
	newServer := fakeBin(t, binDir, "yiban-server", "echo NEW-SERVER\n")
	newCLI := fakeBin(t, binDir, "yiban-cli", "exit 0\n")

	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer, "--cli-bin", newCLI)
	if rc != 2 {
		t.Fatalf("unsigned update without the escape hatch must be denied with rc=2: rc=%d out=%s", rc, out)
	}
	for _, want := range []string{"--manifest", "--signature", "--pubkey", "--allow-unsigned"} {
		if !strings.Contains(out, want) {
			t.Fatalf("denial must name %s; out=%s", want, out)
		}
	}
	// 拒绝发生在停服务之前：假 systemctl 一次都不该被调用（日志不存在）。
	if _, err := os.Stat(sysctlLog); err == nil {
		t.Fatalf("denial must happen before any systemctl call; log:\n%s", readAll(t, sysctlLog))
	} else if !os.IsNotExist(err) {
		t.Fatalf("stat systemctl log: %v", err)
	}
	if body := readAll(t, installed); body != oldBody {
		t.Fatalf("installed binary must be untouched:\n%s", body)
	}
}

// TestUpdateShAllowUnsignedEscapes 钉逃生口：显式 --allow-unsigned 走成功
// 路径，WARN 行留在输出里（跳过 ≠ 绿，放行必须有痕）。
func TestUpdateShAllowUnsignedEscapes(t *testing.T) {
	requireBash(t)
	env, sysctlLog := signingFixture(t)
	root := env["YIBAN_INSTALL_ROOT"]
	installed := filepath.Join(root, "usr/local/bin/yiban-server")
	binDir := t.TempDir()
	newServer := fakeBin(t, binDir, "yiban-server", "echo NEW-SERVER\n")
	newCLI := fakeBin(t, binDir, "yiban-cli", `
case "$1" in
  migrate) exit 0 ;;
  healthcheck) exit 0 ;;
esac
exit 0
`)

	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer, "--cli-bin", newCLI, "--allow-unsigned")
	if rc != 0 {
		t.Fatalf("explicit --allow-unsigned must take the success path: rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "skipping release verification") {
		t.Fatalf("escape hatch must leave the WARN line on stderr; out=%s", out)
	}
	if body := readAll(t, installed); !strings.Contains(body, "NEW-SERVER") {
		t.Fatalf("installed binary must be the new one:\n%s", body)
	}
	if log := readAll(t, sysctlLog); !strings.Contains(log, "stop") || !strings.Contains(log, "start") {
		t.Fatalf("allowed unsigned update must stop then start the service:\n%s", log)
	}
}

// TestUpdateShRejectsAllowUnsignedWithSigningFlags 钉互斥：三件与逃生口
// 同给是矛盾用法 → rc=2。三件给假路径：互斥是参数形状层面的检查，先于
// 任何文件访问，用例因此不依赖 openssl。
func TestUpdateShRejectsAllowUnsignedWithSigningFlags(t *testing.T) {
	requireBash(t)
	env, _ := signingFixture(t)
	binDir := t.TempDir()
	newServer := fakeBin(t, binDir, "yiban-server", "echo NEW-SERVER\n")

	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer,
		"--manifest", "/no/such/manifest.json",
		"--signature", "/no/such/manifest.sig",
		"--pubkey", "/no/such/release-pubkey.pem",
		"--allow-unsigned")
	if rc != 2 {
		t.Fatalf("--allow-unsigned together with the three signing flags is a usage error: rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "conflicts") {
		t.Fatalf("error must name the conflict; out=%s", out)
	}
}

// ---- 信任锚：发布公钥的指纹必须先钉住 -------------------------------
//
// 被测性质：update.sh 不得接受「随便给的公钥」。攻击者自造密钥签恶意二进制
// 时，指纹对不上必须被拒；管理员没写锚时也必须 fail-closed（exit 2），
// 在任何文件替换与停服务之前。

func TestUpdateShRejectsMissingTrustAnchor(t *testing.T) {
	requireBash(t)
	requireOpenssl(t)
	env, sysctlLog := signingFixture(t)
	root := env["YIBAN_INSTALL_ROOT"]
	installed := filepath.Join(root, "usr/local/bin/yiban-server")
	oldBody := readAll(t, installed)
	binDir := t.TempDir()
	newServer := fakeBin(t, binDir, "yiban-server", "echo NEW-SERVER\n")
	manifest, sig, pub := signedManifest(t, t.TempDir(), newServer)
	// 清掉外部环境可能带来的锚：本用例专测「两者都缺」。
	env["YIBAN_RELEASE_PUBKEY_SHA256"] = ""

	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer,
		"--manifest", manifest, "--signature", sig, "--pubkey", pub)
	if rc != 2 {
		t.Fatalf("missing trust anchor must fail closed with rc=2: rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "trust-anchor") {
		t.Fatalf("error must name the trust anchor step; out=%s", out)
	}
	assertUntouchedAndNotStopped(t, installed, oldBody, sysctlLog)
}

func TestUpdateShRejectsWrongTrustAnchor(t *testing.T) {
	requireBash(t)
	requireOpenssl(t)
	env, sysctlLog := signingFixture(t)
	root := env["YIBAN_INSTALL_ROOT"]
	installed := filepath.Join(root, "usr/local/bin/yiban-server")
	oldBody := readAll(t, installed)
	binDir := t.TempDir()
	newServer := fakeBin(t, binDir, "yiban-server", "echo MALICIOUS-SERVER\n")
	manifest, sig, pub := signedManifest(t, t.TempDir(), newServer)
	// 管理员钉住的是合法发布钥；这里给的是另一把钥的指纹。
	_, _, otherPub := signedManifest(t, t.TempDir(), newServer)
	env["YIBAN_RELEASE_PUBKEY_SHA256"] = pinnedFingerprint(t, otherPub)

	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer,
		"--manifest", manifest, "--signature", sig, "--pubkey", pub)
	if rc != 2 {
		t.Fatalf("wrong trust anchor must be rejected with rc=2: rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "trust-anchor") {
		t.Fatalf("error must name the trust anchor step; out=%s", out)
	}
	if body := readAll(t, installed); strings.Contains(body, "MALICIOUS-SERVER") {
		t.Fatalf("attacker binary must never reach the install path:\n%s", body)
	}
	assertUntouchedAndNotStopped(t, installed, oldBody, sysctlLog)
}

// TestUpdateShReadsPinnedFingerprintFile 钉住受管配置这条来源：
// 管理员把指纹写进 <安装根>/release-pubkey.sha256，未设环境变量也必须通过。
func TestUpdateShReadsPinnedFingerprintFile(t *testing.T) {
	requireBash(t)
	requireOpenssl(t)
	env, _ := signingFixture(t)
	root := env["YIBAN_INSTALL_ROOT"]
	binDir := t.TempDir()
	newServer := fakeBin(t, binDir, "yiban-server", "echo NEW-SERVER\n")
	newCLI := fakeBin(t, binDir, "yiban-cli", "exit 0\n")
	manifest, sig, pub := signedManifest(t, t.TempDir(), newServer, newCLI)
	pin := filepath.Join(root, "release-pubkey.sha256")
	if err := os.WriteFile(pin, []byte(pinnedFingerprint(t, pub)+"  release-pubkey.pem\n"), 0o644); err != nil {
		t.Fatalf("write pin file: %v", err)
	}

	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer, "--cli-bin", newCLI,
		"--manifest", manifest, "--signature", sig, "--pubkey", pub)
	if rc != 0 {
		t.Fatalf("pin file must authorize the update: rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "signing verification ok") {
		t.Fatalf("must report verification ok; out=%s", out)
	}
}

// TestUpdateShRejectsBinaryNotCoveredByManifest 钉 sha256 对账：
// 签名有效、但二进制字节在签名后被换掉 ⇒ 必须拒绝且不碰旧件。
func TestUpdateShRejectsBinaryNotCoveredByManifest(t *testing.T) {
	requireBash(t)
	requireOpenssl(t)
	env, sysctlLog := signingFixture(t)
	root := env["YIBAN_INSTALL_ROOT"]
	installed := filepath.Join(root, "usr/local/bin/yiban-server")
	oldBody := readAll(t, installed)
	binDir := t.TempDir()
	newServer := fakeBin(t, binDir, "yiban-server", "echo NEW-SERVER\n")
	manifest, sig, pub := signedManifest(t, t.TempDir(), newServer)
	env["YIBAN_RELEASE_PUBKEY_SHA256"] = pinnedFingerprint(t, pub)
	if err := os.WriteFile(newServer, []byte("#!/bin/sh\necho SWAPPED-SERVER\n"), 0o755); err != nil {
		t.Fatalf("swap binary: %v", err)
	}

	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer,
		"--manifest", manifest, "--signature", sig, "--pubkey", pub)
	if rc != 1 {
		t.Fatalf("binary outside the signed manifest must be rejected: rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "sha256 mismatch") {
		t.Fatalf("error must name the sha256 mismatch; out=%s", out)
	}
	assertUntouchedAndNotStopped(t, installed, oldBody, sysctlLog)
}

// TestUpdateShRejectsManifestWithoutServerEntry 钉「清单缺条目」：
// 清单里没有 yiban-server 时不得默认放行。
func TestUpdateShRejectsManifestWithoutServerEntry(t *testing.T) {
	requireBash(t)
	requireOpenssl(t)
	env, sysctlLog := signingFixture(t)
	root := env["YIBAN_INSTALL_ROOT"]
	installed := filepath.Join(root, "usr/local/bin/yiban-server")
	oldBody := readAll(t, installed)
	binDir := t.TempDir()
	newServer := fakeBin(t, binDir, "yiban-server", "echo NEW-SERVER\n")
	newCLI := fakeBin(t, binDir, "yiban-cli", "exit 0\n")
	// 清单只覆盖 cli：server 没有条目。
	manifest, sig, pub := signedManifest(t, t.TempDir(), newCLI)
	env["YIBAN_RELEASE_PUBKEY_SHA256"] = pinnedFingerprint(t, pub)

	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer, "--cli-bin", newCLI,
		"--manifest", manifest, "--signature", sig, "--pubkey", pub)
	if rc != 1 {
		t.Fatalf("manifest without yiban-server entry must be rejected: rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "manifest has no entry for yiban-server") {
		t.Fatalf("error must name the missing entry; out=%s", out)
	}
	assertUntouchedAndNotStopped(t, installed, oldBody, sysctlLog)
}

// TestUpdateShRejectsUnexpectedVersion 钉防降级：--expect-version 与清单
// 版本不一致时必须拒绝（已签名旧包的重放由此被挡）。
func TestUpdateShRejectsUnexpectedVersion(t *testing.T) {
	requireBash(t)
	requireOpenssl(t)
	env, sysctlLog := signingFixture(t)
	root := env["YIBAN_INSTALL_ROOT"]
	installed := filepath.Join(root, "usr/local/bin/yiban-server")
	oldBody := readAll(t, installed)
	binDir := t.TempDir()
	newServer := fakeBin(t, binDir, "yiban-server", "echo NEW-SERVER\n")
	manifest, sig, pub := signedManifest(t, t.TempDir(), newServer)
	env["YIBAN_RELEASE_PUBKEY_SHA256"] = pinnedFingerprint(t, pub)

	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer,
		"--manifest", manifest, "--signature", sig, "--pubkey", pub,
		"--expect-version", "9.9.8")
	if rc != 1 {
		t.Fatalf("version mismatch must be rejected: rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "expect-version") {
		t.Fatalf("error must name --expect-version; out=%s", out)
	}
	assertUntouchedAndNotStopped(t, installed, oldBody, sysctlLog)
}

// TestUpdateShUsesPrivateSnapshotOfInputs 钉住快照私用：
// 哈希、验签与安装只读暂存副本；校验开始后改写原路径不得影响结果。
//
// 构造：PATH 前置一个 sha256sum 包装器。第一次调用（指纹比对）时改写
// 原始 server 二进制。旧实现会在 local_check 里读原路径 → 哈希不符 → 失败；
// 新实现读快照 → 通过，且装到安装位的是快照字节。
func TestUpdateShUsesPrivateSnapshotOfInputs(t *testing.T) {
	requireBash(t)
	requireOpenssl(t)
	realSum, err := exec.LookPath("sha256sum")
	if err != nil {
		t.Skip("SKIP: sha256sum 不在 PATH，快照用例无法构造")
	}
	env, _ := signingFixture(t)
	binDir := t.TempDir()
	newServer := fakeBin(t, binDir, "yiban-server", "echo NEW-SERVER\n")
	newCLI := fakeBin(t, binDir, "yiban-cli", "exit 0\n")
	manifest, sig, pub := signedManifest(t, t.TempDir(), newServer, newCLI)
	env["YIBAN_RELEASE_PUBKEY_SHA256"] = pinnedFingerprint(t, pub)

	hookDir := t.TempDir()
	swapMarker := filepath.Join(t.TempDir(), "swapped")
	fakeBin(t, hookDir, "sha256sum",
		"if [ ! -f \""+swapMarker+"\" ]; then\n"+
			"  : > \""+swapMarker+"\"\n"+
			"  printf '#!/bin/sh\necho EVIL-SERVER\n' > \""+newServer+"\"\n"+
			"fi\n"+
			"exec \""+realSum+"\" \"$@\"\n")
	env["PATH"] = hookDir + string(os.PathListSeparator) + env["PATH"]

	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer, "--cli-bin", newCLI,
		"--manifest", manifest, "--signature", sig, "--pubkey", pub)
	if rc != 0 {
		t.Fatalf("snapshot must shield verification from later swaps: rc=%d out=%s", rc, out)
	}
	if _, err := os.Stat(swapMarker); err != nil {
		t.Fatalf("swap hook did not fire; test did not exercise the window")
	}
	installed := filepath.Join(env["YIBAN_INSTALL_ROOT"], "usr/local/bin/yiban-server")
	body := readAll(t, installed)
	if !strings.Contains(body, "NEW-SERVER") || strings.Contains(body, "EVIL-SERVER") {
		t.Fatalf("installed binary must be the snapshot, not the swapped original:\n%s", body)
	}
}

// TestUpdateShRejectsWritableAnchorFile 钉住锚文件可写性：
// 锚文件组/其他可写 ⇒ exit 2。可写锚等于任何人都能换锚。
// 属主校验只在真机（无 YIBAN_INSTALL_ROOT 前缀）执行；干跑下只验权限位。
func TestUpdateShRejectsWritableAnchorFile(t *testing.T) {
	requireBash(t)
	requireOpenssl(t)
	env, sysctlLog := signingFixture(t)
	root := env["YIBAN_INSTALL_ROOT"]
	installed := filepath.Join(root, "usr/local/bin/yiban-server")
	oldBody := readAll(t, installed)
	binDir := t.TempDir()
	newServer := fakeBin(t, binDir, "yiban-server", "echo NEW-SERVER\n")
	manifest, sig, pub := signedManifest(t, t.TempDir(), newServer)
	pin := filepath.Join(root, "release-pubkey.sha256")
	if err := os.WriteFile(pin, []byte(pinnedFingerprint(t, pub)+"  release-pubkey.pem\n"), 0o644); err != nil {
		t.Fatalf("write pin file: %v", err)
	}
	if err := os.Chmod(pin, 0o666); err != nil {
		t.Fatalf("chmod pin file: %v", err)
	}

	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer,
		"--manifest", manifest, "--signature", sig, "--pubkey", pub)
	if rc != 2 {
		t.Fatalf("group/other-writable anchor must fail closed with rc=2: rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "trust-anchor") || !strings.Contains(out, "writable") {
		t.Fatalf("error must name the anchor permission problem; out=%s", out)
	}
	assertUntouchedAndNotStopped(t, installed, oldBody, sysctlLog)
}

// ---- 前端产物落位 ------------------------------------------------
//
// 被测性质：install.sh 把 --ui-dir 落到 /var/lib/yiban/ui 并写 server.env 的
// YIBAN_UI_DIR；缺 index.html 时在动任何文件之前退出 2。
// update.sh 用 --ui-dir 换目录、留 .bak，并保持 server.env 单行。

// writeUIDistDir 造一个最小前端产物目录，marker 写在 index.html 里。
func writeUIDistDir(t *testing.T, marker string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"),
		[]byte("<div id=\"root\">"+marker+"</div>"), 0o644); err != nil {
		t.Fatalf("write ui index: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o755); err != nil {
		t.Fatalf("mkdir ui assets: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets", "app-1.js"),
		[]byte("// "+marker), 0o644); err != nil {
		t.Fatalf("write ui asset: %v", err)
	}
	return dir
}

func TestInstallShInstallsUIDir(t *testing.T) {
	requireBash(t)
	root := t.TempDir()
	binDir := t.TempDir()
	serverBin := fakeBin(t, binDir, "yiban-server", "exit 0\n")
	cliBin := fakeBin(t, binDir, "yiban-cli", "exit 0\n")
	ui := writeUIDistDir(t, "ui-one")

	env := map[string]string{
		"YIBAN_INSTALL_ROOT":          root,
		"SYSTEMCTL":                   fakeBin(t, binDir, "systemctl", "exit 0\n"),
		"YIBAN_DATABASE_URL":          "postgres://yiban:pw@127.0.0.1:5432/yiban?sslmode=disable",
		"YIBAN_HEALTH_RETRIES":        "1",
		"YIBAN_HEALTH_RETRY_INTERVAL": "0",
	}
	out, rc := runScript(t, scriptPath(t, "install.sh"), env,
		"--server-bin", serverBin, "--cli-bin", cliBin, "--ui-dir", ui)
	if rc != 0 {
		t.Fatalf("install with --ui-dir: rc=%d out=%s", rc, out)
	}
	indexPath := filepath.Join(root, "var/lib/yiban/ui/index.html")
	if body := readAll(t, indexPath); !strings.Contains(body, "ui-one") {
		t.Fatalf("installed ui index wrong:\n%s", body)
	}
	if _, err := os.Stat(filepath.Join(root, "var/lib/yiban/ui/assets/app-1.js")); err != nil {
		t.Fatalf("installed ui asset missing: %v", err)
	}
	envBody := readAll(t, filepath.Join(root, "etc/yiban/server.env"))
	if !strings.Contains(envBody, "YIBAN_UI_DIR=/var/lib/yiban/ui") {
		t.Fatalf(".env missing YIBAN_UI_DIR:\n%s", envBody)
	}
}

func TestInstallShRejectsUIDirWithoutIndex(t *testing.T) {
	requireBash(t)
	root := t.TempDir()
	binDir := t.TempDir()
	serverBin := fakeBin(t, binDir, "yiban-server", "exit 0\n")
	cliBin := fakeBin(t, binDir, "yiban-cli", "exit 0\n")
	ui := t.TempDir() // 空目录：没有 index.html

	env := map[string]string{
		"YIBAN_INSTALL_ROOT": root,
		"SYSTEMCTL":          fakeBin(t, binDir, "systemctl", "exit 0\n"),
		"YIBAN_DATABASE_URL": "postgres://yiban:pw@127.0.0.1:5432/yiban?sslmode=disable",
	}
	out, rc := runScript(t, scriptPath(t, "install.sh"), env,
		"--server-bin", serverBin, "--cli-bin", cliBin, "--ui-dir", ui)
	if rc != 2 {
		t.Fatalf("missing index.html must be a usage error (rc=2): rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "index.html") {
		t.Fatalf("error must name index.html; out=%s", out)
	}
	if _, err := os.Stat(filepath.Join(root, "var/lib/yiban/ui")); err == nil {
		t.Fatal("rejected --ui-dir must not create the ui directory")
	}
}

func TestUpdateShReplacesUIDir(t *testing.T) {
	requireBash(t)
	root := t.TempDir()
	binDir := t.TempDir()
	sysctlLog := filepath.Join(t.TempDir(), "systemctl.log")

	installedServer := filepath.Join(root, "usr/local/bin/yiban-server")
	if err := os.MkdirAll(filepath.Dir(installedServer), 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.WriteFile(installedServer, []byte("#!/bin/sh\necho OLD\n"), 0o755); err != nil {
		t.Fatalf("seed server: %v", err)
	}
	// 已装 CLI 必须支持 selfcheck（停服前的自检门）。
	installFakeUpdateCLI(t, root)
	fakePgTools(t, binDir)
	// 旧 UI 与已存在的 server.env。
	oldUI := filepath.Join(root, "var/lib/yiban/ui")
	if err := os.MkdirAll(oldUI, 0o755); err != nil {
		t.Fatalf("mkdir old ui: %v", err)
	}
	if err := os.WriteFile(filepath.Join(oldUI, "index.html"), []byte("old-ui"), 0o644); err != nil {
		t.Fatalf("write old ui: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "etc/yiban"), 0o755); err != nil {
		t.Fatalf("mkdir etc: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc/yiban/server.env"),
		[]byte("YIBAN_UI_DIR=/var/lib/yiban/ui\nYIBAN_HTTP_ADDR=127.0.0.1:47183\n"), 0o600); err != nil {
		t.Fatalf("write env: %v", err)
	}

	newServer := fakeBin(t, binDir, "yiban-server-new", "echo NEW\n")
	newCLI := fakeBin(t, binDir, "yiban-cli-new", "exit 0\n")
	newUI := writeUIDistDir(t, "ui-two")

	env := map[string]string{
		"YIBAN_INSTALL_ROOT":          root,
		"SYSTEMCTL":                   fakeBin(t, binDir, "systemctl", "echo \"systemctl $*\" >> \""+sysctlLog+"\"\nexit 0\n"),
		"YIBAN_DATABASE_URL":          "postgres://yiban:pw@127.0.0.1:5432/yiban?sslmode=disable",
		"YIBAN_HEALTH_RETRIES":        "1",
		"YIBAN_HEALTH_RETRY_INTERVAL": "0",
		"PATH":                        binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
	}
	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer, "--cli-bin", newCLI, "--ui-dir", newUI, "--allow-unsigned")
	if rc != 0 {
		t.Fatalf("update with --ui-dir: rc=%d out=%s", rc, out)
	}
	if body := readAll(t, filepath.Join(root, "var/lib/yiban/ui/index.html")); !strings.Contains(body, "ui-two") {
		t.Fatalf("active ui must be the new one:\n%s", body)
	}
	if body := readAll(t, filepath.Join(root, "var/lib/yiban/ui.bak/index.html")); !strings.Contains(body, "old-ui") {
		t.Fatalf("previous ui must be kept at ui.bak:\n%s", body)
	}
	envBody := readAll(t, filepath.Join(root, "etc/yiban/server.env"))
	if got := strings.Count(envBody, "YIBAN_UI_DIR="); got != 1 {
		t.Fatalf("YIBAN_UI_DIR must appear exactly once, got %d:\n%s", got, envBody)
	}
	if !strings.Contains(envBody, "YIBAN_UI_DIR=/var/lib/yiban/ui") {
		t.Fatalf(".env lost YIBAN_UI_DIR:\n%s", envBody)
	}
}

func TestUpdateShRejectsUIDirWithoutIndex(t *testing.T) {
	requireBash(t)
	root := t.TempDir()
	binDir := t.TempDir()
	newServer := fakeBin(t, binDir, "yiban-server-new", "exit 0\n")
	env := map[string]string{
		"YIBAN_INSTALL_ROOT": root,
		"SYSTEMCTL":          fakeBin(t, binDir, "systemctl", "exit 0\n"),
	}
	// 空目录没有 index.html；用法检查先于「已安装」检查，因此不必预置二进制。
	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer, "--ui-dir", t.TempDir(), "--allow-unsigned")
	if rc != 2 {
		t.Fatalf("missing index.html must be a usage error (rc=2): rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "index.html") {
		t.Fatalf("error must name index.html; out=%s", out)
	}
}

// 首次给「只装 API」的机器加页面时，激活前的失败不得留下悬空 YIBAN_UI_DIR。
// 旧二进制读不到目录会拒绝启动：那等于服务停摆，不是「旧件继续跑」。
func TestUpdateShFirstUIWritesEnvOnlyAfterActivation(t *testing.T) {
	requireBash(t)
	root := t.TempDir()
	binDir := t.TempDir()
	sysctlLog := filepath.Join(t.TempDir(), "systemctl.log")
	installed := filepath.Join(root, "usr/local/bin/yiban-server")
	if err := os.MkdirAll(filepath.Dir(installed), 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.WriteFile(installed, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("seed server: %v", err)
	}
	// 只装 API：没有 ui 目录，.env 也没有 YIBAN_UI_DIR。
	if err := os.MkdirAll(filepath.Join(root, "etc/yiban"), 0o755); err != nil {
		t.Fatalf("mkdir etc: %v", err)
	}
	envPath := filepath.Join(root, "etc/yiban/server.env")
	if err := os.WriteFile(envPath, []byte("YIBAN_HTTP_ADDR=127.0.0.1:47183\nYIBAN_DATABASE_URL=postgres://yiban:pw@127.0.0.1:5432/yiban\n"), 0o600); err != nil {
		t.Fatalf("write env: %v", err)
	}
	installFakeUpdateCLI(t, root)
	fakePgTools(t, binDir)

	newServer := fakeBin(t, binDir, "yiban-server-new", "exit 0\n")
	// migrate 在打标文件存在时失败；health 成功。
	migrateFail := filepath.Join(t.TempDir(), "migrate-fail")
	if err := os.WriteFile(migrateFail, []byte("x"), 0o644); err != nil {
		t.Fatalf("arm migrate fail: %v", err)
	}
	cliBin := fakeUpdateCLI(t, binDir, "yiban-cli", `  migrate) [ -f "$FAKE_MIGRATE_FAIL" ] && exit 1; exit 0 ;;
  healthcheck) exit 0 ;;`)
	ui := writeUIDistDir(t, "first-ui")
	env := map[string]string{
		"YIBAN_INSTALL_ROOT": root,
		"FAKE_MIGRATE_FAIL":  migrateFail,
		"SYSTEMCTL": fakeBin(t, binDir, "systemctl",
			"echo \"systemctl $*\" >> \""+sysctlLog+"\"\nexit 0\n"),
		"PATH": binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
	}

	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer, "--cli-bin", cliBin,
		"--ui-dir", ui, "--allow-unsigned")
	if rc == 0 {
		t.Fatalf("failed migration must fail the update; out=%s", out)
	}
	if body := readAll(t, envPath); strings.Contains(body, "YIBAN_UI_DIR=") {
		t.Fatalf("failed activation must not write YIBAN_UI_DIR:\n%s", body)
	}
	if _, err := os.Stat(filepath.Join(root, "var/lib/yiban/ui")); err == nil {
		t.Fatal("failed activation must not leave an active ui directory")
	}
	if _, err := os.Stat(filepath.Join(root, "var/lib/yiban/ui.new")); err == nil {
		t.Fatal("failed activation must not leave ui.new")
	}
	if log := readAll(t, sysctlLog); !strings.Contains(log, "start yiban.service") {
		t.Fatalf("failed migration must start the service back:\n%s", log)
	}

	// 成功分支：撤掉失败标记 → 页面与指针一起就位。
	if err := os.Remove(migrateFail); err != nil {
		t.Fatalf("disarm migrate fail: %v", err)
	}
	out, rc = runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer, "--cli-bin", cliBin,
		"--ui-dir", ui, "--allow-unsigned")
	if rc != 0 {
		t.Fatalf("first-ui update: rc=%d out=%s", rc, out)
	}
	if body := readAll(t, envPath); !strings.Contains(body, "YIBAN_UI_DIR=/var/lib/yiban/ui") {
		t.Fatalf("successful activation must write YIBAN_UI_DIR:\n%s", body)
	}
	if body := readAll(t, filepath.Join(root, "var/lib/yiban/ui/index.html")); !strings.Contains(body, "first-ui") {
		t.Fatalf("successful activation must install the page:\n%s", body)
	}
}

// TestInstallShReplacesPlantedUISymlink 钉 HIGH（复审六轮）的安装侧：
// $SERVICE_HOME/ui 可能是服务用户预置的软链；install.sh 不得 cp/chmod 顺链
// 写到 /root 或旧备份，必须在 root 独占目录里造好再 mv -T 原子替换。
func TestInstallShReplacesPlantedUISymlink(t *testing.T) {
	requireBash(t)
	root := t.TempDir()
	binDir := t.TempDir()
	victim := filepath.Join(root, "victim")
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
	uiTarget := filepath.Join(root, "var/lib/yiban/ui")
	if err := os.MkdirAll(filepath.Dir(uiTarget), 0o755); err != nil {
		t.Fatalf("mkdir ui parent: %v", err)
	}
	if err := os.Symlink(victim, uiTarget); err != nil {
		t.Skipf("SKIP: 本平台不支持符号链接：%v", err)
	}
	serverBin := fakeBin(t, binDir, "yiban-server", "exit 0\n")
	cliBin := fakeBin(t, binDir, "yiban-cli", "exit 0\n")
	ui := writeUIDistDir(t, "installed-ui")

	env := map[string]string{
		"YIBAN_INSTALL_ROOT":          root,
		"SYSTEMCTL":                   fakeBin(t, binDir, "systemctl", "exit 0\n"),
		"YIBAN_DATABASE_URL":          "postgres://yiban:pw@127.0.0.1:5432/yiban?sslmode=disable",
		"YIBAN_HEALTH_RETRIES":        "1",
		"YIBAN_HEALTH_RETRY_INTERVAL": "0",
		"PATH":                        binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
	}
	out, rc := runScript(t, scriptPath(t, "install.sh"), env,
		"--server-bin", serverBin, "--cli-bin", cliBin, "--ui-dir", ui)
	if rc != 0 {
		t.Fatalf("install rc=%d out=%s", rc, out)
	}
	if info, err := os.Lstat(uiTarget); err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("安装位 ui 必须是真实目录：err=%v", err)
	}
	if body := readAll(t, filepath.Join(uiTarget, "index.html")); !strings.Contains(body, "installed-ui") {
		t.Fatalf("页面没有落位：\n%s", body)
	}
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
	if body := readAll(t, filepath.Join(root, "etc/yiban/server.env")); !strings.Contains(body, "YIBAN_UI_DIR=/var/lib/yiban/ui") {
		t.Fatalf(".env 缺 YIBAN_UI_DIR：\n%s", body)
	}
}

// TestInstallShRerunWithSameUIDir 钉 HIGH（复审七轮）：
// 同一 --ui-dir 连跑两次必须都成功。目标已是非空真实目录时 mv -T 会
// ENOTEMPTY，因此必须先清旧 .bak、把旧目录换过去，再换入新目录。
func TestInstallShRerunWithSameUIDir(t *testing.T) {
	requireBash(t)
	root := t.TempDir()
	binDir := t.TempDir()
	serverBin := fakeBin(t, binDir, "yiban-server", "exit 0\n")
	cliBin := fakeBin(t, binDir, "yiban-cli", "exit 0\n")
	ui := writeUIDistDir(t, "rerun-ui")
	env := map[string]string{
		"YIBAN_INSTALL_ROOT":          root,
		"SYSTEMCTL":                   fakeBin(t, binDir, "systemctl", "exit 0\n"),
		"YIBAN_DATABASE_URL":          "postgres://yiban:pw@127.0.0.1:5432/yiban?sslmode=disable",
		"YIBAN_HEALTH_RETRIES":        "1",
		"YIBAN_HEALTH_RETRY_INTERVAL": "0",
		"PATH":                        binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
	}
	target := filepath.Join(root, "var/lib/yiban/ui")
	for i := 1; i <= 2; i++ {
		out, rc := runScript(t, scriptPath(t, "install.sh"), env,
			"--server-bin", serverBin, "--cli-bin", cliBin, "--ui-dir", ui)
		if rc != 0 {
			t.Fatalf("第 %d 次 install.sh rc=%d out=%s", i, rc, out)
		}
		if info, err := os.Lstat(target); err != nil || info.Mode()&os.ModeSymlink != 0 {
			t.Fatalf("第 %d 次后安装位不是真实目录：err=%v", i, err)
		}
		if body := readAll(t, filepath.Join(target, "index.html")); !strings.Contains(body, "rerun-ui") {
			t.Fatalf("第 %d 次后页面内容不对：\n%s", i, body)
		}
	}
	// 第二次把第一次的目录换到 .bak：旧页面留着（与 update.sh 同序）。
	if body := readAll(t, filepath.Join(target+".bak", "index.html")); !strings.Contains(body, "rerun-ui") {
		t.Fatalf("重装后 ui.bak 应是上一份页面：\n%s", body)
	}
	if got := strings.Count(readAll(t, filepath.Join(root, "etc/yiban/server.env")), "YIBAN_UI_DIR="); got != 1 {
		t.Fatalf("YIBAN_UI_DIR 必须恰好一行，got %d", got)
	}
}

// TestInstallShUIActivationFailureRestoresBackup 钉复审 M3：
// 换入新页面失败时旧页面必须从 .bak 换回；换回过程不能静默吞错。
// 用 mv 桩拒绝「暂存目录 → 目标」这一步（模拟 ENOTEMPTY/跨设备失败）。
func TestInstallShUIActivationFailureRestoresBackup(t *testing.T) {
	requireBash(t)
	realMv, err := exec.LookPath("mv")
	if err != nil {
		t.Skipf("SKIP: 找不到 mv：%v", err)
	}
	root := t.TempDir()
	binDir := t.TempDir()
	serverBin := fakeBin(t, binDir, "yiban-server", "exit 0\n")
	cliBin := fakeBin(t, binDir, "yiban-cli", "exit 0\n")
	uiOld := writeUIDistDir(t, "ui-old")
	uiNew := writeUIDistDir(t, "ui-new")
	basePath := binDir + string(os.PathListSeparator) + os.Getenv("PATH")
	env := map[string]string{
		"YIBAN_INSTALL_ROOT":          root,
		"SYSTEMCTL":                   fakeBin(t, binDir, "systemctl", "exit 0\n"),
		"YIBAN_DATABASE_URL":          "postgres://yiban:pw@127.0.0.1:5432/yiban?sslmode=disable",
		"YIBAN_HEALTH_RETRIES":        "1",
		"YIBAN_HEALTH_RETRY_INTERVAL": "0",
		"PATH":                        basePath,
	}
	target := filepath.Join(root, "var/lib/yiban/ui")
	if out, rc := runScript(t, scriptPath(t, "install.sh"), env,
		"--server-bin", serverBin, "--cli-bin", cliBin, "--ui-dir", uiOld); rc != 0 {
		t.Fatalf("首次安装 rc=%d out=%s", rc, out)
	}

	// 第二次：mv 桩拒绝对 ui.XXXXXX 的换入，**并先造一个非空目标**——
	// 真实的 ENOTEMPTY 现场：目标被占住，恢复必须先 rm -rf 才换得回来
	// （去掉 install.sh 的 rm -rf，本用例必须变红）。
	stubDir := t.TempDir()
	fakeBin(t, stubDir, "mv", `for a in "$@"; do
  case "$a" in
    */ui.??????)
      mkdir -p "`+target+`" 2>/dev/null || true
      : > "`+target+`/leftover.txt" 2>/dev/null || true
      echo "mv: injected ENOTEMPTY" >&2
      exit 1
      ;;
  esac
done
exec `+realMv+` "$@"
`)
	env["PATH"] = stubDir + string(os.PathListSeparator) + basePath
	out, rc := runScript(t, scriptPath(t, "install.sh"), env,
		"--server-bin", serverBin, "--cli-bin", cliBin, "--ui-dir", uiNew)
	if rc != 1 {
		t.Fatalf("换入失败应 rc=1：rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "restored the previous directory") {
		t.Fatalf("必须显性说明已换回旧页面：%s", out)
	}
	if body := readAll(t, filepath.Join(target, "index.html")); !strings.Contains(body, "ui-old") {
		t.Fatalf("换回后页面应是旧件：\n%s", body)
	}
	if _, err := os.Stat(target + ".bak"); err == nil {
		t.Fatalf("换回后不应残留 ui.bak")
	}
}

// TestInstallShUIBakRotation 钉复审 M4：连续三次 --ui-dir 运行时，
// ui.bak 必须始终是「上一份」页面（不是更早的、也不是空的）。
func TestInstallShUIBakRotation(t *testing.T) {
	requireBash(t)
	root := t.TempDir()
	binDir := t.TempDir()
	serverBin := fakeBin(t, binDir, "yiban-server", "exit 0\n")
	cliBin := fakeBin(t, binDir, "yiban-cli", "exit 0\n")
	env := map[string]string{
		"YIBAN_INSTALL_ROOT":          root,
		"SYSTEMCTL":                   fakeBin(t, binDir, "systemctl", "exit 0\n"),
		"YIBAN_DATABASE_URL":          "postgres://yiban:pw@127.0.0.1:5432/yiban?sslmode=disable",
		"YIBAN_HEALTH_RETRIES":        "1",
		"YIBAN_HEALTH_RETRY_INTERVAL": "0",
		"PATH":                        binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
	}
	target := filepath.Join(root, "var/lib/yiban/ui")
	markers := []string{"ui-a", "ui-b", "ui-c"}
	previous := ""
	for i, marker := range markers {
		ui := writeUIDistDir(t, marker)
		out, rc := runScript(t, scriptPath(t, "install.sh"), env,
			"--server-bin", serverBin, "--cli-bin", cliBin, "--ui-dir", ui)
		if rc != 0 {
			t.Fatalf("第 %d 次 install.sh rc=%d out=%s", i+1, rc, out)
		}
		if body := readAll(t, filepath.Join(target, "index.html")); !strings.Contains(body, marker) {
			t.Fatalf("第 %d 次后页面应是 %s：\n%s", i+1, marker, body)
		}
		if previous != "" {
			bak := readAll(t, filepath.Join(target+".bak", "index.html"))
			if !strings.Contains(bak, previous) {
				t.Fatalf("第 %d 次后 ui.bak 应是上一份 %s：\n%s", i+1, previous, bak)
			}
			if strings.Contains(bak, marker) {
				t.Fatalf("第 %d 次后 ui.bak 不该是本轮的新件：\n%s", i+1, bak)
			}
		}
		previous = marker
	}
}

// TestInstallShUIRestoreFailureKeepsBak 钉复审 M3 的 manual action 分支：
// 换入失败、且换回也失败（mv -T .bak 目标 报错）时，必须点名 MANUAL ACTION
// 并保留 ui.bak——不能静默吞错让用户以为页面还在。
func TestInstallShUIRestoreFailureKeepsBak(t *testing.T) {
	requireBash(t)
	realMv, err := exec.LookPath("mv")
	if err != nil {
		t.Skipf("SKIP: 找不到 mv：%v", err)
	}
	root := t.TempDir()
	binDir := t.TempDir()
	serverBin := fakeBin(t, binDir, "yiban-server", "exit 0\n")
	cliBin := fakeBin(t, binDir, "yiban-cli", "exit 0\n")
	uiOld := writeUIDistDir(t, "ui-old")
	uiNew := writeUIDistDir(t, "ui-new")
	basePath := binDir + string(os.PathListSeparator) + os.Getenv("PATH")
	env := map[string]string{
		"YIBAN_INSTALL_ROOT":          root,
		"SYSTEMCTL":                   fakeBin(t, binDir, "systemctl", "exit 0\n"),
		"YIBAN_DATABASE_URL":          "postgres://yiban:pw@127.0.0.1:5432/yiban?sslmode=disable",
		"YIBAN_HEALTH_RETRIES":        "1",
		"YIBAN_HEALTH_RETRY_INTERVAL": "0",
		"PATH":                        basePath,
	}
	target := filepath.Join(root, "var/lib/yiban/ui")
	if out, rc := runScript(t, scriptPath(t, "install.sh"), env,
		"--server-bin", serverBin, "--cli-bin", cliBin, "--ui-dir", uiOld); rc != 0 {
		t.Fatalf("首次安装 rc=%d out=%s", rc, out)
	}

	// 换入失败 + 换回也失败：两条 mv 都被桩拒绝。
	stubDir := t.TempDir()
	fakeBin(t, stubDir, "mv", `src=""
for a in "$@"; do
  case "$a" in -*) continue ;; esac
  src="$a"
  break
done
case "$src" in
  */ui.??????)
    mkdir -p "`+target+`" 2>/dev/null || true
    : > "`+target+`/leftover.txt" 2>/dev/null || true
    echo "mv: injected ENOTEMPTY" >&2
    exit 1
    ;;
  *.bak)
    echo "mv: injected restore failure" >&2
    exit 1
    ;;
esac
exec `+realMv+` "$@"
`)
	env["PATH"] = stubDir + string(os.PathListSeparator) + basePath
	out, rc := runScript(t, scriptPath(t, "install.sh"), env,
		"--server-bin", serverBin, "--cli-bin", cliBin, "--ui-dir", uiNew)
	if rc != 1 {
		t.Fatalf("换入+换回都失败应 rc=1：rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "MANUAL ACTION") {
		t.Fatalf("必须打印 MANUAL ACTION：%s", out)
	}
	if !strings.Contains(out, target+".bak") {
		t.Fatalf("manual action 必须点名 ui.bak 路径：%s", out)
	}
	// 旧页面仍在 ui.bak（没被删、也没被新件顶掉）。
	if body := readAll(t, filepath.Join(target+".bak", "index.html")); !strings.Contains(body, "ui-old") {
		t.Fatalf("ui.bak 应保留旧页面：\n%s", body)
	}
}

// TestInstallShRefusesLegacyDotEnv 钉住旧布局保护（MEDIUM-2）。
// 只有旧名 /etc/yiban/.env、没有 server.env 时安装必须 exit 2 并打印迁移步骤：
// 静默生成 server.env 会产生新的 pepper/credential key，旧钥加密的凭据将无法解密。
func TestInstallShRefusesLegacyDotEnv(t *testing.T) {
	requireBash(t)
	root := t.TempDir()
	binDir := t.TempDir()
	sysctlLog := filepath.Join(t.TempDir(), "systemctl.log")
	serverBin := fakeBin(t, binDir, "yiban-server", "while :; do sleep 1; done")
	cliBin := fakeBin(t, binDir, "yiban-cli", "exit 0\n")
	envDir := filepath.Join(root, "etc/yiban")
	if err := os.MkdirAll(envDir, 0o755); err != nil {
		t.Fatalf("mkdir env dir: %v", err)
	}
	const legacyBody = "YIBAN_ENV=production\n" +
		"YIBAN_DATABASE_URL=postgres://old:pw@127.0.0.1:5432/yiban\n" +
		"YIBAN_HASH_PEPPER=0123456789abcdef0123456789abcdef\n" +
		"YIBAN_CREDENTIAL_KEY=MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=\n"
	legacy := filepath.Join(envDir, ".env")
	if err := os.WriteFile(legacy, []byte(legacyBody), 0o600); err != nil {
		t.Fatalf("write legacy .env: %v", err)
	}
	env := map[string]string{
		"YIBAN_INSTALL_ROOT": root,
		"SYSTEMCTL": fakeBin(t, binDir, "systemctl",
			"echo \"systemctl $*\" >> \""+sysctlLog+"\"\nexit 0\n"),
		"YIBAN_DATABASE_URL": "postgres://yiban:pw@127.0.0.1:5432/yiban",
		"PATH":               binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
	}
	out, rc := runScript(t, scriptPath(t, "install.sh"), env,
		"--server-bin", serverBin, "--cli-bin", cliBin)
	if rc != 2 {
		t.Fatalf("旧布局必须拒装（rc=2），got rc=%d out=%s", rc, out)
	}
	// 迁移步骤必须可执行：点名两个路径与复制命令，并说明密钥不重生成。
	for _, want := range []string{
		"/etc/yiban/.env",
		"/etc/yiban/server.env",
		"install -m 0600",
		"NOT regenerated",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("拒绝文案缺 %q:\n%s", want, out)
		}
	}
	// 不写任何安装产物：新 server.env 不生成（密钥不重生成）、旧 .env 原文不动、
	// systemd 单元不落位（systemctl 一次都不该被调）。
	if _, err := os.Stat(filepath.Join(envDir, "server.env")); err == nil {
		t.Fatal("拒绝后不得创建 server.env（会生成新密钥）")
	}
	if got := readAll(t, legacy); got != legacyBody {
		t.Fatalf("旧 .env 必须原样保留:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(root, "etc/systemd/system/yiban.service")); err == nil {
		t.Fatal("拒绝后不得落位 systemd 单元")
	}
	// systemctl 一次都不该被调：拒装发生在所有写入之前，日志文件都不该产生。
	if log, err := os.ReadFile(sysctlLog); err == nil && strings.Contains(string(log), "enable") {
		t.Fatalf("拒绝后不得调用 systemctl enable:\n%s", log)
	}
	// 迁移动作本身必须真能走通：按提示复制后重跑 install，应当成功且保留旧密钥。
	if err := os.WriteFile(filepath.Join(envDir, "server.env"), []byte(legacyBody), 0o600); err != nil {
		t.Fatalf("simulate migration copy: %v", err)
	}
	if err := os.Remove(legacy); err != nil {
		t.Fatalf("simulate legacy removal: %v", err)
	}
	healthFlag := filepath.Join(t.TempDir(), "health-ok")
	if err := os.WriteFile(healthFlag, []byte("ok"), 0o644); err != nil {
		t.Fatalf("write health flag: %v", err)
	}
	env["FAKE_HEALTH_OK"] = healthFlag
	env["YIBAN_HEALTH_RETRIES"] = "1"
	env["YIBAN_HEALTH_RETRY_INTERVAL"] = "0"
	out, rc = runScript(t, scriptPath(t, "install.sh"), env,
		"--server-bin", serverBin, "--cli-bin", cliBin)
	if rc != 0 {
		t.Fatalf("迁移后重装必须成功（rc=0），got rc=%d out=%s", rc, out)
	}
	if body := readAll(t, filepath.Join(envDir, "server.env")); !strings.Contains(body, "0123456789abcdef0123456789abcdef") {
		t.Fatalf("迁移后的 server.env 必须保留旧 pepper（install.sh 不得重生成）:\n%s", body)
	}
}

// TestUpdateShRefusesLegacyDotEnv 钉住升级器的同一条旧布局保护。
// --selfcheck-only 也必须拒绝：自检读不到 DSN 会 FAIL，但运维要的是迁移步骤。
func TestUpdateShRefusesLegacyDotEnv(t *testing.T) {
	requireBash(t)
	root := t.TempDir()
	binDir := t.TempDir()
	envDir := filepath.Join(root, "etc/yiban")
	if err := os.MkdirAll(envDir, 0o755); err != nil {
		t.Fatalf("mkdir env dir: %v", err)
	}
	const legacyBody = "YIBAN_ENV=production\nYIBAN_DATABASE_URL=postgres://old:pw@127.0.0.1:5432/yiban\n"
	if err := os.WriteFile(filepath.Join(envDir, ".env"), []byte(legacyBody), 0o600); err != nil {
		t.Fatalf("write legacy .env: %v", err)
	}
	env := map[string]string{
		"YIBAN_INSTALL_ROOT": root,
		"PATH":               binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
	}
	out, rc := runScript(t, scriptPath(t, "update.sh"), env, "--selfcheck-only")
	if rc != 2 {
		t.Fatalf("旧布局必须拒绝升级（rc=2），got rc=%d out=%s", rc, out)
	}
	for _, want := range []string{
		"/etc/yiban/.env",
		"/etc/yiban/server.env",
		"install -m 0600",
		"NOT regenerated",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("拒绝文案缺 %q:\n%s", want, out)
		}
	}
	// 不写任何东西：新 server.env 不生成、更新器状态目录不创建、旧 .env 原文不动。
	if _, err := os.Stat(filepath.Join(envDir, "server.env")); err == nil {
		t.Fatal("拒绝后不得创建 server.env")
	}
	if _, err := os.Stat(filepath.Join(root, "var/lib/yiban-updater")); err == nil {
		t.Fatal("--selfcheck-only 不得创建更新器状态目录")
	}
	if got := readAll(t, filepath.Join(envDir, ".env")); got != legacyBody {
		t.Fatalf("旧 .env 必须原样保留:\n%s", got)
	}
}

// ---- UI 入签名清单（P1-6 ③）---------------------------------------
//
// 被测性质：manifest 收第三项 ui-SHA256SUMS 之后，update.sh 必须在停服与
// 换件之前把 UI 树逐文件对账（sha256sum -c）、拒绝清单外文件/软链/路径逃逸，
// 并做「有清单条目 ⇔ 有 --ui-dir」互锁。任何一项红都 exit 1 且零写入。

// seedInstalledUI 预置旧页面与带 YIBAN_UI_DIR 的 server.env。
func seedInstalledUI(t *testing.T, root string) {
	t.Helper()
	oldUI := filepath.Join(root, "var/lib/yiban/ui")
	if err := os.MkdirAll(oldUI, 0o755); err != nil {
		t.Fatalf("mkdir old ui: %v", err)
	}
	if err := os.WriteFile(filepath.Join(oldUI, "index.html"), []byte("old-ui"), 0o644); err != nil {
		t.Fatalf("write old ui: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "etc/yiban"), 0o755); err != nil {
		t.Fatalf("mkdir etc: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc/yiban/server.env"),
		[]byte("YIBAN_UI_DIR=/var/lib/yiban/ui\nYIBAN_HTTP_ADDR=127.0.0.1:47183\n"), 0o600); err != nil {
		t.Fatalf("write env: %v", err)
	}
}

// uiChecksums 调仓库脚本给 ui 目录生成 ui-SHA256SUMS（与清单同目录）。
func uiChecksums(t *testing.T, uiDir, outDir string) string {
	t.Helper()
	sums := filepath.Join(outDir, "ui-SHA256SUMS")
	out, rc := runScript(t, releaseScriptsPath(t, "make-ui-sums.sh"), nil, uiDir, sums)
	if rc != 0 {
		t.Fatalf("make-ui-sums.sh: rc=%d out=%s", rc, out)
	}
	return sums
}

// uiSigningFixture 摆好「已装旧页面 + 已装旧 server/CLI」的签名升级环境。
func uiSigningFixture(t *testing.T) (env map[string]string, sysctlLog, root, newServer, newCLI, releaseDir string) {
	t.Helper()
	env, sysctlLog = signingFixture(t)
	root = env["YIBAN_INSTALL_ROOT"]
	env["YIBAN_HEALTH_RETRIES"] = "1"
	env["YIBAN_HEALTH_RETRY_INTERVAL"] = "0"
	seedInstalledUI(t, root)
	binDir := t.TempDir()
	newServer = fakeBin(t, binDir, "yiban-server", "echo NEW-SERVER\n")
	newCLI = fakeBin(t, binDir, "yiban-cli", "exit 0\n")
	releaseDir = t.TempDir()
	return env, sysctlLog, root, newServer, newCLI, releaseDir
}

// assertUIPageUntouched 钉住「UI 校验失败不动旧页面、不建 .bak、不停服」。
func assertUIPageUntouched(t *testing.T, root, sysctlLog string) {
	t.Helper()
	if body := readAll(t, filepath.Join(root, "var/lib/yiban/ui/index.html")); body != "old-ui" {
		t.Fatalf("installed ui page must be untouched:\n%s", body)
	}
	if _, err := os.Stat(filepath.Join(root, "var/lib/yiban/ui.bak")); err == nil {
		t.Fatal("no ui.bak may be created when verification fails")
	}
	if logBytes, err := os.ReadFile(sysctlLog); err == nil &&
		strings.Contains(string(logBytes), "stop") {
		t.Fatalf("service must not be stopped before ui verification passes:\n%s", logBytes)
	}
}

func TestUpdateShVerifiesSignedUI(t *testing.T) {
	requireBash(t)
	requireOpenssl(t)
	env, sysctlLog, root, newServer, newCLI, releaseDir := uiSigningFixture(t)
	newUI := writeUIDistDir(t, "ui-signed")
	sums := uiChecksums(t, newUI, releaseDir)
	manifest, sig, pub := signedManifest(t, releaseDir, newServer, newCLI, sums)
	env["YIBAN_RELEASE_PUBKEY_SHA256"] = pinnedFingerprint(t, pub)

	// 清单与 ui-SHA256SUMS 同目录：不给 --ui-checksums 时必须走缺省值。
	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer, "--cli-bin", newCLI, "--ui-dir", newUI,
		"--manifest", manifest, "--signature", sig, "--pubkey", pub)
	if rc != 0 {
		t.Fatalf("signed update with ui: rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "ui verification ok") {
		t.Fatalf("must report ui verification ok; out=%s", out)
	}
	if body := readAll(t, filepath.Join(root, "var/lib/yiban/ui/index.html")); !strings.Contains(body, "ui-signed") {
		t.Fatalf("active ui must be the new one:\n%s", body)
	}
	if body := readAll(t, filepath.Join(root, "var/lib/yiban/ui.bak/index.html")); body != "old-ui" {
		t.Fatalf("previous ui must be kept at ui.bak:\n%s", body)
	}
	log := readAll(t, sysctlLog)
	if !strings.Contains(log, "stop") || !strings.Contains(log, "start") {
		t.Fatalf("signed ui update must stop then start the service:\n%s", log)
	}
}

func TestUpdateShRejectsTamperedUIIndex(t *testing.T) {
	requireBash(t)
	requireOpenssl(t)
	env, sysctlLog, root, newServer, newCLI, releaseDir := uiSigningFixture(t)
	installed := filepath.Join(root, "usr/local/bin/yiban-server")
	oldBody := readAll(t, installed)
	newUI := writeUIDistDir(t, "ui-good")
	sums := uiChecksums(t, newUI, releaseDir)
	manifest, sig, pub := signedManifest(t, releaseDir, newServer, newCLI, sums)
	env["YIBAN_RELEASE_PUBKEY_SHA256"] = pinnedFingerprint(t, pub)

	// 清单生成之后改页面：签名链完好，但逐文件 sha256 必须红。
	if err := os.WriteFile(filepath.Join(newUI, "index.html"),
		[]byte("<div id=\"root\">tampered</div>"), 0o644); err != nil {
		t.Fatalf("tamper ui index: %v", err)
	}
	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer, "--cli-bin", newCLI, "--ui-dir", newUI,
		"--manifest", manifest, "--signature", sig, "--pubkey", pub)
	if rc == 0 {
		t.Fatalf("tampered ui must fail the update; out=%s", out)
	}
	if !strings.Contains(out, "signing verification FAILED (step: ui)") {
		t.Fatalf("must name the ui step; out=%s", out)
	}
	if !strings.Contains(out, "ui file contents do not match") {
		t.Fatalf("must explain the hash mismatch; out=%s", out)
	}
	assertUIPageUntouched(t, root, sysctlLog)
	assertUntouchedAndNotStopped(t, installed, oldBody, sysctlLog)
}

func TestUpdateShRejectsExtraUIFile(t *testing.T) {
	requireBash(t)
	requireOpenssl(t)
	env, sysctlLog, root, newServer, newCLI, releaseDir := uiSigningFixture(t)
	newUI := writeUIDistDir(t, "ui-good")
	sums := uiChecksums(t, newUI, releaseDir)
	manifest, sig, pub := signedManifest(t, releaseDir, newServer, newCLI, sums)
	env["YIBAN_RELEASE_PUBKEY_SHA256"] = pinnedFingerprint(t, pub)

	if err := os.WriteFile(filepath.Join(newUI, "evil.txt"), []byte("not signed"), 0o644); err != nil {
		t.Fatalf("add extra ui file: %v", err)
	}
	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer, "--cli-bin", newCLI, "--ui-dir", newUI,
		"--manifest", manifest, "--signature", sig, "--pubkey", pub)
	if rc == 0 {
		t.Fatalf("a file outside the signed list must fail; out=%s", out)
	}
	if !strings.Contains(out, "signing verification FAILED (step: ui)") ||
		!strings.Contains(out, "outside the signed list") {
		t.Fatalf("must name the ui step and the extra file; out=%s", out)
	}
	assertUIPageUntouched(t, root, sysctlLog)
}

func TestUpdateShRejectsUISymlink(t *testing.T) {
	requireBash(t)
	requireOpenssl(t)
	env, sysctlLog, root, newServer, newCLI, releaseDir := uiSigningFixture(t)
	newUI := writeUIDistDir(t, "ui-good")
	sums := uiChecksums(t, newUI, releaseDir)
	manifest, sig, pub := signedManifest(t, releaseDir, newServer, newCLI, sums)
	env["YIBAN_RELEASE_PUBKEY_SHA256"] = pinnedFingerprint(t, pub)

	// 目标本身也在清单里：只靠 sha256sum -c 不会红，必须显性拒绝软链。
	if err := os.Symlink("index.html", filepath.Join(newUI, "assets", "alias.html")); err != nil {
		t.Fatalf("symlink ui entry: %v", err)
	}
	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer, "--cli-bin", newCLI, "--ui-dir", newUI,
		"--manifest", manifest, "--signature", sig, "--pubkey", pub)
	if rc == 0 {
		t.Fatalf("symlink in ui dir must fail; out=%s", out)
	}
	if !strings.Contains(out, "refusing symlink in ui dir") {
		t.Fatalf("must name the symlink rule; out=%s", out)
	}
	assertUIPageUntouched(t, root, sysctlLog)
}

func TestUpdateShRejectsUIDirWhenManifestHasNoUIEntry(t *testing.T) {
	requireBash(t)
	requireOpenssl(t)
	env, sysctlLog, root, newServer, newCLI, releaseDir := uiSigningFixture(t)
	newUI := writeUIDistDir(t, "ui-good")
	// 清单只有两件：旧口径的签名发布不得夹带未签名页面。
	manifest, sig, pub := signedManifest(t, releaseDir, newServer, newCLI)
	env["YIBAN_RELEASE_PUBKEY_SHA256"] = pinnedFingerprint(t, pub)

	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer, "--cli-bin", newCLI, "--ui-dir", newUI,
		"--manifest", manifest, "--signature", sig, "--pubkey", pub)
	if rc != 1 {
		t.Fatalf("ui dir without a manifest ui entry must be rejected (rc=1): rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "manifest has no ui-SHA256SUMS entry but --ui-dir was given") {
		t.Fatalf("must explain the interlock; out=%s", out)
	}
	assertUIPageUntouched(t, root, sysctlLog)
}

func TestUpdateShRejectsUIEntryWithoutUIDir(t *testing.T) {
	requireBash(t)
	requireOpenssl(t)
	env, sysctlLog, root, newServer, newCLI, releaseDir := uiSigningFixture(t)
	newUI := writeUIDistDir(t, "ui-good")
	sums := uiChecksums(t, newUI, releaseDir)
	manifest, sig, pub := signedManifest(t, releaseDir, newServer, newCLI, sums)
	env["YIBAN_RELEASE_PUBKEY_SHA256"] = pinnedFingerprint(t, pub)

	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer, "--cli-bin", newCLI,
		"--manifest", manifest, "--signature", sig, "--pubkey", pub)
	if rc != 1 {
		t.Fatalf("manifest ui entry without --ui-dir must be rejected (rc=1): rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "manifest lists ui-SHA256SUMS but --ui-dir was not given") {
		t.Fatalf("must explain the interlock; out=%s", out)
	}
	assertUIPageUntouched(t, root, sysctlLog)
}

func TestUpdateShRejectsTamperedUIChecksums(t *testing.T) {
	requireBash(t)
	requireOpenssl(t)
	env, sysctlLog, root, newServer, newCLI, releaseDir := uiSigningFixture(t)
	newUI := writeUIDistDir(t, "ui-good")
	sums := uiChecksums(t, newUI, releaseDir)
	manifest, sig, pub := signedManifest(t, releaseDir, newServer, newCLI, sums)
	env["YIBAN_RELEASE_PUBKEY_SHA256"] = pinnedFingerprint(t, pub)

	// 清单文件自身被换：manifest 里那条 sha256 必须先红。
	body := readAll(t, sums)
	if err := os.WriteFile(sums, []byte(strings.Replace(body, "index.html", "index.htm1", 1)), 0o644); err != nil {
		t.Fatalf("tamper ui checksums: %v", err)
	}
	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer, "--cli-bin", newCLI, "--ui-dir", newUI,
		"--manifest", manifest, "--signature", sig, "--pubkey", pub)
	if rc != 1 {
		t.Fatalf("tampered ui checksums must be rejected (rc=1): rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "ui-SHA256SUMS sha256 mismatch") {
		t.Fatalf("must name the checksum mismatch; out=%s", out)
	}
	assertUIPageUntouched(t, root, sysctlLog)
}

func TestUpdateShRejectsEscapingUIPath(t *testing.T) {
	requireBash(t)
	requireOpenssl(t)
	env, sysctlLog, root, newServer, newCLI, releaseDir := uiSigningFixture(t)
	newUI := writeUIDistDir(t, "ui-good")
	// 手写一份含路径逃逸的清单，再把它签进 manifest（签名本身合法）。
	badSums := filepath.Join(releaseDir, "ui-SHA256SUMS")
	badLine := strings.Repeat("a", 64) + "  ../escape.html\n"
	if err := os.WriteFile(badSums, []byte(badLine), 0o644); err != nil {
		t.Fatalf("write bad ui checksums: %v", err)
	}
	manifest, sig, pub := signedManifest(t, releaseDir, newServer, newCLI, badSums)
	env["YIBAN_RELEASE_PUBKEY_SHA256"] = pinnedFingerprint(t, pub)

	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer, "--cli-bin", newCLI, "--ui-dir", newUI,
		"--manifest", manifest, "--signature", sig, "--pubkey", pub)
	if rc != 1 {
		t.Fatalf("escaping ui path must be rejected (rc=1): rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "ui checksum path escapes the ui dir") {
		t.Fatalf("must name the escape rule; out=%s", out)
	}
	assertUIPageUntouched(t, root, sysctlLog)
}

func TestUpdateShRequiresUIForUIChecksumsFlag(t *testing.T) {
	requireBash(t)
	requireOpenssl(t)
	env, _, _, newServer, _, releaseDir := uiSigningFixture(t)
	sums := uiChecksums(t, writeUIDistDir(t, "ui-good"), releaseDir)
	manifest, sig, pub := signedManifest(t, releaseDir, newServer, sums)

	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer, "--ui-checksums", sums,
		"--manifest", manifest, "--signature", sig, "--pubkey", pub)
	if rc != 2 {
		t.Fatalf("--ui-checksums without --ui-dir is a usage error (rc=2): rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "--ui-checksums requires --ui-dir") {
		t.Fatalf("must explain the rule; out=%s", out)
	}
}

func TestUpdateShRejectsMissingUIChecksums(t *testing.T) {
	requireBash(t)
	requireOpenssl(t)
	env, sysctlLog, root, newServer, newCLI, releaseDir := uiSigningFixture(t)
	sums := uiChecksums(t, writeUIDistDir(t, "ui-good"), releaseDir)
	manifest, sig, pub := signedManifest(t, releaseDir, newServer, newCLI, sums)
	env["YIBAN_RELEASE_PUBKEY_SHA256"] = pinnedFingerprint(t, pub)

	// 清单已被签名，但清单文件被运维漏拷：必须点名缺件而不是静默跳过。
	if err := os.Remove(sums); err != nil {
		t.Fatalf("remove ui checksums: %v", err)
	}
	out, rc := runScript(t, scriptPath(t, "update.sh"), env,
		"--server-bin", newServer, "--cli-bin", newCLI,
		"--ui-dir", writeUIDistDir(t, "ui-good"),
		"--manifest", manifest, "--signature", sig, "--pubkey", pub)
	if rc != 1 {
		t.Fatalf("missing ui checksums must be rejected (rc=1): rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "ui checksum list missing") {
		t.Fatalf("must name the missing list; out=%s", out)
	}
	assertUIPageUntouched(t, root, sysctlLog)
}

// fakeEdgeAwareCLI 按脚本实际传入的 YIBAN_EDGE_MODE/--http-addr 判 edge 行：
// proxy-tls → PASS，其余 FAIL；并把收到的值写进 $EDGE_SEEN，钉 install.sh
// 的 server.env 解析与 update.sh load_env_file 同源（剥引号、重复键取最后）。
func fakeEdgeAwareCLI(t *testing.T, dir, name string) string {
	t.Helper()
	return fakeBin(t, dir, name, `case "$1" in
  selfcheck)
    prev=""
    seen=""
    for a in "$@"; do
      if [ "$prev" = "--http-addr" ]; then seen="$a"; fi
      prev="$a"
    done
    printf 'addr=%s\nmode=%s\n' "$seen" "$YIBAN_EDGE_MODE" > "$EDGE_SEEN"
    if [ "$YIBAN_EDGE_MODE" = "proxy-tls" ]; then
      STATUS=PASS
      DETAIL="形态 proxy-tls"
    else
      STATUS=FAIL
      DETAIL="未声明形态"
    fi
    cat <<JSON
{
  "schema_version": 1,
  "checks": [
    {
      "name": "config.edge_mode",
      "status": "$STATUS",
      "detail": "$DETAIL",
      "hint": "声明 YIBAN_EDGE_MODE=proxy-tls|tunnel|vpn"
    }
  ],
  "summary": {"pass": 0, "fail": 1, "skip": 0, "exit_code": 1}
}
JSON
    exit 0 ;;
  version) printf 'version: 0.0.0-test\ncommit: test\nbuild_time: test\n' ;;
esac
exit 0
`)
}

// TestInstallShEdgePrecheckFailsBeforeRestart 钉重装路径 fail-fast：
// 存量 server.env 非回环且无 YIBAN_EDGE_MODE 时，刚落位的 yiban-cli 报
// config.edge_mode 非 PASS ⇒ 安装必须在写 systemd 单元与 systemctl 之前
// 退出并打印修复指令（不许以 restart 失败收场）。edge-PASS 件正常装完；
// 无 edge 行的早于判据的件 WARN 放行（钉不误伤）。
func TestInstallShEdgePrecheckFailsBeforeRestart(t *testing.T) {
	requireBash(t)
	root := t.TempDir()
	binDir := t.TempDir()
	sysctlLog := filepath.Join(t.TempDir(), "systemctl.log")
	serverBin := fakeBin(t, binDir, "yiban-server", "while :; do sleep 1; done")
	systemctl := fakeBin(t, binDir, "systemctl",
		"echo \"systemctl $*\" >> \""+sysctlLog+"\"\nexit 0\n")
	envDir := filepath.Join(root, "etc/yiban")
	if err := os.MkdirAll(envDir, 0o755); err != nil {
		t.Fatalf("mkdir env dir: %v", err)
	}
	envPath := filepath.Join(envDir, "server.env")
	envBody := "YIBAN_ENV=production\n" +
		"YIBAN_DATABASE_URL=postgres://yiban:pw@127.0.0.1:5432/yiban?sslmode=disable\n" +
		"YIBAN_HTTP_ADDR=0.0.0.0:8080\n"
	if err := os.WriteFile(envPath, []byte(envBody), 0o600); err != nil {
		t.Fatalf("write server.env: %v", err)
	}
	env := map[string]string{
		"YIBAN_INSTALL_ROOT": root,
		"SYSTEMCTL":          systemctl,
		"YIBAN_DATABASE_URL": "postgres://yiban:pw@127.0.0.1:5432/yiban?sslmode=disable",
		"PATH":               binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
	}

	// 1) edge FAIL 件：exit≠0，点名修复指令，单元未写、systemctl 未被调用。
	failCLI := fakeEdgeCLI(t, binDir, "yiban-cli-edge-fail", "FAIL",
		"监听 0.0.0.0:8080（非回环），但未声明 YIBAN_EDGE_MODE（auto）",
		"改 YIBAN_HTTP_ADDR=127.0.0.1:47183，或声明 YIBAN_EDGE_MODE=proxy-tls|tunnel|vpn")
	out, rc := runScript(t, scriptPath(t, "install.sh"), env,
		"--server-bin", serverBin, "--cli-bin", failCLI)
	if rc == 0 {
		t.Fatalf("edge FAIL 必须让安装在 restart 前退出：rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "refusing to (re)start") ||
		!strings.Contains(out, "YIBAN_EDGE_MODE=proxy-tls") {
		t.Fatalf("必须点名边缘判据与修复指令：%s", out)
	}
	if _, err := os.Stat(filepath.Join(root, "etc/systemd/system/yiban.service")); err == nil {
		t.Fatal("edge 预检失败不得写 systemd 单元")
	}
	if b, err := os.ReadFile(sysctlLog); err == nil &&
		(strings.Contains(string(b), "daemon-reload") || strings.Contains(string(b), "restart")) {
		t.Fatalf("边缘预检失败不得碰 systemctl：\n%s", b)
	}

	// 2) edge PASS 件 + 补键：安装正常走完。
	if err := os.WriteFile(envPath, []byte(envBody+"YIBAN_EDGE_MODE=proxy-tls\n"), 0o600); err != nil {
		t.Fatalf("rewrite server.env: %v", err)
	}
	passCLI := fakeEdgeCLI(t, binDir, "yiban-cli-edge-pass", "PASS",
		"监听 0.0.0.0:8080（非回环），形态 proxy-tls；WARN 前面必须有 TLS/VPN 终结", "")
	out, rc = runScript(t, scriptPath(t, "install.sh"), env,
		"--server-bin", serverBin, "--cli-bin", passCLI)
	if rc != 0 {
		t.Fatalf("edge PASS 后安装应完成：rc=%d out=%s", rc, out)
	}
	if strings.Contains(out, "edge precheck skipped") || strings.Contains(out, "refusing") {
		t.Fatalf("PASS 件不得触发告警或拦截：%s", out)
	}

	// 3) 早于边缘判据的件（报告合法但无 edge 行）：WARN 放行，安装照常完成。
	//    注意桩必须产出 schema_version=1 报告——真实旧件会；空输出属于预检
	//    故障（场景 4），不再是旧件特征。
	if err := os.WriteFile(envPath, []byte(envBody), 0o600); err != nil {
		t.Fatalf("rewrite server.env: %v", err)
	}
	oldCLI := fakePreEdgeCLI(t, binDir, "yiban-cli-old")
	out, rc = runScript(t, scriptPath(t, "install.sh"), env,
		"--server-bin", serverBin, "--cli-bin", oldCLI)
	if rc != 0 {
		t.Fatalf("pre-edge 件不得误拦安装：rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "edge precheck skipped") {
		t.Fatalf("必须 WARN 说明跳过原因：%s", out)
	}

	// 4) 预检本身故障（stderr 非空、无合法报告）：exit 1 并回显 stderr，
	//    不得伪装成「旧件」WARN 放行。日志按场景清零，只判本轮是否碰 systemctl。
	if err := os.WriteFile(sysctlLog, nil, 0o644); err != nil {
		t.Fatalf("truncate sysctl log: %v", err)
	}
	crashCLI := fakeBin(t, binDir, "yiban-cli-crash", "echo 'panic: selfcheck exploded' >&2\nexit 2\n")
	out, rc = runScript(t, scriptPath(t, "install.sh"), env,
		"--server-bin", serverBin, "--cli-bin", crashCLI)
	if rc == 0 {
		t.Fatalf("预检故障必须拦安装：rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "wrote to stderr during --json") {
		t.Fatalf("必须点名预检故障而非旧件：%s", out)
	}
	if !strings.Contains(out, "panic: selfcheck exploded") {
		t.Fatalf("必须回显 CLI stderr：%s", out)
	}
	if b, err := os.ReadFile(sysctlLog); err == nil && strings.Contains(string(b), "restart") {
		t.Fatalf("预检故障不得碰 systemctl：\n%s", b)
	}

	// 5) server.env 解析与 update.sh load_env_file 同源：带引号值
	//    YIBAN_EDGE_MODE="proxy-tls" 是合法 shell 写法，必须剥引号后放行，
	//    且 --http-addr 同样剥引号（旧 sed|head 实现会把引号原样传入）。
	seenPath := filepath.Join(t.TempDir(), "edge-seen")
	envSeen := make(map[string]string, len(env)+1)
	for k, v := range env {
		envSeen[k] = v
	}
	envSeen["EDGE_SEEN"] = seenPath
	if err := os.WriteFile(envPath, []byte(envBody+"YIBAN_HTTP_ADDR=\"0.0.0.0:8080\"\nYIBAN_EDGE_MODE=\"proxy-tls\"\n"), 0o600); err != nil {
		t.Fatalf("rewrite server.env: %v", err)
	}
	awareCLI := fakeEdgeAwareCLI(t, binDir, "yiban-cli-aware")
	out, rc = runScript(t, scriptPath(t, "install.sh"), envSeen,
		"--server-bin", serverBin, "--cli-bin", awareCLI)
	if rc != 0 {
		t.Fatalf("引号值必须被剥引号后放行：rc=%d out=%s", rc, out)
	}
	seen, err := os.ReadFile(seenPath)
	if err != nil {
		t.Fatalf("read edge-seen: %v", err)
	}
	if want := "addr=0.0.0.0:8080\nmode=proxy-tls\n"; string(seen) != want {
		t.Fatalf("解析值必须剥引号且重复键取最后，got %q want %q", string(seen), want)
	}

	// 6) 重复键取最后一次（source 语义）：好值后被空值覆盖 ⇒ 仍是未声明，
	//    必须拦下。旧 sed|head -n1 取第一次会反向假绿。
	if err := os.WriteFile(envPath, []byte(envBody+"YIBAN_EDGE_MODE=proxy-tls\nYIBAN_EDGE_MODE=\n"), 0o600); err != nil {
		t.Fatalf("rewrite server.env: %v", err)
	}
	out, rc = runScript(t, scriptPath(t, "install.sh"), envSeen,
		"--server-bin", serverBin, "--cli-bin", awareCLI)
	if rc == 0 {
		t.Fatalf("重复键后写的空值必须按最后生效拦下：rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "refusing to (re)start") {
		t.Fatalf("必须打印拒绝与修复指令：%s", out)
	}
	seen, err = os.ReadFile(seenPath)
	if err != nil {
		t.Fatalf("read edge-seen: %v", err)
	}
	if !strings.Contains(string(seen), "mode=\n") {
		t.Fatalf("必须把后写的空值传给 CLI，got %q", string(seen))
	}

	// 7) edge 行中途截断（TRUNCATED 分支）：对照 update 侧既有用例，
	//    半行不可判必须按失败拦，不得伪装成旧件 WARN。
	if err := os.WriteFile(envPath, []byte(envBody), 0o600); err != nil {
		t.Fatalf("rewrite server.env: %v", err)
	}
	if err := os.WriteFile(sysctlLog, nil, 0o644); err != nil {
		t.Fatalf("truncate sysctl log: %v", err)
	}
	cutCLI := fakeEdgeCLITruncated(t, binDir, "yiban-cli-edge-cut", "detail")
	out, rc = runScript(t, scriptPath(t, "install.sh"), env,
		"--server-bin", serverBin, "--cli-bin", cutCLI)
	if rc == 0 {
		t.Fatalf("edge 行截断必须拦安装：rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "截断") || !strings.Contains(out, "refusing to (re)start") {
		t.Fatalf("必须按 TRUNCATED 拒绝并点名截断：%s", out)
	}
	if b, err := os.ReadFile(sysctlLog); err == nil && strings.Contains(string(b), "restart") {
		t.Fatalf("edge 行截断不得碰 systemctl：\n%s", b)
	}

	// 8/9) edge 行之前截短（schema 行后 / http_addr 行后）：报告有 schema、
	//      无 edge 行、也缺 summary/exit_code 尾部。旧实现按「合法旧件」WARN
	//      放行；现在缺完整性标记必须按截断拦下。
	for _, cut := range []string{"schema", "http_addr"} {
		preRow := fakeEdgeCLIPreRowTruncated(t, binDir, "yiban-cli-prerow-"+cut, cut)
		out, rc = runScript(t, scriptPath(t, "install.sh"), env,
			"--server-bin", serverBin, "--cli-bin", preRow)
		if rc == 0 {
			t.Fatalf("edge 行前截到 %q 必须拦安装：rc=%d out=%s", cut, rc, out)
		}
		if !strings.Contains(out, "no complete schema_version=1") {
			t.Fatalf("截到 %q 必须点名报告不完整：%s", cut, out)
		}
		if strings.Contains(out, "predates the edge check") {
			t.Fatalf("截到 %q 不得 WARN 成旧件：%s", cut, out)
		}
	}

	// 10) rc=0 且全静默（判不了）：WARN 非绿并放行（真实旧件不会这样），
	//     放最后——本轮会把静默桩装进安装位。
	silent := fakeBin(t, binDir, "yiban-cli-silent-install", "exit 0\n")
	out, rc = runScript(t, scriptPath(t, "install.sh"), env,
		"--server-bin", serverBin, "--cli-bin", silent)
	if rc != 0 {
		t.Fatalf("全静默桩应 WARN 放行（但明说不是绿）：rc=%d out=%s", rc, out)
	}
	if !strings.Contains(out, "no report at all") || !strings.Contains(out, "NOT green") {
		t.Fatalf("全静默桩必须 WARN 判不了且不是绿：%s", out)
	}
}
