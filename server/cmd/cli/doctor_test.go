package main

// doctor 的表驱动测试。
//
// # 功能
// 每条检查给健康与故障两态：注入故障 → 该条 FAIL 且含修复命令；
// 前置不满足 → SKIP 且写明原因。全部外供依赖经 probe 注入，
// 本文件**不**连真实数据库、**不**占真实端口、**不**依赖平台特性。
//
// # 口径
// 判据：「注入故障环境 → doctor 报该条 → 输出含修复命令」。
// Windows 上无法构造的故障（如去掉 POSIX 执行位）显式 t.Skip 并打印原因。

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/pg"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/audit"
)

// testKeyB64 是合法 32 字节钥的 base64（"0123456789abcdef" 重复两遍）。
const testKeyB64 = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="

const testPepper = "0123456789abcdef0123456789abcdef"

// fakeSource 是可枚举的环境替身。
type fakeSource map[string]string

func (f fakeSource) Lookup(key string) (string, bool) {
	v, ok := f[key]
	return v, ok
}

func (f fakeSource) Environ() []string {
	out := make([]string, 0, len(f))
	for k, v := range f {
		out = append(out, k+"="+v)
	}
	return out
}

// fakeDB 是 dbHandle 替身：按语义方法返回固定值。
type fakeDB struct {
	version   int64
	serverNum int64
	tables    map[string]bool
	rows      map[string]int64
	now       time.Time
	verifyErr error
	closed    bool
}

func (f *fakeDB) Close() { f.closed = true }

func (f *fakeDB) SchemaVersion(context.Context) (int64, error) { return f.version, nil }

func (f *fakeDB) ServerVersionNum(context.Context) (int64, error) { return f.serverNum, nil }

func (f *fakeDB) TableExists(_ context.Context, name string) (bool, error) {
	return f.tables[name], nil
}

func (f *fakeDB) DBNow(context.Context) (time.Time, error) { return f.now, nil }

func (f *fakeDB) Count(_ context.Context, table, _ string, _ ...any) (int64, error) {
	return f.rows[table], nil
}

func (f *fakeDB) AuditVerify(context.Context) (audit.Report, error) {
	if f.verifyErr != nil {
		return audit.Report{}, f.verifyErr
	}
	return audit.Report{Count: 3}, nil
}

// healthyProbe 返回全绿探针与其数据库替身。
func healthyProbe(t *testing.T) (*probe, *fakeDB) {
	t.Helper()
	dir := t.TempDir()
	binName := "yiban-server"
	if runtime.GOOS == "windows" {
		// Windows 的执行位按扩展名判定：无 .exe 的文件恒报不可执行。
		binName += ".exe"
	}
	bin := filepath.Join(t.TempDir(), binName)
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write fake binary: %v", err)
	}
	base := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	embedded, err := pg.EmbeddedVersion()
	if err != nil {
		t.Fatalf("embedded version: %v", err)
	}
	db := &fakeDB{
		version:   embedded, // 健康态 = 与二进制携带版本一致
		serverNum: 180008,
		tables:    expectedTableSet(),
		now:       base,
		rows:      map[string]int64{"egresses": 1, "school_tasks": 2},
	}
	p := &probe{
		src: fakeSource{
			"YIBAN_ENV":            "production",
			"YIBAN_HASH_PEPPER":    testPepper,
			"YIBAN_CREDENTIAL_KEY": testKeyB64,
			"YIBAN_DATABASE_URL":   "postgres://u:p@127.0.0.1:5432/db",
			"YIBAN_TZ":             "UTC",
			"YIBAN_HTTP_ADDR":      "127.0.0.1:0",
			"YIBAN_PHOTO_DIR":      dir,
		},
		binPath: bin,
		// 健康态：当前进程就是服务用户，走实测写入路径。
		serviceUser: currentUserNameForTest(t),
		now:         func() time.Time { return base },
		tryListen: func(string) (closer, error) {
			return nopCloser{}, nil
		},
		httpGet: func(string, string) (int, error) { return 0, errors.New("no server") },
		openDB: func(context.Context, string, []byte) (dbHandle, error) {
			return db, nil
		},
		diskFree: func(string) (uint64, error) { return 8 << 30, nil },
		currentUser: func() (string, bool) {
			return currentUserNameForTest(t), true
		},
		dirStat: func(string) (dirInfo, bool) {
			me := currentUserNameForTest(t)
			return dirInfo{owner: me, group: me, perm: 0o755}, true
		},
		userGroups: func(name string) ([]string, bool) { return []string{name}, true },
	}
	return p, db
}

func currentUserNameForTest(t *testing.T) string {
	t.Helper()
	name, ok := currentUserName()
	if !ok {
		t.Skip("SKIP: 当前平台拿不到用户名，属主断言无法构造")
	}
	return name
}

// mustCurrentUser 取当前用户名；拿不到即跳过（用例无法构造）。
func mustCurrentUser(t *testing.T) string {
	t.Helper()
	return currentUserNameForTest(t)
}

func rowOf(t *testing.T, rep report, name string) checkRow {
	t.Helper()
	for _, r := range rep.rows {
		if r.name == name {
			return r
		}
	}
	t.Fatalf("check %s not found in report", name)
	return checkRow{}
}

func TestDoctorHealthyProbePasses(t *testing.T) {
	p, _ := healthyProbe(t)
	rep := runChecks(context.Background(), p)
	for _, r := range rep.rows {
		if r.fail {
			t.Errorf("%s: healthy probe must not FAIL: %s; fix=%q", r.name, r.detail, r.fix)
		}
	}
	if rep.failed > 0 {
		t.Fatalf("failed = %d, want 0; report:\n%s", rep.failed, rep.text())
	}
}

