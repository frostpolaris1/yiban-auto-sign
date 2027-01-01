package config

import (
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	corecapacity "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/capacity"
	coremail "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/mail"
)

type mapSource map[string]string

func (m mapSource) Lookup(key string) (string, bool) {
	v, ok := m[key]
	return v, ok
}

const (
	// validPepper 是 32 字符的合法 pepper。
	validPepper = "0123456789abcdef0123456789abcdef"
	// validCredentialKey 是 32 字节钥的 base64 文本。
	validCredentialKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	// longCredentialKey 解码后 33 字节，比 AES-256 的键长多一字节。
	longCredentialKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWZY"
)

// baseSource 是只含三个必填项与「允许无库」的最小开发环境。
// 无库启动必须显式（YIBAN_ALLOW_NO_DB=1）：生产用例要把它删掉并给 DSN。
func baseSource() mapSource {
	return mapSource{
		"YIBAN_ENV":            "development",
		"YIBAN_HASH_PEPPER":    validPepper,
		"YIBAN_CREDENTIAL_KEY": validCredentialKey,
		"YIBAN_ALLOW_NO_DB":    "1",
	}
}

// productionSource 是 production 的最小合法环境：有 DSN，无无库逃生口。
func productionSource() mapSource {
	src := baseSource()
	src["YIBAN_ENV"] = "production"
	src["YIBAN_DATABASE_URL"] = "postgres://yiban@127.0.0.1:5432/yiban"
	delete(src, "YIBAN_ALLOW_NO_DB")
	return src
}

func TestLoadFromRequiresEnv(t *testing.T) {
	for _, src := range []mapSource{{}, {"YIBAN_ENV": ""}, {"YIBAN_ENV": "   "}} {
		if _, err := LoadFrom(src); err == nil {
			t.Fatalf("source %#v must be rejected", src)
		}
	}
}

func TestLoadFromDefaults(t *testing.T) {
	cfg, err := LoadFrom(baseSource())
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if cfg.Env != "development" || cfg.HTTPAddr != DefaultHTTPAddr || cfg.Timezone != "Asia/Shanghai" {
		t.Fatalf("unexpected defaults: %#v", cfg)
	}
	if cfg.DatabaseURL != "" {
		t.Fatalf("DatabaseURL = %q, want empty", cfg.DatabaseURL)
	}
	if !cfg.InsecureCookies {
		t.Fatal("development must default to insecure cookies")
	}
}

func TestLoadFromOverrides(t *testing.T) {
	src := productionSource()
	src["YIBAN_HTTP_ADDR"] = "127.0.0.1:8080"
	src["YIBAN_DATABASE_URL"] = "  postgres://x  "
	src["YIBAN_TZ"] = "UTC"
	cfg, err := LoadFrom(src)
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if cfg.Env != "production" || cfg.HTTPAddr != "127.0.0.1:8080" ||
		cfg.DatabaseURL != "postgres://x" || cfg.Timezone != "UTC" {
		t.Fatalf("unexpected overrides: %#v", cfg)
	}
}

func TestLoadFromEdgeMode(t *testing.T) {
	src := productionSource()
	cfg, err := LoadFrom(src)
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if cfg.EdgeMode != "auto" {
		t.Fatalf("缺省 EdgeMode = %q, want auto", cfg.EdgeMode)
	}

	src["YIBAN_EDGE_MODE"] = " Proxy-TLS "
	cfg, err = LoadFrom(src)
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if cfg.EdgeMode != "proxy-tls" {
		t.Fatalf("EdgeMode = %q, want proxy-tls", cfg.EdgeMode)
	}

	src["YIBAN_EDGE_MODE"] = "trust-me"
	if _, err := LoadFrom(src); err == nil || !strings.Contains(err.Error(), "YIBAN_EDGE_MODE must be one of") {
		t.Fatalf("未知形态必须拒绝, got %v", err)
	}
}

