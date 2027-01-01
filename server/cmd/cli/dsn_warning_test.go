package main

// --dsn 参数保留兼容，但必须向 stderr 打风险警告；改用环境变量时不得出现警告。
// 各子命令逐一覆盖，防止新增子命令漏接告警。

import (
	"bytes"
	"strings"
	"testing"
)

const dsnWarnProbe = "用户可见的测试占位连接串"

// hasDSNWarning 判断输出里是否含 --dsn 风险告警。
func hasDSNWarning(text string) bool {
	return strings.Contains(text, "--dsn") && strings.Contains(text, "YIBAN_DATABASE_URL") &&
		strings.Contains(text, "警告")
}

func TestDSNFlagWarningAcrossCommands(t *testing.T) {
	t.Setenv("YIBAN_DATABASE_URL", "")
	t.Setenv("YIBAN_CREDENTIAL_KEY", "")
	t.Setenv("YIBAN_LEGACY_ACCOUNTS_KEY", "")

	t.Run("migrate", func(t *testing.T) {
		var out, errOut bytes.Buffer
		runMigrate([]string{"--dsn", dsnWarnProbe}, &out, &errOut)
		if !hasDSNWarning(errOut.String()) {
			t.Fatalf("migrate --dsn did not warn: %q", errOut.String())
		}
		t.Setenv("YIBAN_DATABASE_URL", dsnWarnProbe)
		var out2, errOut2 bytes.Buffer
		runMigrate(nil, &out2, &errOut2)
		if hasDSNWarning(errOut2.String()) {
			t.Fatalf("migrate env path must not warn: %q", errOut2.String())
		}
	})

	t.Run("migrate-legacy", func(t *testing.T) {
		args := []string{"--dir", t.TempDir(), "--out", t.TempDir(),
			"--school-id", "00000000-0000-0000-0000-000000000000",
			"--fallback-owner-user-id", "00000000-0000-0000-0000-000000000001"}
		var out, errOut bytes.Buffer
		runMigrateLegacy(append(append([]string{}, args...), "--dsn", dsnWarnProbe), &out, &errOut)
		if !hasDSNWarning(errOut.String()) {
			t.Fatalf("migrate-legacy --dsn did not warn: %q", errOut.String())
		}
		t.Setenv("YIBAN_DATABASE_URL", dsnWarnProbe)
		var out2, errOut2 bytes.Buffer
		runMigrateLegacy(args, &out2, &errOut2)
		if hasDSNWarning(errOut2.String()) {
			t.Fatalf("migrate-legacy env path must not warn: %q", errOut2.String())
		}
	})

	t.Run("backfill-time-prefs", func(t *testing.T) {
		args := []string{"--dir", t.TempDir()}
		var out, errOut bytes.Buffer
		runBackfillTimePrefs(append(append([]string{}, args...), "--dsn", dsnWarnProbe), &out, &errOut)
		if !hasDSNWarning(errOut.String()) {
			t.Fatalf("backfill-time-prefs --dsn did not warn: %q", errOut.String())
		}
		t.Setenv("YIBAN_DATABASE_URL", dsnWarnProbe)
		var out2, errOut2 bytes.Buffer
		runBackfillTimePrefs(args, &out2, &errOut2)
		if hasDSNWarning(errOut2.String()) {
			t.Fatalf("backfill-time-prefs env path must not warn: %q", errOut2.String())
		}
	})

	t.Run("backup", func(t *testing.T) {
		deps, _, _, stderr := newTestDeps(t)
		runBackup(deps, []string{"--dsn", dsnWarnProbe})
		if !hasDSNWarning(stderr.String()) {
			t.Fatalf("backup --dsn did not warn: %q", stderr.String())
		}
		t.Setenv("YIBAN_DATABASE_URL", dsnWarnProbe)
		deps2, _, _, stderr2 := newTestDeps(t)
		runBackup(deps2, nil)
		if hasDSNWarning(stderr2.String()) {
			t.Fatalf("backup env path must not warn: %q", stderr2.String())
		}
	})

	t.Run("restore", func(t *testing.T) {
		deps, _, _, stderr := newTestDeps(t)
		runRestore(deps, []string{"--dsn", dsnWarnProbe})
		if !hasDSNWarning(stderr.String()) {
			t.Fatalf("restore --dsn did not warn: %q", stderr.String())
		}
		t.Setenv("YIBAN_DATABASE_URL", dsnWarnProbe)
		deps2, _, _, stderr2 := newTestDeps(t)
		runRestore(deps2, nil)
		if hasDSNWarning(stderr2.String()) {
			t.Fatalf("restore env path must not warn: %q", stderr2.String())
		}
	})

	t.Run("doctor", func(t *testing.T) {
		var out, errOut bytes.Buffer
		runDoctor([]string{"--dsn", dsnWarnProbe}, &out, &errOut)
		if !hasDSNWarning(errOut.String()) {
			t.Fatalf("doctor --dsn did not warn: %q", errOut.String())
		}
		t.Setenv("YIBAN_DATABASE_URL", dsnWarnProbe)
		var out2, errOut2 bytes.Buffer
		runDoctor(nil, &out2, &errOut2)
		if hasDSNWarning(errOut2.String()) {
			t.Fatalf("doctor env path must not warn: %q", errOut2.String())
		}
	})

	t.Run("selfcheck", func(t *testing.T) {
		f := newSelfcheckFixture(t, 22)
		_, _, stderr := f.run(t, "--dsn", dsnWarnProbe)
		if !hasDSNWarning(stderr) {
			t.Fatalf("selfcheck --dsn did not warn: %q", stderr)
		}
		_, _, stderr2 := f.run(t)
		if hasDSNWarning(stderr2) {
			t.Fatalf("selfcheck env path must not warn: %q", stderr2)
		}
	})

	t.Run("user", func(t *testing.T) {
		var out, errOut bytes.Buffer
		runUser([]string{"create-master", "--dsn", dsnWarnProbe}, strings.NewReader(""), &out, &errOut)
		if !hasDSNWarning(errOut.String()) {
			t.Fatalf("user --dsn did not warn: %q", errOut.String())
		}
		t.Setenv("YIBAN_DATABASE_URL", dsnWarnProbe)
		var out2, errOut2 bytes.Buffer
		runUser([]string{"create-master"}, strings.NewReader(""), &out2, &errOut2)
		if hasDSNWarning(errOut2.String()) {
			t.Fatalf("user env path must not warn: %q", errOut2.String())
		}
	})
}