// checks 与故障注入用例表必须一一对应：新增检查不带用例不得通过。
func TestDoctorFaultCasesCoverEveryCheck(t *testing.T) {
	byName := map[string]bool{}
	for _, c := range faultCases(t) {
		byName[c.name] = true
	}
	for _, chk := range checks {
		if !byName[chk.name] {
			t.Fatalf("检查 %q 没有对应的故障注入用例", chk.name)
		}
	}
	if got := len(faultCases(t)); got != len(checks) {
		t.Fatalf("用例数 %d != 检查数 %d（多出的用例表项是死代码）", got, len(checks))
	}
}

type faultCase struct {
	name        string
	inject      func(p *probe, db *fakeDB)
	skipWindows string // 非 Windows 才能注入时写明原因
}

// advisoryCheck 报告该检查是否设计上不阻断：注入后断言 WARN 并给出建议，
// 而不是 FAIL。注册守卫是运维提示，公开注册无人机验证不拦 doctor 退出码。
func advisoryCheck(name string) bool { return name == "db.registration_guard" }

// faultCases 构造故障注入用例表。两个条目要用 t.TempDir()，
// 所以是函数而不是包级变量；覆盖断言与注入测试共用同一张表。
func faultCases(t *testing.T) []faultCase {
	return []faultCase{
		{"env.config", func(p *probe, _ *fakeDB) { p.src = fakeSource{"YIBAN_ENV": "prod"} }, ""},
		{"env.pepper", func(p *probe, _ *fakeDB) {
			p.src = fakeSource{"YIBAN_ENV": "production", "YIBAN_HASH_PEPPER": "short", "YIBAN_CREDENTIAL_KEY": testKeyB64}
		}, ""},
		{"env.credential_key", func(p *probe, _ *fakeDB) {
			p.src = fakeSource{"YIBAN_ENV": "production", "YIBAN_HASH_PEPPER": testPepper, "YIBAN_CREDENTIAL_KEY": "not-base64!!"}
		}, ""},
		{"env.tz_set", func(p *probe, _ *fakeDB) {
			p.src = fakeSource{"YIBAN_ENV": "production", "YIBAN_HASH_PEPPER": testPepper, "YIBAN_CREDENTIAL_KEY": testKeyB64}
		}, ""},
		{"env.tz_name", func(p *probe, _ *fakeDB) {
			p.src = fakeSource{"YIBAN_ENV": "production", "YIBAN_HASH_PEPPER": testPepper, "YIBAN_CREDENTIAL_KEY": testKeyB64, "YIBAN_TZ": "Mars/Olympus"}
		}, ""},
		{"env.unknown_keys", func(p *probe, _ *fakeDB) {
			// 夹具键在运行期拼出：字面量形状会被 config-registry 门禁
			// 当成生产键判红（.go 注释与字符串都计入扫描面）。
			p.src = fakeSource{"YIBAN_ENV": "production", "YIBAN_HASH_PEPPER": testPepper, "YIBAN_CREDENTIAL_KEY": testKeyB64, "YIBAN_TZ": "UTC", "YIBAN_" + "TYPO_KEY": "1"}
		}, ""},
		{"env.edge_mode", func(p *probe, _ *fakeDB) {
			p.src = fakeSource{"YIBAN_ENV": "production", "YIBAN_HASH_PEPPER": testPepper, "YIBAN_CREDENTIAL_KEY": testKeyB64, "YIBAN_HTTP_ADDR": "0.0.0.0:8080"}
		}, ""},
		{"edge.diagnosis", func(p *probe, _ *fakeDB) {
			// tunnel 声明前置代理却不信任任何转发头：限流与审计退化到代理对端。
			p.src = fakeSource{"YIBAN_ENV": "production", "YIBAN_HASH_PEPPER": testPepper, "YIBAN_CREDENTIAL_KEY": testKeyB64, "YIBAN_HTTP_ADDR": "0.0.0.0:8080", "YIBAN_EDGE_MODE": "tunnel"}
		}, ""},
		{"db.dsn", func(p *probe, _ *fakeDB) {
			p.src = fakeSource{"YIBAN_ENV": "production", "YIBAN_HASH_PEPPER": testPepper, "YIBAN_CREDENTIAL_KEY": testKeyB64}
			p.openDB = func(context.Context, string, []byte) (dbHandle, error) {
				return nil, errors.New("dial tcp 203.0.113.9:5432: connect refused")
			}
		}, ""},
		{"db.schema_version", func(_ *probe, db *fakeDB) { db.version = 15 }, ""},
		{"db.tables", func(_ *probe, db *fakeDB) { db.tables["photos"] = false }, ""},
		{"db.pg_version", func(_ *probe, db *fakeDB) { db.serverNum = 150006 }, ""},
		{"db.clock_offset", func(_ *probe, db *fakeDB) { db.now = db.now.Add(30 * time.Second) }, ""},
		{"db.audit_chain", func(_ *probe, db *fakeDB) { db.verifyErr = audit.ErrBrokenChain }, ""},
		{"db.pepper_rotation", func(_ *probe, db *fakeDB) { db.verifyErr = audit.ErrBrokenChain }, ""},
		{"db.egress", func(_ *probe, db *fakeDB) { delete(db.rows, "egresses") }, ""},
		{"db.school_tasks", func(_ *probe, db *fakeDB) { delete(db.rows, "school_tasks") }, ""},
		{"db.no_running", func(_ *probe, db *fakeDB) { db.rows["sign_tasks"] = 2 }, ""},
		{"fs.photo_dir", func(p *probe, _ *fakeDB) {
			blocker := filepath.Join(t.TempDir(), "blocker")
			if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
				t.Fatalf("write blocker: %v", err)
			}
			p.photoDir = filepath.Join(blocker, "sub") // 父路径是文件：创建必败
			// 与服务用户同一身份：本用例钉的是「实测写入失败」这一路。
			p.serviceUser = mustCurrentUser(t)
			p.currentUser = func() (string, bool) { return mustCurrentUser(t), true }
		}, ""},
		{"fs.disk", func(p *probe, _ *fakeDB) {
			p.diskFree = func(string) (uint64, error) { return 64 << 20, nil } // 64 MiB
		}, ""},
		{"fs.photo_owner", func(p *probe, _ *fakeDB) {
			// 属主不是服务用户。判据只看属主，与当前进程用户无关。
			p.dirStat = func(string) (dirInfo, bool) {
				return dirInfo{owner: "postgres", group: "postgres", perm: 0o700}, true
			}
		}, ""},
		{"db.registration_guard", func(p *probe, db *fakeDB) {
			// 公开注册开启 + 人机验证 off + 公网绑定：命中 WARN。
			db.rows["settings"] = 1
			src := fakeSource{}
			for k, v := range p.src.(fakeSource) {
				src[k] = v
			}
			src["YIBAN_HTTP_ADDR"] = "0.0.0.0:8080"
			// 合并 #433 后非回环绑定必须声明形态，否则 config 直接拒载，
			// 本用例测的是 WARN 形状而非加载——补声明键保持夹具可达。
			src["YIBAN_EDGE_MODE"] = "proxy-tls"
			p.src = src
		}, ""},
		{"net.http_addr", func(p *probe, _ *fakeDB) {
			p.tryListen = func(string) (closer, error) { return nil, errors.New("address already in use") }
			p.httpGet = func(string, string) (int, error) { return 0, errors.New("refused") }
		}, ""},
		{"bin.executable", func(p *probe, _ *fakeDB) {
			p.binPath = filepath.Join(t.TempDir(), "noexec")
			if err := os.WriteFile(p.binPath, []byte("x"), 0o444); err != nil {
				t.Fatalf("write noexec: %v", err)
			}
		}, "Windows FileMode always carries the exec bit"},
	}
}