// TestEdgeModeRefusesPublicPlaintext 钉住启动期 fail-closed：
// 非回环监听未声明前置形态即拒绝；回环监听不受形态限制。
func TestEdgeModeRefusesPublicPlaintext(t *testing.T) {
	cases := []struct {
		name    string
		env     string
		addr    string
		mode    string
		wantErr bool
	}{
		{"loopback-auto", "production", "127.0.0.1:47183", "", false},
		{"loopback-plain-production", "production", "127.0.0.1:47183", "plain-http-dev", false},
		{"public-auto", "production", "0.0.0.0:8080", "auto", true},
		{"public-undeclared", "development", "0.0.0.0:8080", "", true},
		{"public-proxy-tls", "production", "0.0.0.0:8080", "proxy-tls", false},
		{"public-tunnel", "production", "0.0.0.0:8080", "tunnel", false},
		{"public-vpn", "production", "0.0.0.0:8080", "vpn", false},
		{"public-plain-development", "development", "0.0.0.0:8080", "plain-http-dev", false},
		{"public-plain-test", "test", "0.0.0.0:8080", "plain-http-dev", false},
		{"public-plain-production", "production", "0.0.0.0:8080", "plain-http-dev", true},
		{"public-plain-staging", "staging", "0.0.0.0:8080", "plain-http-dev", true},
		{"public-mode-loopback", "production", "0.0.0.0:8080", "loopback", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := baseSource()
			src["YIBAN_ENV"] = tc.env
			src["YIBAN_HTTP_ADDR"] = tc.addr
			if tc.mode != "" {
				src["YIBAN_EDGE_MODE"] = tc.mode
			}
			if tc.env == "production" {
				src["YIBAN_DATABASE_URL"] = "postgres://yiban@127.0.0.1:5432/yiban"
				delete(src, "YIBAN_ALLOW_NO_DB")
			}
			_, err := LoadFrom(src)
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "YIBAN_EDGE_MODE") {
					t.Fatalf("want refusal naming YIBAN_EDGE_MODE, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("want accept, got %v", err)
			}
		})
	}
}

func TestLoadFromSubmitReconcileCooldown(t *testing.T) {
	src := baseSource()
	cfg, err := LoadFrom(src)
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	wantDefault := time.Duration(DefaultSubmitReconcileCooldownSec) * time.Second
	if cfg.SubmitReconcileCooldown != wantDefault {
		t.Fatalf("SubmitReconcileCooldown default = %v, want %v", cfg.SubmitReconcileCooldown, wantDefault)
	}
	src["YIBAN_TASK_SUBMIT_RECONCILE_COOLDOWN_SEC"] = "0"
	cfg, err = LoadFrom(src)
	if err != nil {
		t.Fatalf("LoadFrom zero: %v", err)
	}
	if cfg.SubmitReconcileCooldown != 0 {
		t.Fatalf("SubmitReconcileCooldown zero = %v, want 0", cfg.SubmitReconcileCooldown)
	}
	src["YIBAN_TASK_SUBMIT_RECONCILE_COOLDOWN_SEC"] = "3601"
	if _, err := LoadFrom(src); err == nil {
		t.Fatal("cooldown above domain must be rejected")
	}
}

func TestLoadFromAttemptBudgetMustBeLessThanLease(t *testing.T) {
	src := baseSource()
	src["YIBAN_TASK_LEASE_SEC"] = "120"

	src["YIBAN_ATTEMPT_BUDGET_SEC"] = "120"
	if _, err := LoadFrom(src); err == nil || !strings.Contains(err.Error(), "must be less than") {
		t.Fatalf("budget == lease 必须拒绝, got %v", err)
	}

	src["YIBAN_ATTEMPT_BUDGET_SEC"] = "119"
	cfg, err := LoadFrom(src)
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if cfg.AttemptBudget != 119*time.Second {
		t.Fatalf("AttemptBudget = %v, want 119s", cfg.AttemptBudget)
	}

	src["YIBAN_ATTEMPT_BUDGET_SEC"] = "0"
	cfg, err = LoadFrom(src)
	if err != nil {
		t.Fatalf("LoadFrom(0): %v", err)
	}
	if cfg.AttemptBudget != 0 {
		t.Fatalf("AttemptBudget = %v, want 0（派生交给装配层）", cfg.AttemptBudget)
	}
}

func TestLoadFromNil(t *testing.T) {
	if _, err := LoadFrom(nil); err == nil {
		t.Fatal("LoadFrom(nil) must fail")
	}
}

func TestLoadFromRejectsUnknownEnv(t *testing.T) {
	for _, env := range []string{"prod", "Production", "dev"} {
		if _, err := LoadFrom(mapSource{"YIBAN_ENV": env}); err == nil {
			t.Fatalf("env %q must be rejected", env)
		}
	}
}

func TestInsecureCookiesFollowEnv(t *testing.T) {
	cases := []struct {
		env  string
		want bool
	}{
		{"development", true},
		{"test", true},
		{"staging", false},
		{"production", false},
	}
	for _, tc := range cases {
		src := baseSource()
		src["YIBAN_ENV"] = tc.env
		if tc.env == "production" {
			src["YIBAN_DATABASE_URL"] = "postgres://yiban@127.0.0.1:5432/yiban"
			delete(src, "YIBAN_ALLOW_NO_DB")
		}
		cfg, err := LoadFrom(src)
		if err != nil {
			t.Fatalf("%s: %v", tc.env, err)
		}
		if cfg.InsecureCookies != tc.want {
			t.Fatalf("%s: InsecureCookies = %v, want %v", tc.env, cfg.InsecureCookies, tc.want)
		}
	}
}

func TestInsecureCookiesOverride(t *testing.T) {
	src := baseSource()
	src["YIBAN_ENV"] = "staging"
	src["YIBAN_INSECURE_COOKIES"] = "1"
	cfg, err := LoadFrom(src)
	if err != nil {
		t.Fatalf("staging override: %v", err)
	}
	if !cfg.InsecureCookies {
		t.Fatal("override was ignored")
	}

	prod := productionSource()
	prod["YIBAN_INSECURE_COOKIES"] = "1"
	if _, err := LoadFrom(prod); err == nil {
		t.Fatal("production must refuse insecure cookies")
	}

	bad := baseSource()
	bad["YIBAN_INSECURE_COOKIES"] = "maybe"
	if _, err := LoadFrom(bad); err == nil {
		t.Fatal("non-boolean flag must be rejected")
	}
}

func TestLoadFromRequiresHashPepper(t *testing.T) {
	for name, src := range map[string]mapSource{
		"missing":   {"YIBAN_ENV": "development", "YIBAN_CREDENTIAL_KEY": validCredentialKey},
		"empty":     {"YIBAN_ENV": "development", "YIBAN_HASH_PEPPER": "  ", "YIBAN_CREDENTIAL_KEY": validCredentialKey},
		"too short": {"YIBAN_ENV": "development", "YIBAN_HASH_PEPPER": "short", "YIBAN_CREDENTIAL_KEY": validCredentialKey},
	} {
		if _, err := LoadFrom(src); err == nil {
			t.Fatalf("%s pepper must be rejected", name)
		}
	}
	cfg, err := LoadFrom(baseSource())
	if err != nil {
		t.Fatalf("valid pepper: %v", err)
	}
	if string(cfg.HashPepper) != validPepper {
		t.Fatalf("pepper = %q", cfg.HashPepper)
	}
	// 首尾空白是输入事故，不是熵：
	// 存储值取裁剪后的形式，与 DatabaseURL 的约定一致。
	padded := baseSource()
	padded["YIBAN_HASH_PEPPER"] = "  0123456789abcdef  "
	cfg, err = LoadFrom(padded)
	if err != nil {
		t.Fatalf("padded pepper: %v", err)
	}
	if len(cfg.HashPepper) != 16 || string(cfg.HashPepper) != "0123456789abcdef" {
		t.Fatalf("padded pepper stored %q", cfg.HashPepper)
	}
}