// TestDoctorEdgeDiagnosisRejectsEmptySegments 钉 ",," 形状：原文非空但
// 解析后零条目，与空表同害，必须 FAIL。faultCases 表被覆盖断言钉死
// 「每检查一用例」，同一检查的第二形状另立用例。
func TestDoctorEdgeDiagnosisRejectsEmptySegments(t *testing.T) {
	p, _ := healthyProbe(t)
	src := fakeSource{}
	for k, v := range p.src.(fakeSource) {
		src[k] = v
	}
	src["YIBAN_EDGE_MODE"] = "tunnel"
	src["YIBAN_TRUSTED_PROXIES"] = ",,"
	p.src = src
	rep := runChecks(context.Background(), p)
	row := rowOf(t, rep, "edge.diagnosis")
	if !row.fail {
		t.Fatalf("want FAIL for YIBAN_TRUSTED_PROXIES=\",,\", got fail=%v warn=%v detail=%q", row.fail, row.warn, row.detail)
	}
}

func TestDoctorFaultInjectionHitsEachCheck(t *testing.T) {
	for _, tc := range faultCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			if tc.skipWindows != "" && runtime.GOOS == "windows" {
				t.Skip("SKIP: " + tc.skipWindows)
			}
			p, db := healthyProbe(t)
			tc.inject(p, db)
			rep := runChecks(context.Background(), p)
			row := rowOf(t, rep, tc.name)
			if advisoryCheck(tc.name) {
				// 咨询级检查永不 FAIL：注入故障后命中 WARN 且带建议；
				// fail 断言在此换成 warn 断言，退出码语义由 !row.fail 钉住。
				if row.fail || row.skip || !row.warn {
					t.Fatalf("%s: want WARN after injection, got fail=%v skip=%v warn=%v detail=%q",
						tc.name, row.fail, row.skip, row.warn, row.detail)
				}
				if strings.TrimSpace(row.fix) == "" {
					t.Fatalf("%s: WARN 也要给出修复建议", tc.name)
				}
				return
			}
			if !row.fail {
				t.Fatalf("%s: want FAIL after injection, got detail=%q fix=%q", tc.name, row.detail, row.fix)
			}
			if strings.TrimSpace(row.fix) == "" {
				t.Fatalf("%s: FAIL must carry a fix command", tc.name)
			}
		})
	}
}

func TestDoctorEdgeModeBranches(t *testing.T) {
	cases := []struct {
		name       string
		addr       string
		mode       string
		env        string
		wantFail   bool
		wantDetail string
	}{
		{"loopback-auto", "127.0.0.1:47183", "", "production", false, "回环"},
		{"public-proxy-tls", "0.0.0.0:8080", "proxy-tls", "production", false, "TLS/VPN"},
		{"public-tunnel", "0.0.0.0:8080", "tunnel", "production", false, "TLS/VPN"},
		{"public-vpn", "10.0.0.5:8080", "vpn", "production", false, "TLS/VPN"},
		{"public-auto", "0.0.0.0:8080", "", "production", true, "未声明"},
		{"public-plain-dev", "0.0.0.0:8080", "plain-http-dev", "development", false, "仅限开发/测试"},
		{"public-plain-production", "0.0.0.0:8080", "plain-http-dev", "production", true, "plain-http-dev"},
		{"public-mode-loopback", "0.0.0.0:8080", "loopback", "production", true, "loopback"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := &probe{src: fakeSource{
				"YIBAN_ENV":       tc.env,
				"YIBAN_HTTP_ADDR": tc.addr,
				"YIBAN_EDGE_MODE": tc.mode,
			}}
			row := checkEdgeMode(context.Background(), p)
			if row.fail != tc.wantFail {
				t.Fatalf("fail = %v, want %v; detail=%q fix=%q", row.fail, tc.wantFail, row.detail, row.fix)
			}
			if !strings.Contains(row.detail, tc.wantDetail) {
				t.Fatalf("detail %q 缺 %q", row.detail, tc.wantDetail)
			}
			if tc.wantFail && strings.TrimSpace(row.fix) == "" {
				t.Fatal("FAIL must carry a fix command")
			}
		})
	}
}