// TestLoadFromCredentialKeyIsBase64Of32Bytes 钉住凭据钥的形状。
//
// 凭据钥独立于 pepper：轮换 pepper 只让摘要与审计链失效，
// 不能让凭据永久不可解密。
// 形状错即启动错误：短钥进 AES-256-GCM 会直接报错，
// 长度对但内容错的钥会静默加密出无法解密的行。
func TestLoadFromCredentialKeyIsBase64Of32Bytes(t *testing.T) {
	for name, key := range map[string]string{
		"missing":        "",
		"blank":          "   ",
		"not base64":     "not base64!",
		"too short":      base64.StdEncoding.EncodeToString([]byte("short")),
		"too long":       longCredentialKey,
		"pepper literal": validPepper,
	} {
		src := baseSource()
		if key == "" {
			delete(src, "YIBAN_CREDENTIAL_KEY")
		} else {
			src["YIBAN_CREDENTIAL_KEY"] = key
		}
		if _, err := LoadFrom(src); err == nil {
			t.Fatalf("%s credential key must be rejected", name)
		}
	}

	cfg, err := LoadFrom(baseSource())
	if err != nil {
		t.Fatalf("valid credential key: %v", err)
	}
	if len(cfg.CredentialKey) != 32 {
		t.Fatalf("credential key length = %d, want 32", len(cfg.CredentialKey))
	}
	if got := base64.StdEncoding.EncodeToString(cfg.CredentialKey); got != validCredentialKey {
		t.Fatalf("credential key = %q, want the decoded input", got)
	}
}

// 调度参数：缺省值来自名册；越界或形状错即启动错误。
func TestScheduleConfigDefaultsAndBounds(t *testing.T) {
	cfg, err := LoadFrom(baseSource())
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if cfg.Workers != 4 || cfg.AvgAttempt.Seconds() != 3 || cfg.EgressRate != 1.0 {
		t.Fatalf("调度缺省 = workers %d avg %v rate %v", cfg.Workers, cfg.AvgAttempt, cfg.EgressRate)
	}
	if cfg.EdgeFront.Seconds() != 60 || cfg.EdgeBack.Seconds() != 60 {
		t.Fatalf("边缘缺省 = front %v back %v", cfg.EdgeFront, cfg.EdgeBack)
	}
	if cfg.AllowTimePref || cfg.TimePrefCooldown.Seconds() != 30 {
		t.Fatalf("自选缺省 = allow %v cooldown %v", cfg.AllowTimePref, cfg.TimePrefCooldown)
	}
	if cfg.PhotoDir != "data/photos" {
		t.Fatalf("PhotoDir = %q, want data/photos", cfg.PhotoDir)
	}

	src := baseSource()
	src["YIBAN_WORKERS"] = "8"
	src["YIBAN_AVG_ATTEMPT_SEC"] = "5"
	src["YIBAN_EGRESS_RATE"] = "1.5"
	src["YIBAN_WINDOW_EDGE_FRONT_SEC"] = "30"
	src["YIBAN_WINDOW_EDGE_BACK_SEC"] = "0"
	src["YIBAN_ALLOW_TIME_PREF"] = "true"
	src["YIBAN_TIME_PREF_COOLDOWN_SEC"] = "60"
	src["YIBAN_PHOTO_DIR"] = "var/photos"
	cfg, err = LoadFrom(src)
	if err != nil {
		t.Fatalf("LoadFrom overrides: %v", err)
	}
	if cfg.Workers != 8 || cfg.AvgAttempt.Seconds() != 5 || cfg.EgressRate != 1.5 ||
		cfg.EdgeFront.Seconds() != 30 || cfg.EdgeBack != 0 ||
		!cfg.AllowTimePref || cfg.TimePrefCooldown.Seconds() != 60 ||
		cfg.PhotoDir != "var/photos" {
		t.Fatalf("覆盖值未生效: %#v", cfg)
	}

	bad := []struct {
		key, value string
	}{
		{"YIBAN_WORKERS", "0"},
		{"YIBAN_WORKERS", "65"},
		{"YIBAN_WORKERS", "many"},
		{"YIBAN_AVG_ATTEMPT_SEC", "0"},
		{"YIBAN_AVG_ATTEMPT_SEC", "301"},
		{"YIBAN_EGRESS_RATE", "0.1"},
		{"YIBAN_EGRESS_RATE", "4.1"},
		{"YIBAN_EGRESS_RATE", "fast"},
		{"YIBAN_WINDOW_EDGE_FRONT_SEC", "301"},
		{"YIBAN_WINDOW_EDGE_BACK_SEC", "-1"},
		{"YIBAN_ALLOW_TIME_PREF", "yes"},
		{"YIBAN_TIME_PREF_COOLDOWN_SEC", "3601"},
		{"YIBAN_PHOTO_DIR", "   "},
	}
	for _, c := range bad {
		src := baseSource()
		src[c.key] = c.value
		if _, err := LoadFrom(src); err == nil {
			t.Fatalf("%s=%q 必须被拒绝", c.key, c.value)
		}
	}
}

// 显式 YIBAN_WORKERS=1 仍生效：改缺省不吞掉运维的显式收紧。
func TestWorkersExplicitOneIsHonored(t *testing.T) {
	src := baseSource()
	src["YIBAN_WORKERS"] = "1"
	cfg, err := LoadFrom(src)
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if cfg.Workers != 1 {
		t.Fatalf("Workers = %d, want explicit 1", cfg.Workers)
	}
}

// 照片裁切缺省关闭；显式开启才生效。开启与否由装配方按该键决定。
func TestPhotoCropDefaultsOffAndExplicitEnable(t *testing.T) {
	cfg, err := LoadFrom(baseSource())
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if cfg.PhotoCrop {
		t.Fatalf("PhotoCrop = true, want 缺省 false")
	}

	src := baseSource()
	src["YIBAN_PHOTO_CROP_ENABLE"] = "1"
	cfg, err = LoadFrom(src)
	if err != nil {
		t.Fatalf("LoadFrom enabled: %v", err)
	}
	if !cfg.PhotoCrop {
		t.Fatalf("PhotoCrop = false, want true")
	}
}

// TestWorkersCapMatchesCapacity 钉住配置上限与容量建议上限同值：
// 建议值超过配置上限时不可应用，两处 64 漂移会让建议变成不可执行的数字。
func TestWorkersCapMatchesCapacity(t *testing.T) {
	if keyWorkers.max != corecapacity.MaxWorkers {
		t.Fatalf("YIBAN_WORKERS 上限 = %d, capacity.MaxWorkers = %d",
			keyWorkers.max, corecapacity.MaxWorkers)
	}
}

// TestRegistryDomainMatchesCodeBounds 钉住名册域与代码边界同源。
// 名册是配置的唯一定义点：域与 getInt 的上下界漂移时，
// doctor 的 env.unknown_keys/域校验与启动校验会给出两套答案。
func TestRegistryDomainMatchesCodeBounds(t *testing.T) {
	var reg map[string]json.RawMessage
	if err := json.Unmarshal(RegistryJSON(), &reg); err != nil {
		t.Fatalf("parse registry: %v", err)
	}
	raw, ok := reg["YIBAN_TIME_PREF_COOLDOWN_SEC"]
	if !ok {
		t.Fatal("名册缺 YIBAN_TIME_PREF_COOLDOWN_SEC")
	}
	var spec struct {
		Domain []int `json:"domain"`
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatalf("parse registry entry: %v", err)
	}
	if len(spec.Domain) != 2 || spec.Domain[0] != 0 || spec.Domain[1] != 3600 {
		t.Fatalf("名册域 = %v，want [0 3600]（与 config.go 的 getInt 上下界一致）", spec.Domain)
	}

	// 两端必须接受，越界一档必须拒绝：域的实际判别力。
	for _, value := range []string{"0", "3600"} {
		src := baseSource()
		src["YIBAN_TIME_PREF_COOLDOWN_SEC"] = value
		cfg, err := LoadFrom(src)
		if err != nil {
			t.Fatalf("冷却 %s 在域内必须接受: %v", value, err)
		}
		want, _ := strconv.Atoi(value)
		if got := int(cfg.TimePrefCooldown.Seconds()); got != want {
			t.Fatalf("冷却 = %v 秒，want %s", got, value)
		}
	}
	src := baseSource()
	src["YIBAN_TIME_PREF_COOLDOWN_SEC"] = "3601"
	if _, err := LoadFrom(src); err == nil {
		t.Fatal("3601 越界必须拒绝")
	}
}