// TestDoctorEdgeDiagnosisCombos 钉住边缘诊断的四组合判定：
// proxy-tls/tunnel×空/非空代理表、loopback×非空、auto×非回环；
// 另钉代理表坏值 FAIL（解析与启动同款）与跨界回环网段 WARN。
// loopback×回环代理条目是裸机出厂形态（install.sh 写 loopback+127.0.0.1），
// 必须 OK：诊断不得把正确配置报成可疑。
func TestDoctorEdgeDiagnosisCombos(t *testing.T) {
	cases := []struct {
		name       string
		addr       string
		mode       string
		proxies    string
		wantFail   bool
		wantWarn   bool
		wantDetail string
		wantFix    string
	}{
		{"tunnel-empty-proxies", "0.0.0.0:8080", "tunnel", "", true, false, "退化为代理对端", "YIBAN_TRUSTED_PROXIES"},
		{"proxy-tls-empty-proxies", "0.0.0.0:8080", "proxy-tls", "", true, false, "退化为代理对端", "Caddy"},
		{"proxy-tls-with-proxies", "0.0.0.0:8080", "proxy-tls", "173.245.48.0/20", false, false, "mTLS", ""},
		{"tunnel-with-proxies", "0.0.0.0:8080", "tunnel", "127.0.0.1", false, false, "形态 tunnel，可信代理", ""},
		{"loopback-mode-foreign-proxies", "127.0.0.1:47183", "loopback", "10.0.0.0/8", false, true, "非回环条目", "127.0.0.1/::1"},
		{"loopback-mode-localhost-proxies", "127.0.0.1:47183", "loopback", "127.0.0.1", false, false, "一致", ""},
		{"auto-public-undeclared", "0.0.0.0:8080", "", "", true, false, "未声明", "YIBAN_EDGE_MODE"},
		// F1：代理表解析复用启动同款解析器，坏值与启动同判 FAIL。
		{"proxy-tls-bad-cidr", "0.0.0.0:8080", "proxy-tls", "127.0.0.1/33", true, false, "解析失败", "127.0.0.1,::1"},
		{"tunnel-bad-ip", "0.0.0.0:8080", "tunnel", "not-an-ip", true, false, "解析失败", "127.0.0.1,::1"},
		// F1：回环判定按前缀覆盖范围，127.0.0.0/7（=126.0.0.0/7）罩住非回环 → WARN。
		{"loopback-crossing-prefix", "127.0.0.1:47183", "loopback", "127.0.0.0/7", false, true, "非回环条目", "127.0.0.1/::1"},
		// F1：裸机出厂表 loopback+127.0.0.1,::1 必须 OK，不得误报。
		{"loopback-shipped-full-proxies", "127.0.0.1:47183", "loopback", "127.0.0.1,::1", false, false, "一致", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := &probe{src: fakeSource{
				"YIBAN_ENV":             "production",
				"YIBAN_HTTP_ADDR":       tc.addr,
				"YIBAN_EDGE_MODE":       tc.mode,
				"YIBAN_TRUSTED_PROXIES": tc.proxies,
			}}
			row := checkEdgeDiagnosis(context.Background(), p)
			if row.fail != tc.wantFail || row.warn != tc.wantWarn {
				t.Fatalf("fail=%v warn=%v, want fail=%v warn=%v; detail=%q",
					row.fail, row.warn, tc.wantFail, tc.wantWarn, row.detail)
			}
			if !strings.Contains(row.detail, tc.wantDetail) {
				t.Fatalf("detail %q 缺 %q", row.detail, tc.wantDetail)
			}
			if tc.wantFix != "" && !strings.Contains(row.fix, tc.wantFix) {
				t.Fatalf("修复文案 %q 缺 %q", row.fix, tc.wantFix)
			}
			if (tc.wantFail || tc.wantWarn) && strings.TrimSpace(row.fix) == "" {
				t.Fatal("FAIL/WARN 必须带修复文案")
			}
		})
	}
}

// TestDoctorWarnDoesNotFailExit 钉住 WARN 的退出码口径：
// 可疑不拦门（有 FAIL 才退 1），但必须在报告里可见并带建议。
func TestDoctorWarnDoesNotFailExit(t *testing.T) {
	p, _ := healthyProbe(t)
	p.src = fakeSource{
		"YIBAN_ENV":             "production",
		"YIBAN_HASH_PEPPER":     testPepper,
		"YIBAN_CREDENTIAL_KEY":  testKeyB64,
		"YIBAN_DATABASE_URL":    "postgres://u:p@127.0.0.1:5432/db",
		"YIBAN_TZ":              "UTC",
		"YIBAN_HTTP_ADDR":       "127.0.0.1:0",
		"YIBAN_PHOTO_DIR":       photoDirOf(p),
		"YIBAN_EDGE_MODE":       "loopback",
		"YIBAN_TRUSTED_PROXIES": "10.0.0.0/8",
	}
	rep := runChecks(context.Background(), p)
	row := rowOf(t, rep, "edge.diagnosis")
	if !row.warn || row.fail {
		t.Fatalf("want WARN not FAIL, got fail=%v warn=%v detail=%q", row.fail, row.warn, row.detail)
	}
	if rep.failed != 0 {
		t.Fatalf("WARN 不得计入失败: failed=%d\n%s", rep.failed, rep.text())
	}
	out := rep.text()
	if !strings.Contains(out, "[WARN] edge.diagnosis") || !strings.Contains(out, "建议:") {
		t.Fatalf("WARN 行必须渲染 [WARN] 与建议:%s", out)
	}
	if !strings.Contains(out, "/ 1 警") {
		t.Fatalf("汇总必须单列警数:%s", out)
	}
}

func TestDoctorSchemaVersionAheadFails(t *testing.T) {
	p, db := healthyProbe(t)
	db.version = 1000000 // 超前：禁止降级运行
	rep := runChecks(context.Background(), p)
	row := rowOf(t, rep, "db.schema_version")
	if !row.fail {
		t.Fatalf("schema ahead must FAIL, got %q", row.detail)
	}
}

func TestDoctorSkipCarriesReason(t *testing.T) {
	p, _ := healthyProbe(t)
	p.diskFree = func(string) (uint64, error) { return 0, errors.New("statfs unsupported here") }
	rep := runChecks(context.Background(), p)
	row := rowOf(t, rep, "fs.disk")
	if !row.skip {
		t.Fatalf("fs.disk: want SKIP, got fail=%v detail=%q", row.fail, row.detail)
	}
	if strings.TrimSpace(row.detail+row.fix) == "" {
		t.Fatal("fs.disk: SKIP reason is empty")
	}
	// 名册随二进制嵌入：env.unknown_keys 不再有「名册文件缺失」这条 SKIP 路径。
	if row := rowOf(t, rep, "env.unknown_keys"); row.skip {
		t.Fatalf("env.unknown_keys 不得跳过：嵌入名册总会存在（detail=%q）", row.detail)
	}
}

func TestDoctorDBPreconditionSkipsDownstream(t *testing.T) {
	p, _ := healthyProbe(t)
	p.src = fakeSource{"YIBAN_ENV": "production", "YIBAN_HASH_PEPPER": testPepper, "YIBAN_CREDENTIAL_KEY": testKeyB64}
	p.openDB = func(context.Context, string, []byte) (dbHandle, error) {
		return nil, errors.New("dial tcp 203.0.113.9:5432: connect refused")
	}
	rep := runChecks(context.Background(), p)
	for _, r := range rep.rows {
		if strings.HasPrefix(r.name, "db.") && r.name != "db.dsn" {
			if !r.skip {
				t.Fatalf("%s: db.dsn failed, downstream must SKIP, got fail=%v", r.name, r.fail)
			}
			if !strings.Contains(r.detail+r.fix, "db.dsn") {
				t.Fatalf("%s: skip reason must name the failed precondition db.dsn", r.name)
			}
		}
	}
}

func TestDoctorFixTextCarriesRunnableCommand(t *testing.T) {
	// 判据「输出含修复命令」：抽查 pepper 的修复是一条可执行命令。
	p, _ := healthyProbe(t)
	p.src = fakeSource{"YIBAN_ENV": "production", "YIBAN_HASH_PEPPER": "short", "YIBAN_CREDENTIAL_KEY": testKeyB64}
	rep := runChecks(context.Background(), p)
	row := rowOf(t, rep, "env.pepper")
	if !strings.Contains(row.fix, "openssl rand") {
		t.Fatalf("env.pepper fix = %q, want an openssl command", row.fix)
	}
}

// 注册守卫的形态分级（8 组合）：off×公网=WARN（直挂与代理基址两路都咬）；
// off×回环=也 WARN——回环无法排除 Tunnel/反代前置，fail-closed；
// off×私网=仅提示不告警；on=不告警；注册关=不告警；坏配置=SKIP。
func TestDoctorRegistrationGuardCombinations(t *testing.T) {
	base := func(over map[string]string) fakeSource {
		src := fakeSource{
			"YIBAN_ENV":            "production",
			"YIBAN_HASH_PEPPER":    testPepper,
			"YIBAN_CREDENTIAL_KEY": testKeyB64,
			"YIBAN_DATABASE_URL":   "postgres://u:p@127.0.0.1:5432/db",
			"YIBAN_TZ":             "UTC",
			"YIBAN_HTTP_ADDR":      "127.0.0.1:0",
		}
		for k, v := range over {
			src[k] = v
		}
		return src
	}
	cases := []struct {
		name    string
		src     fakeSource
		enabled bool
		warn    bool
		skip    bool
		needles []string
	}{
		{"off×公网直挂", base(map[string]string{"YIBAN_HTTP_ADDR": "0.0.0.0:8080", "YIBAN_EDGE_MODE": "proxy-tls"}), true, true, false,
			[]string{"人机验证关闭", "YIBAN_TURNSTILE_MODE=on"}},
		{"off×代理基址公网", base(map[string]string{"YIBAN_PUBLIC_BASE_URL": "https://yiban.example.com"}), true, true, false,
			[]string{"可公网访问"}},
		{"off×回环→fail-closed 告警", base(nil), true, true, false,
			[]string{"回环监听", "Tunnel"}},
		{"off×回环+显式回环基址→仍告警", base(map[string]string{
			"YIBAN_PUBLIC_BASE_URL": "http://127.0.0.1:47183",
		}), true, true, false, []string{"无法排除"}},
		{"off×私网", base(map[string]string{"YIBAN_HTTP_ADDR": "10.8.0.5:8080", "YIBAN_EDGE_MODE": "vpn"}), true, false, false,
			[]string{"私网"}},
		{"on×公网", base(map[string]string{
			"YIBAN_HTTP_ADDR":          "0.0.0.0:8080",
			"YIBAN_EDGE_MODE":          "proxy-tls",
			"YIBAN_TURNSTILE_MODE":     "on",
			"YIBAN_TURNSTILE_SITE_KEY": "site-x",
			"YIBAN_TURNSTILE_SECRET":   "secret-x",
		}), true, false, false, []string{"已开人机验证"}},
		{"注册关闭×公网", base(map[string]string{"YIBAN_HTTP_ADDR": "0.0.0.0:8080", "YIBAN_EDGE_MODE": "proxy-tls"}), false, false, false,
			[]string{"未开启"}},
		{"坏配置→SKIP", base(map[string]string{"YIBAN_HASH_PEPPER": "short"}), true, false, true,
			[]string{"env.config"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, db := healthyProbe(t)
			p.src = tc.src
			if tc.enabled {
				db.rows["settings"] = 1
			} else {
				delete(db.rows, "settings")
			}
			rep := runChecks(context.Background(), p)
			row := rowOf(t, rep, "db.registration_guard")
			if tc.skip {
				if !row.skip || !strings.Contains(row.detail, tc.needles[0]) {
					t.Fatalf("want SKIP 点名 %q, got skip=%v detail=%q", tc.needles[0], row.skip, row.detail)
				}
				return
			}
			if row.skip {
				t.Fatalf("want 运行, got SKIP: %q", row.detail)
			}
			for _, needle := range tc.needles {
				if !strings.Contains(row.detail+row.fix, needle) {
					t.Fatalf("detail+fix = %q|%q, want 含 %q", row.detail, row.fix, needle)
				}
			}
			if row.warn != tc.warn {
				t.Fatalf("warn = %v, want %v (fail=%v detail=%q)", row.warn, tc.warn, row.fail, row.detail)
			}
			if row.fail {
				t.Fatalf("advisory 检查不得 FAIL: %q", row.detail)
			}
		})
	}
}