// 邮件投递面的缺省值：关闭投递、465 隐式 TLS、本机基址。
// 阈值与缺省的唯一定义点是 server/internal/configdata/registry.json；本测试钉住代码侧口径。
func TestMailConfigDefaults(t *testing.T) {
	cfg, err := LoadFrom(baseSource())
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if cfg.ResetMailEnabled {
		t.Fatal("重置邮件投递缺省必须关闭")
	}
	if cfg.MailHost != "smtp.qq.com" || cfg.MailPort != 465 {
		t.Fatalf("SMTP 缺省 = %s:%d, want smtp.qq.com:465", cfg.MailHost, cfg.MailPort)
	}
	if cfg.MailTLSMode != "auto" {
		t.Fatalf("TLS 模式缺省 = %q, want auto", cfg.MailTLSMode)
	}
	if cfg.PublicBaseURL != DefaultPublicBaseURL {
		t.Fatalf("PublicBaseURL = %q, want %q", cfg.PublicBaseURL, DefaultPublicBaseURL)
	}
}

// 打开重置邮件但缺发件账号：启动即失败，不留下永远发不出信的进程。
func TestResetMailRejectsIncompleteEnable(t *testing.T) {
	src := resetMailSource()
	src["YIBAN_MAIL_USER"] = ""
	_, err := LoadFrom(src)
	if err == nil {
		t.Fatal("YIBAN_RESET_MAIL_ENABLE=true 但缺 USER/PASS 必须被拒绝")
	}
	if !strings.Contains(err.Error(), "YIBAN_RESET_MAIL_ENABLE") {
		t.Fatalf("错误信息没有点名 YIBAN_RESET_MAIL_ENABLE: %v", err)
	}
	src["YIBAN_MAIL_USER"] = "sender@example.test"
	delete(src, "YIBAN_MAIL_PASS")
	if _, err := LoadFrom(src); err == nil {
		t.Fatal("只有 USER 没有 PASS 必须被拒绝")
	}
	src["YIBAN_MAIL_PASS"] = "secret"
	if _, err := LoadFrom(src); err != nil {
		t.Fatalf("完整配置必须接受: %v", err)
	}
}

// resetMailSource 是 Go 侧重置邮件全开的完整环境：新开关、凭据、公网基址。
func resetMailSource() mapSource {
	src := baseSource()
	src["YIBAN_RESET_MAIL_ENABLE"] = "true"
	src["YIBAN_MAIL_USER"] = "sender@example.test"
	src["YIBAN_MAIL_PASS"] = "secret"
	src["YIBAN_PUBLIC_BASE_URL"] = "https://app.example.test"
	return src
}

// 打开重置邮件时，重置链接基址必须显式指向非回环地址。
//
// 四条判据对应四种部署动作：
//  1. 启用但没设基址：缺省值把链接指向收件人自己的 127.0.0.1。
//  2. 启用但显式设了回环地址：同样是死链。
//  3. 启用且设了公网地址：可用。
//  4. 没启用重置邮件：缺省基址无害，启动通过。
func TestResetMailRequiresPublicBaseURL(t *testing.T) {
	// 1. 未设基址：启动失败，错误点名字段与当前值。
	src := resetMailSource()
	delete(src, "YIBAN_PUBLIC_BASE_URL")
	_, err := LoadFrom(src)
	if err == nil {
		t.Fatal("启用重置邮件但未设 YIBAN_PUBLIC_BASE_URL 必须启动失败")
	}
	if !strings.Contains(err.Error(), "YIBAN_PUBLIC_BASE_URL") {
		t.Fatalf("错误信息没有点名 YIBAN_PUBLIC_BASE_URL: %v", err)
	}
	if !strings.Contains(err.Error(), DefaultPublicBaseURL) {
		t.Fatalf("错误信息没有给出当前值 %q: %v", DefaultPublicBaseURL, err)
	}

	// 2. 显式设成回环（IPv4 字面量、localhost、IPv6 回环、未指定地址）：启动失败。
	for _, base := range []string{
		"http://127.0.0.1:47183",
		"http://localhost:47183",
		"http://LOCALHOST.:47183",
		"http://127.0.0.2:47183",
		"http://[::1]:47183",
		"http://0.0.0.0:47183",
	} {
		src := resetMailSource()
		src["YIBAN_PUBLIC_BASE_URL"] = base
		if _, err := LoadFrom(src); err == nil {
			t.Fatalf("启用重置邮件时回环基址 %q 必须被拒绝", base)
		}
	}

	// 3. 公网地址：通过，且保留归一后的值。
	cfg, err := LoadFrom(resetMailSource())
	if err != nil {
		t.Fatalf("启用重置邮件时公网基址必须接受: %v", err)
	}
	if cfg.PublicBaseURL != "https://app.example.test" {
		t.Fatalf("PublicBaseURL = %q", cfg.PublicBaseURL)
	}

	// 4. 未启用重置邮件：缺省回环基址不拦启动。
	if _, err := LoadFrom(baseSource()); err != nil {
		t.Fatalf("未启用重置邮件时缺省基址必须接受: %v", err)
	}
}