// 形态分类与边缘口径对齐：只认字面 localhost 与回环 IP 字面量；
// 空主机/unspecified/公网 IP/域名都算可公网；*.localhost 不算回环。
func TestDoctorListenerClassification(t *testing.T) {
	cases := []struct {
		host string
		want reachClass
	}{
		{"", reachPublic},
		{"localhost", reachLoopback},
		{"LOCALHOST.", reachLoopback},
		{"127.0.0.1", reachLoopback},
		{"::1", reachLoopback},
		{"0.0.0.0", reachPublic},
		{"::", reachPublic},
		{"203.0.113.7", reachPublic},
		{"yiban.example.com", reachPublic},
		{"app.localhost", reachPublic},
		{"10.8.0.5", reachPrivate},
		{"192.168.1.2", reachPrivate},
		{"169.254.9.9", reachPrivate},
		{"fc00::1", reachPrivate},
	}
	for _, tc := range cases {
		if got := classifyHost(tc.host); got != tc.want {
			t.Errorf("classifyHost(%q) = %d, want %d", tc.host, got, tc.want)
		}
	}
	if got := listenerBindHost("127.0.0.1:47183"); got != "127.0.0.1" {
		t.Fatalf("listenerBindHost 带端口 = %q", got)
	}
	if got := listenerBindHost(":8080"); got != "" {
		t.Fatalf("listenerBindHost 空主机 = %q, want 空串", got)
	}
	if got := baseURLHost("https://yiban.example.com:8443/reset"); got != "yiban.example.com" {
		t.Fatalf("baseURLHost = %q", got)
	}
	if got := baseURLHost("http://[::1]:47183"); got != "::1" {
		t.Fatalf("baseURLHost IPv6 = %q", got)
	}
}

// WARN 行渲染：[WARN] 标记、建议命令、汇总的警数独立计；不计败。
func TestDoctorWarnRowRenders(t *testing.T) {
	rep := report{rows: []checkRow{
		{name: "db.registration_guard", title: "公开注册人机验证告警", warn: true,
			detail: "公开注册已开启且人机验证关闭", fix: "配 YIBAN_TURNSTILE_MODE=on"},
		{name: "env.pepper", title: "pepper", detail: "ok"},
	}}
	out := rep.text()
	if !strings.Contains(out, "[WARN]") {
		t.Fatalf("缺 [WARN] 标记:\n%s", out)
	}
	if !strings.Contains(out, "建议: 配 YIBAN_TURNSTILE_MODE=on") {
		t.Fatalf("WARN 行缺建议:\n%s", out)
	}
	if !strings.Contains(out, "汇总：1 过 / 0 败 / 0 跳 / 1 警") {
		t.Fatalf("汇总未把警独立计数:\n%s", out)
	}
}

type nopCloser struct{}

func (nopCloser) Close() error { return nil }

// secretFragments 返回口令里所有 3 字符片段。
// 泄漏判据是「任何片段都不许出现」：只抹到第一个空格时，
// 尾部片段仍在输出里，单看整串会漏掉。
func secretFragments(secret string) []string {
	var out []string
	for _, word := range strings.Fields(secret) {
		for i := 0; i+3 <= len(word); i++ {
			out = append(out, word[i:i+3])
		}
	}
	return out
}

// TestRedactDSNRewritesEveryShape 钉住 DSN 打印时口令不泄漏。
// 六种形状：URI、URI 查询串、无 scheme 的 user:pass@host、keyword 无空格、
// = 两侧带空格、单引号含空白。输出不得含口令的任何片段。
func TestRedactDSNRewritesEveryShape(t *testing.T) {
	cases := []struct{ name, dsn, secret, keep string }{
		{"uri", "postgres://yiban:s3cr3tTail@db:5432/yiban", "s3cr3tTail", "db:5432/yiban"},
		{"uri-query", "postgres://db:5432/yiban?password=s3cr3tTail", "s3cr3tTail", "db:5432/yiban"},
		{"keyword", "host=db port=5432 user=yiban password=s3cr3tTail dbname=yiban", "s3cr3tTail", "dbname=yiban"},
		{"keyword-spaced", "host=db password = s3cr3tTail dbname=yiban", "s3cr3tTail", "dbname=yiban"},
		{"keyword-quoted", "host=db password='s3c r3t tail' dbname=yiban", "s3c r3t tail", "dbname=yiban"},
		{"bare", "yiban:s3cr3tTail@db:5432/yiban", "s3cr3tTail", "db:5432/yiban"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := redactDSN(tc.dsn)
			if strings.Contains(got, tc.secret) {
				t.Fatalf("redactDSN(%q) = %q：口令整串泄漏到输出", tc.dsn, got)
			}
			for _, frag := range secretFragments(tc.secret) {
				if strings.Contains(got, frag) {
					t.Fatalf("redactDSN(%q) = %q：口令片段 %q 残留（只抹到第一个空格）", tc.dsn, got, frag)
				}
			}
			if !strings.Contains(got, tc.keep) {
				t.Fatalf("redactDSN(%q) = %q：主机与库名必须保留，否则定位不了故障", tc.dsn, got)
			}
		})
	}
}

// TestRedactDSNKeepsSecretlessDSN 无口令的 DSN 原样返回。
func TestRedactDSNKeepsSecretlessDSN(t *testing.T) {
	for _, dsn := range []string{
		"postgres://db:5432/yiban",
		"host=db port=5432 dbname=yiban",
	} {
		if got := redactDSN(dsn); got != dsn {
			t.Fatalf("redactDSN(%q) = %q，want unchanged", dsn, got)
		}
	}
}