// 旧通知键 YIBAN_MAIL_ENABLE 不得管 Go 侧启动判定。
//
// 只用它开过通知邮件的老部署不带 YIBAN_PUBLIC_BASE_URL：
// 若 Go 侧读它，升级后每次启动都失败，进程进崩溃循环。
// 断言用户可见结果：老部署原样升级，进程正常启动，重置邮件保持关闭。
func TestNotifyMailSwitchDoesNotGateGoStartup(t *testing.T) {
	for _, on := range []string{"true", "1"} {
		src := baseSource()
		src["YIBAN_MAIL_ENABLE"] = on
		src["YIBAN_MAIL_USER"] = "sender@example.test"
		src["YIBAN_MAIL_PASS"] = "secret"
		cfg, err := LoadFrom(src)
		if err != nil {
			t.Fatalf("YIBAN_MAIL_ENABLE=%s 的老部署必须正常启动: %v", on, err)
		}
		if cfg.ResetMailEnabled {
			t.Fatalf("YIBAN_MAIL_ENABLE=%s 不得打开 Go 侧重置邮件开关", on)
		}
	}
}

// 私网基址不是死链：同一局域网的用户能打开，故不拦。
func TestResetMailAcceptsPrivateBaseURL(t *testing.T) {
	src := resetMailSource()
	src["YIBAN_PUBLIC_BASE_URL"] = "http://192.168.1.10:47183"
	cfg, err := LoadFrom(src)
	if err != nil {
		t.Fatalf("私网基址必须接受: %v", err)
	}
	if cfg.PublicBaseURL != "http://192.168.1.10:47183" {
		t.Fatalf("PublicBaseURL = %q", cfg.PublicBaseURL)
	}
}

// TLS 模式是闭集：拼写错误不得静默落成别的模式。
// 闭集的唯一定义点是 core/mail；本测试从那里取词表，不认识第二份清单。
func TestMailTLSModeIsClosedSet(t *testing.T) {
	for _, mode := range coremail.TLSModes() {
		src := baseSource()
		src["YIBAN_MAIL_TLS_MODE"] = mode
		cfg, err := LoadFrom(src)
		if err != nil {
			t.Fatalf("%s 必须被接受: %v", mode, err)
		}
		if cfg.MailTLSMode != mode {
			t.Fatalf("TLS 模式 = %q, want %q", cfg.MailTLSMode, mode)
		}
	}
	src := baseSource()
	src["YIBAN_MAIL_TLS_MODE"] = "ssl"
	if _, err := LoadFrom(src); err == nil {
		t.Fatal("未知 TLS 模式必须被拒绝")
	}
}