// 解析不了的 keyword DSN 必须失败关闭：不能因为词法放弃就把原文打出去。
func TestRedactDSNFailsClosedOnMalformedKeyword(t *testing.T) {
	for _, dsn := range []string{
		"host=db user=u password=s3cr3tTail dbname=yiban --prod",
		"host=db user=u password='s3c r3t' dbname=yiban #comment",
	} {
		got := redactDSN(dsn)
		if strings.Contains(got, "s3cr3t") || strings.Contains(got, "s3c") {
			t.Fatalf("redactDSN(%q) = %q：解析失败时口令泄漏", dsn, got)
		}
		if got != "<无法脱敏的 DSN>" {
			t.Fatalf("redactDSN(%q) = %q，want placeholder", dsn, got)
		}
	}
}

// TestDoctorOwnerChecksUseServiceUser 钉住属主与可写性按服务用户判。
// root 跑 doctor、属主是 yiban 是生产常态：不能因为 root 自己可写就报问题，
// 也不能把自己的可写性当成服务用户的可写性。
func TestDoctorOwnerChecksUseServiceUser(t *testing.T) {
	t.Run("root 跑，目录属主是服务用户", func(t *testing.T) {
		p, _ := healthyProbe(t)
		p.currentUser = func() (string, bool) { return "root", true }
		p.serviceUser = "yiban"
		p.dirStat = func(string) (dirInfo, bool) {
			return dirInfo{owner: "yiban", group: "yiban", perm: 0o700}, true
		}
		rep := runChecks(context.Background(), p)
		for _, name := range []string{"fs.photo_dir", "fs.photo_owner"} {
			if row := rowOf(t, rep, name); row.fail {
				t.Fatalf("%s 不得因 root 自己可写而 FAIL：%s", name, row.detail)
			}
		}
	})

	t.Run("目录属主是 postgres", func(t *testing.T) {
		p, _ := healthyProbe(t)
		p.currentUser = func() (string, bool) { return "root", true }
		p.serviceUser = "yiban"
		p.dirStat = func(string) (dirInfo, bool) {
			return dirInfo{owner: "postgres", group: "postgres", perm: 0o700}, true
		}
		rep := runChecks(context.Background(), p)
		for _, name := range []string{"fs.photo_dir", "fs.photo_owner"} {
			row := rowOf(t, rep, name)
			if !row.fail {
				t.Fatalf("%s 必须 FAIL（服务用户 yiban 不可写）: %s", name, row.detail)
			}
			if !strings.Contains(row.fix, "chown") {
				t.Fatalf("%s 的修复必须是 chown：%q", name, row.fix)
			}
		}
	})

	t.Run("组写位且服务用户在组内", func(t *testing.T) {
		p, _ := healthyProbe(t)
		p.currentUser = func() (string, bool) { return "root", true }
		p.serviceUser = "yiban"
		p.dirStat = func(string) (dirInfo, bool) {
			return dirInfo{owner: "root", group: "yiban", perm: 0o770}, true
		}
		rep := runChecks(context.Background(), p)
		if row := rowOf(t, rep, "fs.photo_dir"); row.fail {
			t.Fatalf("组写位有效时不得 FAIL：%s", row.detail)
		}
	})
}

// TestDoctorUnknownKeysUsesEmbeddedRegistry 钉住未登记键体检的名册来源。
// 名册随二进制嵌入：没有安装位文件可读，也没有 --registry 路径可指定。
func TestDoctorUnknownKeysUsesEmbeddedRegistry(t *testing.T) {
	p, _ := healthyProbe(t)
	p.src = fakeSource{
		"YIBAN_ENV":             "production",
		"YIBAN_HASH_PEPPER":     testPepper,
		"YIBAN_CREDENTIAL_KEY":  testKeyB64,
		"YIBAN_DATABASE_URL":    "postgres://u:p@127.0.0.1:5432/db",
		"YIBAN_NOT_A_REAL_KEY":  "x",
		"YIBAN_MAIL_ENABLE_OLD": "1",
	}
	row := rowOf(t, runChecks(context.Background(), p), "env.unknown_keys")
	if !row.fail {
		t.Fatalf("未登记键必须 FAIL, got detail=%q", row.detail)
	}
	for _, key := range []string{"YIBAN_NOT_A_REAL_KEY", "YIBAN_MAIL_ENABLE_OLD"} {
		if !strings.Contains(row.detail, key) {
			t.Fatalf("FAIL 文案没有点名 %s: %s", key, row.detail)
		}
	}
	// 全部登记时不 FAIL。
	p.src = fakeSource{
		"YIBAN_ENV":            "production",
		"YIBAN_HASH_PEPPER":    testPepper,
		"YIBAN_CREDENTIAL_KEY": testKeyB64,
		"YIBAN_DATABASE_URL":   "postgres://u:p@127.0.0.1:5432/db",
	}
	if row := rowOf(t, runChecks(context.Background(), p), "env.unknown_keys"); row.fail {
		t.Fatalf("全部键已登记时不得 FAIL: %s", row.detail)
	}

	// scope=cli 的键按全集校验放行：doctor 误报会诱导运维删掉 backup 口令，
	// 退回明文备份。它们不进设置页（scope 门在 assembly），但也不算未登记。
	p.src = fakeSource{
		"YIBAN_ENV":                 "production",
		"YIBAN_HASH_PEPPER":         testPepper,
		"YIBAN_CREDENTIAL_KEY":      testKeyB64,
		"YIBAN_DATABASE_URL":        "postgres://u:p@127.0.0.1:5432/db",
		"YIBAN_BACKUP_PASSPHRASE":   "e2e-passphrase",
		"YIBAN_LEGACY_ACCOUNTS_KEY": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	}
	if row := rowOf(t, runChecks(context.Background(), p), "env.unknown_keys"); row.fail {
		t.Fatalf("scope=cli 的键不得判未登记（会诱导删除 backup 口令）: %s", row.detail)
	}
}