// 重置链接基址必须是绝对 http(s) URL；尾部斜杠归一。
func TestPublicBaseURLValidation(t *testing.T) {
	src := baseSource()
	src["YIBAN_PUBLIC_BASE_URL"] = "https://app.example.test/"
	cfg, err := LoadFrom(src)
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if cfg.PublicBaseURL != "https://app.example.test" {
		t.Fatalf("PublicBaseURL = %q, want 去掉尾斜杠", cfg.PublicBaseURL)
	}
	for _, bad := range []string{
		"app.example.test", "ftp://app.example.test", "https://", "javascript:alert(1)",
		"https://user:pass@app.example.test",
	} {
		src := baseSource()
		src["YIBAN_PUBLIC_BASE_URL"] = bad
		if _, err := LoadFrom(src); err == nil {
			t.Fatalf("非法基址 %q 必须被拒绝", bad)
		}
	}
}

// TestDatabasePresenceIsExplicit 钉住「有库才跑业务」的启动判据。
//
// 四条判据对应四种部署动作：
//  1. 非生产环境 DSN 为空且没有 YIBAN_ALLOW_NO_DB：启动失败，错误点名两个键。
//  2. 显式 YIBAN_ALLOW_NO_DB=1：放行，DSN 仍为空。
//  3. production 缺 DSN：启动失败，错误点名 YIBAN_DATABASE_URL。
//  4. production 设 YIBAN_ALLOW_NO_DB=1：拒绝，即使 DSN 齐全——生产不留逃生口。
func TestDatabasePresenceIsExplicit(t *testing.T) {
	for _, env := range []string{"development", "test", "staging"} {
		src := baseSource()
		src["YIBAN_ENV"] = env
		delete(src, "YIBAN_ALLOW_NO_DB")
		_, err := LoadFrom(src)
		if err == nil {
			t.Fatalf("%s 无 DSN 且未显式允许无库时必须失败", env)
		}
		for _, key := range []string{"YIBAN_DATABASE_URL", "YIBAN_ALLOW_NO_DB"} {
			if !strings.Contains(err.Error(), key) {
				t.Fatalf("%s 的错误没有点名 %s: %v", env, key, err)
			}
		}
		// 2. 显式逃生口放行：正例与负例同一 env，表驱动到每个环境。
		allow := baseSource()
		allow["YIBAN_ENV"] = env
		cfg, err := LoadFrom(allow)
		if err != nil {
			t.Fatalf("%s 显式 YIBAN_ALLOW_NO_DB=1 必须放行: %v", env, err)
		}
		if cfg.DatabaseURL != "" {
			t.Fatalf("%s DatabaseURL = %q, want empty", env, cfg.DatabaseURL)
		}
	}

	// 3. production 缺 DSN：错误点名键。
	prod := baseSource()
	prod["YIBAN_ENV"] = "production"
	delete(prod, "YIBAN_ALLOW_NO_DB")
	_, err := LoadFrom(prod)
	if err == nil {
		t.Fatal("production 无 DSN 必须启动失败")
	}
	if !strings.Contains(err.Error(), "YIBAN_DATABASE_URL") {
		t.Fatalf("错误没有点名 YIBAN_DATABASE_URL: %v", err)
	}

	// 4. production 设逃生口：拒绝，错误点名 YIBAN_ALLOW_NO_DB。
	for name, src := range map[string]mapSource{
		"with dsn":    productionSource(),
		"without dsn": func() mapSource { s := productionSource(); delete(s, "YIBAN_DATABASE_URL"); return s }(),
	} {
		src["YIBAN_ALLOW_NO_DB"] = "1"
		_, err := LoadFrom(src)
		if err == nil {
			t.Fatalf("production %s 设 YIBAN_ALLOW_NO_DB=1 必须拒绝", name)
		}
		if !strings.Contains(err.Error(), "YIBAN_ALLOW_NO_DB") {
			t.Fatalf("production %s 的错误没有点名 YIBAN_ALLOW_NO_DB: %v", name, err)
		}
	}

	// 非布尔值属于形状错误，先于无库判据报出。
	bad := baseSource()
	bad["YIBAN_ALLOW_NO_DB"] = "yes"
	if _, err := LoadFrom(bad); err == nil {
		t.Fatal("YIBAN_ALLOW_NO_DB=yes 必须被拒绝")
	}
}