// TestServiceUserDefaultFollowsSystemdUnit 钉住服务用户缺省判据。
// 有 systemd 单元 ⇒ 服务以 User=yiban 运行；无单元 ⇒ 本进程就是服务身份
// （容器与前台运行都走这条），属主判据必须按当前用户判。
func TestServiceUserDefaultFollowsSystemdUnit(t *testing.T) {
	origUnit, origUser := unitFileExists, currentUserLookup
	t.Cleanup(func() { unitFileExists, currentUserLookup = origUnit, origUser })
	currentUserLookup = func() (string, bool) { return "nonroot", true }

	unitFileExists = func(string) bool { return false }
	if got := defaultServiceUserResolved(); got != "nonroot" {
		t.Fatalf("无 systemd 单元时缺省服务用户 = %q，want 当前用户 nonroot", got)
	}

	unitFileExists = func(string) bool { return true }
	if got := defaultServiceUserResolved(); got != defaultServiceUser {
		t.Fatalf("有 systemd 单元时缺省服务用户 = %q，want %q", got, defaultServiceUser)
	}

	// 拿不到当前用户名时回退到单元口径：宁可按 yiban 报，也不静默放宽。
	unitFileExists = func(string) bool { return false }
	currentUserLookup = func() (string, bool) { return "", false }
	if got := defaultServiceUserResolved(); got != defaultServiceUser {
		t.Fatalf("拿不到当前用户时缺省服务用户 = %q，want %q", got, defaultServiceUser)
	}
}

// TestRunDoctorResolvesServiceUserDefault 钉住 runDoctor 的缺省真的经判据解析。
// 只测纯函数会漏掉「入口写死 yiban」的回归：容器里那会把无害故障报成 FAIL。
func TestRunDoctorResolvesServiceUserDefault(t *testing.T) {
	me, ok := currentUserName()
	if !ok {
		t.Skip("SKIP: 当前平台拿不到用户名，服务用户缺省无法观察")
	}
	dir := t.TempDir()
	origUnit, origUser := unitFileExists, currentUserLookup
	t.Cleanup(func() { unitFileExists, currentUserLookup = origUnit, origUser })
	currentUserLookup = func() (string, bool) { return me, true }

	photoDirLine := func() string {
		t.Helper()
		var out strings.Builder
		runDoctor([]string{"--photo-dir", dir}, &out, io.Discard)
		for _, line := range strings.Split(out.String(), "\n") {
			if strings.Contains(line, "fs.photo_dir") {
				return line
			}
		}
		t.Fatalf("doctor 输出缺 fs.photo_dir:\n%s", out.String())
		return ""
	}

	t.Run("无 systemd 单元取当前用户", func(t *testing.T) {
		unitFileExists = func(string) bool { return false }
		if line := photoDirLine(); !strings.Contains(line, "服务用户 "+me) {
			t.Fatalf("没有 systemd 单元时服务用户必须是当前用户 %q：%s", me, line)
		}
	})
	t.Run("有 systemd 单元仍按 yiban", func(t *testing.T) {
		unitFileExists = func(string) bool { return true }
		if line := photoDirLine(); !strings.Contains(line, "服务用户 "+defaultServiceUser) {
			t.Fatalf("有 systemd 单元时服务用户必须是 %q：%s", defaultServiceUser, line)
		}
	})
}

// TestDoctorContainerPhotoFixUsesHostCommand 钉住容器内的修复提示。
// distroless 没有 shell 与 chown：容器内打印 `chown yiban` 等于给一条
// 不可执行的命令。修复必须在宿主机执行，或指向镜像预建的属主。
func TestDoctorContainerPhotoFixUsesHostCommand(t *testing.T) {
	p, _ := healthyProbe(t)
	p.containerized = true
	p.currentUser = func() (string, bool) { return "root", true }
	p.serviceUser = "nonroot"
	p.dirStat = func(string) (dirInfo, bool) {
		return dirInfo{owner: "root", group: "root", perm: 0o700}, true
	}
	rep := runChecks(context.Background(), p)
	for _, name := range []string{"fs.photo_dir", "fs.photo_owner"} {
		row := rowOf(t, rep, name)
		if !row.fail {
			t.Fatalf("%s 必须 FAIL（属主 root，服务用户 nonroot 不可写）: %s", name, row.detail)
		}
		for _, bad := range []string{"chown -R nonroot", "chown nonroot", "chown yiban"} {
			if strings.Contains(row.fix, bad) {
				t.Fatalf("%s 给了容器内不可执行的修复 %q：%q", name, bad, row.fix)
			}
		}
		if !strings.Contains(row.fix, "宿主机") || !strings.Contains(row.fix, "docker run") {
			t.Fatalf("%s 的修复必须在宿主机执行：%q", name, row.fix)
		}
	}
}

// TestDoctorEnvConfigNamesMissingDSN 钉住无库启动判据在体检里的可见性。
// production 缺 YIBAN_DATABASE_URL 必须 FAIL，且修复文案给的是 server.env 的写法。
func TestDoctorEnvConfigNamesMissingDSN(t *testing.T) {
	p, _ := healthyProbe(t)
	p.src = fakeSource{
		"YIBAN_ENV":            "production",
		"YIBAN_HASH_PEPPER":    testPepper,
		"YIBAN_CREDENTIAL_KEY": testKeyB64,
	}
	row := rowOf(t, runChecks(context.Background(), p), "env.config")
	if !row.fail {
		t.Fatalf("production 缺 DSN 必须 FAIL: %q", row.detail)
	}
	if !strings.Contains(row.detail, "YIBAN_DATABASE_URL") {
		t.Fatalf("detail 没有点名 YIBAN_DATABASE_URL: %s", row.detail)
	}
	if !strings.Contains(row.fix, "/etc/yiban/server.env") {
		t.Fatalf("fix 没有指向 /etc/yiban/server.env: %s", row.fix)
	}
}
