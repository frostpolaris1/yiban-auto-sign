package audit_test

import (
	"bytes"
	"encoding/hex"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	coreaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/audit"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/mask"
)

// TestEncodeDetailRejectsPersonalData 钉住 schema 的 detail 规则。
//
// 每一行都是一种**绝不可进审计表**的形状。
// 清单覆盖已发现的缺陷：词后跟手机号、数字型手机号、
// rows 内手机号、嵌套 map。
func TestEncodeDetailRejectsPersonalData(t *testing.T) {
	reason201 := strings.Repeat("x", 201)
	for _, tc := range []struct {
		name   string
		detail map[string]any
		want   error
	}{
		{"bare phone", map[string]any{"reason": "13800138000"}, coreaudit.ErrDetailPII},
		{"separated phone", map[string]any{"reason": "139-0013-9000"}, coreaudit.ErrDetailPII},
		{"phone with the country code", map[string]any{"reason": "+86 139 0013 9000"}, coreaudit.ErrDetailPII},
		{"phone after a word", map[string]any{"reason": "user13800138000"}, coreaudit.ErrDetailPII},
		{"phone before a word", map[string]any{"reason": "13800138000abc"}, coreaudit.ErrDetailPII},
		{"bare email", map[string]any{"reason": "a@b.com"}, coreaudit.ErrDetailPII},
		{"dotless email", map[string]any{"reason": "a@b"}, coreaudit.ErrDetailPII},
		{"email after a word", map[string]any{"reason": "user@example.com"}, coreaudit.ErrDetailPII},
		{"non-ASCII email", map[string]any{"reason": "退回 学生@example.com"}, coreaudit.ErrDetailPII},
		{"integer phone", map[string]any{"count": int64(13800138000)}, coreaudit.ErrDetailPII},
		{"integer phone 15", map[string]any{"count": int64(15000000000)}, coreaudit.ErrDetailPII},
		{"integer phone 19", map[string]any{"count": int64(19999999999)}, coreaudit.ErrDetailPII},
		{"float phone", map[string]any{"count": float64(13800138000)}, coreaudit.ErrDetailPII},
		{"phone in rows", map[string]any{"rows": []int{1, 13800138000}}, coreaudit.ErrDetailPII},
		{"phone in a nested map", map[string]any{"from": map[string]any{"v": "13800138000"}}, coreaudit.ErrDetailType},
		{"map value", map[string]any{"field": map[string]any{"v": "status"}}, coreaudit.ErrDetailType},
		{"untyped slice", map[string]any{"count": []any{int64(1)}}, coreaudit.ErrDetailType},
		{"rows outside the rows key", map[string]any{"field": []int{1}}, coreaudit.ErrDetailType},
		{"reason over 200 characters", map[string]any{"reason": reason201}, coreaudit.ErrDetailReason},
		{"trace id that is a bare phone", map[string]any{"trace_id": "13800138000"}, coreaudit.ErrDetailShape},
		{"trace id with a dashed phone", map[string]any{"trace_id": "138-0013-8000"}, coreaudit.ErrDetailShape},
		{"trace id req run over the counter width", map[string]any{"trace_id": "req-13800138000"}, coreaudit.ErrDetailShape},
		{"trace id req at the counter cap plus one", map[string]any{"trace_id": "req-1000000"}, coreaudit.ErrDetailShape},
		{"trace id with an illegal character", map[string]any{"trace_id": "abc@def"}, coreaudit.ErrDetailShape},
		{"trace id over 64 characters", map[string]any{"trace_id": strings.Repeat("a", 65)}, coreaudit.ErrDetailShape},
		{"kid with upper case", map[string]any{"kid": "0123456789ABCDEF"}, coreaudit.ErrDetailShape},
		{"kid of the wrong length", map[string]any{"kid": "0123456789abcde"}, coreaudit.ErrDetailShape},
		{"field with spaces", map[string]any{"field": "user name"}, coreaudit.ErrDetailShape},
		{"from with a dash", map[string]any{"from": "not-a-status"}, coreaudit.ErrDetailShape},
		{"grace seconds below zero", map[string]any{"grace_sec": int64(-1)}, coreaudit.ErrDetailShape},
		{"grace seconds above the upper bound", map[string]any{"grace_sec": int64(3601)}, coreaudit.ErrDetailShape},
		{"grace seconds as a float beyond the bound", map[string]any{"grace_sec": 3601.5}, coreaudit.ErrDetailShape},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := coreaudit.EncodeDetail(tc.detail)
			if err == nil {
				t.Fatalf("detail %v was accepted; want %v", tc.detail, tc.want)
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("detail %v: got %v; want %v", tc.detail, err, tc.want)
			}
		})
	}
}

// TestEncodeDetailAcceptsScalars 钉住被接受的形状。
func TestEncodeDetailAcceptsScalars(t *testing.T) {
	var nilReason *string
	got, err := coreaudit.EncodeDetail(map[string]any{
		"field":    "status",
		"from":     "pending",
		"to":       "active",
		"reason":   "photo rejected",
		"count":    int64(3),
		"kid":      "0123456789abcdef",
		"rows":     []int{1, 2},
		"trace_id": "0f2e1d3c4b5a69788796a5b4c3d2e1f0",
	})
	if err != nil {
		t.Fatalf("valid detail rejected: %v", err)
	}
	// encoding/json 对 map 键排序，故字节是规范的。
	const want = `{"count":3,"field":"status","from":"pending","kid":"0123456789abcdef",` +
		`"reason":"photo rejected","rows":[1,2],"to":"active","trace_id":"0f2e1d3c4b5a69788796a5b4c3d2e1f0"}`
	if got != want {
		t.Fatalf("canonical detail:\n got %s\nwant %s", got, want)
	}

	if _, err := coreaudit.EncodeDetail(map[string]any{"reason": nilReason}); err != nil {
		t.Fatalf("a nil pointer must be accepted as null: %v", err)
	}
	// 随机 32 位十六进制请求 id 必须通过，即使其中含 11 位数字。
	if _, err := coreaudit.EncodeDetail(map[string]any{"trace_id": "06317272289944f6e935132eb62042ec"}); err != nil {
		t.Fatalf("a 32-hex trace id must be accepted: %v", err)
	}
	// req-<计数> 兜底形式最多六位数字，即路由实际可生成的最大宽度。
	for _, id := range []string{"req-1", "req-999999"} {
		if _, err := coreaudit.EncodeDetail(map[string]any{"trace_id": id}); err != nil {
			t.Fatalf("fallback id %s must be accepted: %v", id, err)
		}
	}
	if _, err := coreaudit.EncodeDetail(nil); err != nil {
		t.Fatalf("an empty detail must be accepted: %v", err)
	}
	// 回收冷却秒数与配置同界：0 与 3600 是闭区间端点，必须接受。
	for _, grace := range []int64{0, 3600} {
		if _, err := coreaudit.EncodeDetail(map[string]any{"grace_sec": grace}); err != nil {
			t.Fatalf("grace_sec=%d must be accepted: %v", grace, err)
		}
	}
}

// TestEncodeDetailAccountRestored 钉住 account_restored 只收布尔。
// 自助恢复用户的审计用它区分"账号一并恢复"与"属主已有活号"；
// 字符串/数字即使形似布尔也拒绝，nil 同样拒绝（null 无法表达未恢复）。
func TestEncodeDetailAccountRestored(t *testing.T) {
	for _, value := range []bool{true, false} {
		got, err := coreaudit.EncodeDetail(map[string]any{"account_restored": value})
		if err != nil {
			t.Fatalf("account_restored=%v rejected: %v", value, err)
		}
		want := `{"account_restored":` + strconv.FormatBool(value) + `}`
		if got != want {
			t.Fatalf("canonical detail = %s, want %s", got, want)
		}
	}
	for _, value := range []any{"true", "false", 1, 0, nil} {
		_, err := coreaudit.EncodeDetail(map[string]any{"account_restored": value})
		if !errors.Is(err, coreaudit.ErrDetailType) {
			t.Fatalf("account_restored=%#v error = %v, want ErrDetailType", value, err)
		}
	}
	// 既有布尔键不受影响：retryable 仍按通用布尔规则接受。
	if _, err := coreaudit.EncodeDetail(map[string]any{"retryable": true}); err != nil {
		t.Fatalf("retryable must still accept a bool: %v", err)
	}
}

// 下面两个常量是回归钉，不是自检。
// 改动 payload 布局或 formatTime，会让历史链的存储哈希与复算 payload 不符。
// 这种改动之后重算常量，**只有配套链迁移方案才算正确**。
const (
	wantPayloadHex = "796962616e2e61756469742e76310000000020000000000000000000000000000000000000000000000000000000000000000000000018323032362d31302d32355431323a33343a35362e3738395a0000002430313932663066302d303030302d373030302d383030302d3030303030303030303030310000002430313932663066302d303030302d373030302d383030302d3030303030303030303030320000000561646d696e00000010612a2a2a406578616d706c652e636f6d000000166163636f756e742e7265766965775f617070726f7665000000076163636f756e740000002430313932663066302d303030302d373030302d383030302d303030303030303030303033000000317b226669656c64223a22737461747573222c2266726f6d223a2270656e64696e67222c22746f223a22616374697665227d"
	wantHashHex    = "6f997b8cfdec535c9db3648e694adfdd8268aae6b3050f722d3657ebc0c43ef5"
)

// fixedRow 是冻结样本。
// 每个 payload 字段都非空，Payload 漏掉任一字段都会改变字节。
func fixedRow() coreaudit.Row {
	return coreaudit.Row{
		ID:          7,
		TS:          time.Date(2026, 10, 25, 12, 34, 56, 789000000, time.UTC),
		SchoolID:    "0192f0f0-0000-7000-8000-000000000001",
		ActorUserID: "0192f0f0-0000-7000-8000-000000000002",
		ActorRole:   "admin",
		ActorLabel:  "a***@example.com",
		Action:      "account.review_approve",
		TargetType:  "account",
		TargetID:    "0192f0f0-0000-7000-8000-000000000003",
		Detail:      `{"field":"status","from":"pending","to":"active"}`,
		PrevHash:    coreaudit.ZeroHash(),
	}
}

// TestPayloadBytesAreFixed 钉住 payload 的精确字节与 HMAC 输出。
func TestPayloadBytesAreFixed(t *testing.T) {
	row := fixedRow()
	if got := hex.EncodeToString(coreaudit.Payload(row)); got != wantPayloadHex {
		t.Fatalf("payload bytes changed; got %s", got)
	}
	key := []byte("0123456789abcdef0123456789abcdef")
	if got := hex.EncodeToString(coreaudit.Hash(key, row)); got != wantHashHex {
		t.Fatalf("hash bytes changed; got %s", got)
	}
}

// TestPayloadSeparatesFields 守卫长度前缀分帧：
// 在相邻两字段之间移位一个字节，payload 必须改变。
func TestPayloadSeparatesFields(t *testing.T) {
	a := fixedRow()
	b := fixedRow()
	b.TargetType = "accoun"
	b.TargetID = "t0182f0f0-0000-7000-8000-000000000003"
	if bytes.Equal(coreaudit.Payload(a), coreaudit.Payload(b)) {
		t.Fatal("payload is ambiguous across field boundaries")
	}
}

// TestActionVocabularyMatchesDatabaseShape 逐条核对 Action 常量与
// audit_logs 表的 CHECK 形状。
//
// 正则取自 migrations/postgres/00007_audit_logs.sql 的 ck_audit_action_shape。
// 常量从源文件读，故新增动作无需改本测试。
func TestActionVocabularyMatchesDatabaseShape(t *testing.T) {
	// 必须与 migrations/postgres/00007_audit_logs.sql 保持一致。
	shape := regexp.MustCompile(`^[a-z][a-z0-9_]*\.[a-z][a-z0-9_]*$`)
	actions := actionConstants(t, "chain.go")
	if len(actions) < 20 {
		t.Fatalf("found %d action constants; the scan is probably wrong", len(actions))
	}
	seen := map[string]bool{}
	for _, action := range actions {
		if !shape.MatchString(action) {
			t.Errorf("action %q does not match the database CHECK shape", action)
		}
		if seen[action] {
			t.Errorf("action %q is declared twice", action)
		}
		seen[action] = true
	}
}

// actionConstants 读出 path 中 Action 常量的字符串值。
func actionConstants(t *testing.T, path string) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	var out []string
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			value, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			ident, ok := value.Type.(*ast.Ident)
			if !ok || ident.Name != "Action" {
				continue
			}
			for _, expr := range value.Values {
				lit, ok := expr.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				text, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatalf("unquote action literal %s: %v", lit.Value, err)
				}
				out = append(out, text)
			}
		}
	}
	return out
}

// 审计守卫用检测口径：纪元毫秒时间戳放行，分隔手机号与邮箱拒绝。
func TestEncodeDetailUsesDetectionCaliber(t *testing.T) {
	if _, err := coreaudit.EncodeDetail(map[string]any{"reason": "订单 1735689600000 已核对"}); err != nil {
		t.Fatalf("时间戳形态被拒绝: %v", err)
	}
	if _, err := coreaudit.EncodeDetail(map[string]any{"reason": "退回 139-0013-9000"}); err == nil {
		t.Fatal("分隔手机号未被拒绝")
	}
	if _, err := coreaudit.EncodeDetail(map[string]any{"reason": "a@b.com"}); err == nil {
		t.Fatal("邮箱未被拒绝")
	}
}

// RFC3339Nano 的「秒.纳秒」会拼出 11 位数字，但不是手机号。
func TestEncodeDetailAllowsTimestampFraction(t *testing.T) {
	if _, err := coreaudit.EncodeDetail(
		map[string]any{"reason": "2026-10-26T13:10:16.429881512+08:00"}); err != nil {
		t.Fatalf("时间戳被拒绝: %v", err)
	}
}

// P5-C location.set 的两个新键：
// mode 是状态词；has_reason 只接受布尔，字符串即拒绝。
func TestEncodeDetailAcceptsLocationSetKeys(t *testing.T) {
	if _, err := coreaudit.EncodeDetail(map[string]any{"mode": "fixed", "has_reason": true}); err != nil {
		t.Fatalf("mode+has_reason 被拒绝: %v", err)
	}
	if _, err := coreaudit.EncodeDetail(map[string]any{"mode": "GEOGRAPHY-POINT"}); err == nil {
		t.Fatal("mode 非状态词未被拒绝")
	}
	if _, err := coreaudit.EncodeDetail(map[string]any{"has_reason": "yes"}); err == nil {
		t.Fatal("has_reason 字符串未被拒绝")
	}
}

// 测试邮件审计的三个新键：result/kind 是状态词，retryable 只接受布尔。
// 形状外或自由文本一律拒绝，detail 不得成为第二个日志面。
func TestEncodeDetailAcceptsMailTestKeys(t *testing.T) {
	for _, detail := range []map[string]any{
		{"result": "sent"},
		{"result": "error", "kind": "auth", "retryable": false},
	} {
		if _, err := coreaudit.EncodeDetail(detail); err != nil {
			t.Fatalf("mail test detail %v 被拒绝: %v", detail, err)
		}
	}
	if _, err := coreaudit.EncodeDetail(map[string]any{"result": "owner@example.com"}); err == nil {
		t.Fatal("result 接受了邮箱自由文本")
	}
	if _, err := coreaudit.EncodeDetail(map[string]any{"kind": "SMTP-AUTH"}); err == nil {
		t.Fatal("kind 非状态词未被拒绝")
	}
	if _, err := coreaudit.EncodeDetail(map[string]any{"retryable": "no"}); err == nil {
		t.Fatal("retryable 字符串未被拒绝")
	}
}

// 平台大学投影自动建校：university_id 只接受 1..128 位的字母数字/下划线/连字符。
// 平台 ID 是公开院校标识；形状规则挡住把它当自由文本塞入审计的写法。
func TestEncodeDetailAcceptsUniversityID(t *testing.T) {
	for _, id := range []string{
		"0000000028",
		"00000000000000000000000000000001",
		"Yiban-University_01",
	} {
		if _, err := coreaudit.EncodeDetail(map[string]any{"university_id": id}); err != nil {
			t.Fatalf("university_id %q 被拒绝: %v", id, err)
		}
	}
	for _, bad := range []string{"", " has space", "a/b", strings.Repeat("a", 129), "13800138000"} {
		if _, err := coreaudit.EncodeDetail(map[string]any{"university_id": bad}); err == nil {
			t.Fatalf("university_id %q 未被拒绝", bad)
		}
	}
}

// P5 图片入库审计的键：crop_* 只接受 0..10 整数，
// sha256 只接受 64 位小写十六进制（输出摘要，无 PII 容量）。
func TestEncodeDetailAcceptsPhotoUploadKeys(t *testing.T) {
	detail := map[string]any{
		"crop_l": 0, "crop_r": 10, "crop_t": 5, "crop_b": 3,
		"sha256": strings.Repeat("a", 64),
	}
	if _, err := coreaudit.EncodeDetail(detail); err != nil {
		t.Fatalf("裁切审计 detail 被拒绝: %v", err)
	}
	for _, bad := range []int{11, -1} {
		if _, err := coreaudit.EncodeDetail(map[string]any{"crop_l": bad}); err == nil {
			t.Fatalf("crop_l = %d 应被拒绝", bad)
		}
	}
	// 限幅挂键名不挂类型：同键异型（int8/int64/float64）必须同样被拒，
	// 否则守卫按类型开口、换一个数值类型就静默绕过。
	for _, bad := range []any{int8(11), int64(-1), float64(11), uint16(11)} {
		if _, err := coreaudit.EncodeDetail(map[string]any{"crop_l": bad}); err == nil {
			t.Fatalf("crop_l = %v（%T）应被拒绝", bad, bad)
		}
	}
	if _, err := coreaudit.EncodeDetail(map[string]any{"sha256": strings.Repeat("a", 63)}); err == nil {
		t.Fatal("63 位 sha256 应被拒绝")
	}
	if _, err := coreaudit.EncodeDetail(map[string]any{"sha256": strings.Repeat("A", 64)}); err == nil {
		t.Fatal("大写 sha256 应被拒绝")
	}
}

// R4A：段内连写的手机号不得进审计链；掩码后的文本必须通过。
func TestEncodeDetailRejectsFusedPhone(t *testing.T) {
	const raw = "1380013800013800138001"
	if _, err := coreaudit.EncodeDetail(map[string]any{"reason": raw}); !errors.Is(err, coreaudit.ErrDetailPII) {
		t.Fatalf("原始连写号码 err = %v, want ErrDetailPII", err)
	}
	masked := mask.MaskText(raw)
	if masked == raw {
		t.Fatalf("MaskText 未改写: %q", masked)
	}
	if _, err := coreaudit.EncodeDetail(map[string]any{"reason": masked}); err != nil {
		t.Fatalf("掩码后 err = %v, want nil (%q)", err, masked)
	}
}

// sett2 调度设置写回：changes 只接受 settings 键形状的键与
// nil/布尔/整数元素对；3c 起字符串只收状态词形状（无自由文本容量）。
// 其余形状一律拒绝，防止它变成自由文本通道。
func TestEncodeDetailAcceptsScheduleWritebackChanges(t *testing.T) {
	detail := map[string]any{"changes": map[string][2]any{
		"schedule.edge_front_sec":  {nil, 120},
		"schedule.allow_time_pref": {false, true},
		// 3c：分布档旧→新是小写状态词。
		"schedule.sign_dist": {"front", "uniform"},
		// smtp4：非敏感键记字面值，敏感键只记 set/cleared。
		"mail.smtp_host": {"smtp.old.example", "smtp.new.example"},
		"mail.smtp_port": {nil, 587},
		"mail.tls_mode":  {"auto", "starttls"},
		"mail.from":      {"cleared", "set"},
		"mail.user":      {"set", "set"},
		"mail.pass":      {"cleared", "set"},
	}}
	if _, err := coreaudit.EncodeDetail(detail); err != nil {
		t.Fatalf("合法 changes 被拒绝: %v", err)
	}
	// IPv6 字面量是合法主机：首字符冒号必须放行。
	if _, err := coreaudit.EncodeDetail(map[string]any{
		"changes": map[string][2]any{"mail.smtp_host": {nil, "::1"}},
	}); err != nil {
		t.Fatalf("IPv6 host 被拒绝: %v", err)
	}
	// 253 字符主机（归一后的上限）必须放行：写面不再把 raw 254 送进审计。
	longHost := strings.Repeat("a", 63) + "." + strings.Repeat("a", 63) + "." +
		strings.Repeat("a", 63) + "." + strings.Repeat("b", 61)
	if len(longHost) != 253 {
		t.Fatalf("fixture host length = %d, want 253", len(longHost))
	}
	if _, err := coreaudit.EncodeDetail(map[string]any{
		"changes": map[string][2]any{"mail.smtp_host": {nil, longHost}},
	}); err != nil {
		t.Fatalf("253 字符 host 被拒绝: %v", err)
	}
	// 主机名形状只放行 mail.smtp_host：其它键带主机名仍拒绝。
	if _, err := coreaudit.EncodeDetail(map[string]any{
		"changes": map[string][2]any{"schedule.edge_back_sec": {nil, "smtp.example.com"}},
	}); err == nil {
		t.Fatal("非 mail.smtp_host 键接受了主机名形状")
	}
	// 主机名形状本身仍拒绝空白、@ 与路径分隔符；纯数字串与手机号形状
	// 也不得借主机名键位进链。
	for _, bad := range []string{"a b", "a@b", "smtp/example", "smtp.example.com ", "12345", "13800138000"} {
		if _, err := coreaudit.EncodeDetail(map[string]any{
			"changes": map[string][2]any{"mail.smtp_host": {nil, bad}},
		}); err == nil {
			t.Fatalf("mail.smtp_host 接受了非法字面值 %q", bad)
		}
	}
	// changes 的整数值同样要过手机号形状：映射形态不是绕过通用数值规则的通道。
	for _, bad := range []any{13800138000, int64(13800138000), int64(15000000000), int64(19999999999)} {
		if _, err := coreaudit.EncodeDetail(map[string]any{
			"changes": map[string][2]any{"schedule.edge_back_sec": {nil, bad}},
		}); !errors.Is(err, coreaudit.ErrDetailPII) {
			t.Fatalf("changes 整数值 %v（%T）err = %v, want ErrDetailPII", bad, bad, err)
		}
	}
	// 键形状越界（大写/空/超长/非法字符）不得通过。
	for _, bad := range []string{"Schedule.edge", "", "a.b/c", "k" + strings.Repeat("e", 64)} {
		_, err := coreaudit.EncodeDetail(map[string]any{
			"changes": map[string][2]any{bad: {nil, 1}},
		})
		if err == nil {
			t.Fatalf("changes 键 %q 未被拒绝", bad)
		}
	}
	// 元素只允许 nil/布尔/整数与小写状态词；数字串、大写、空白、
	// 浮点与切片一律拒绝（字符串不得成为自由文本通道）。
	for _, bad := range []any{"120", "UPPER", "front space", "a@b", 1.5, []int{1}} {
		if _, err := coreaudit.EncodeDetail(map[string]any{
			"changes": map[string][2]any{"schedule.edge_back_sec": {nil, bad}},
		}); err == nil {
			t.Fatalf("changes 元素 %q 未被拒绝", bad)
		}
	}
	// changes 键位不可挪用：其他键携带该形态依旧拒绝。
	if _, err := coreaudit.EncodeDetail(map[string]any{
		"field": map[string][2]any{"schedule.edge_back_sec": {nil, 1}},
	}); err == nil {
		t.Fatal("非 changes 键接受了映射形态")
	}
}

// P2-3 人工窗口覆盖：changes 的 window.start/window.end 记 Unix 秒，
// 旧值不存在时为 null。Unix 秒不是手机号；11 位 1 开头仍是 PII。
// 这两个键位只证明「接受/拒绝」；业务语义由 app/schedule 与 e2e 钉住。
func TestEncodeDetailAcceptsWindowOverrideChanges(t *testing.T) {
	raw, err := coreaudit.EncodeDetail(map[string]any{
		"changes": map[string][2]any{
			"window.start": {nil, int64(1790000000)},
			"window.end":   {int64(1790003600), int64(1790007200)},
		},
		"reason": "平台窗口错误",
	})
	if err != nil {
		t.Fatalf("合法覆盖审计被拒绝: %v", err)
	}
	if !strings.Contains(raw, "\"window.start\":[null,1790000000]") {
		t.Fatalf("changes 编码 = %s", raw)
	}
	// 键位只接受二元组里的 nil/布尔/整数：浮点、时间串都不是「旧值或新值」。
	for _, bad := range []map[string][2]any{
		{"window.start": {nil, 1790000000.5}},
		{"window.start": {nil, "2026-10-29T01:00:00Z"}},
	} {
		if _, err := coreaudit.EncodeDetail(map[string]any{"changes": bad}); err == nil {
			t.Fatalf("changes %v 未被拒绝", bad)
		}
	}
	// 手机号形态的数字不得借 Unix 秒键位进链。
	for _, bad := range []any{13800138000, int64(13800138000)} {
		if _, err := coreaudit.EncodeDetail(map[string]any{
			"changes": map[string][2]any{"window.start": {nil, bad}},
		}); !errors.Is(err, coreaudit.ErrDetailPII) {
			t.Fatalf("window.start %v（%T）err = %v, want ErrDetailPII", bad, bad, err)
		}
	}
	// reason 仍走通用字符串规则：手机号与邮箱拒绝。
	for _, bad := range []string{"联系 13800138000", "boss@example.com"} {
		if _, err := coreaudit.EncodeDetail(map[string]any{
			"changes": map[string][2]any{"window.start": {nil, 1}},
			"reason":  bad,
		}); err == nil {
			t.Fatalf("reason %q 未被拒绝", bad)
		}
	}
}

// 取证批新增键（ip_hash 与 audit.export 过滤词）按各自形状放行：
// 白名单闭合不等于拒绝新形状——每键一条正例，配一条越形负例。
func TestEncodeDetailForensicsKeys(t *testing.T) {
	good := map[string]any{
		"ip_hash":       strings.Repeat("ab", 32),
		"count":         int64(3),
		"actor_user_id": "11111111-2222-3333-4444-555555555555",
		"action_filter": "auth.login",
		"actor_filter":  "a***@example.com",
		"target_filter": "account-1",
		"from_ts":       "2026-11-01T00:00:00Z",
		"to_ts":         "2026-11-02T08:30:00.500Z",
	}
	if _, err := coreaudit.EncodeDetail(good); err != nil {
		t.Fatalf("取证键正例被拒: %v", err)
	}
	for _, tc := range []struct {
		name  string
		entry map[string]any
	}{
		{"ip hash too short", map[string]any{"ip_hash": "abc"}},
		{"ip hash with upper case", map[string]any{"ip_hash": strings.Repeat("AB", 32)}},
		{"actor user id not a uuid", map[string]any{"actor_user_id": "user-7"}},
		{"action filter with spaces", map[string]any{"action_filter": "auth login"}},
		{"action filter with upper case", map[string]any{"action_filter": "Auth.Login"}},
		{"actor filter is a full email", map[string]any{"actor_filter": "alice@example.com"}},
		{"actor filter over 64 characters", map[string]any{"actor_filter": strings.Repeat("x", 65)}},
		{"target filter with a slash", map[string]any{"target_filter": "a/b"}},
		{"from ts not utc z form", map[string]any{"from_ts": "2026-11-01 00:00:00"}},
		{"to ts with offset", map[string]any{"to_ts": "2026-11-01T00:00:00+08:00"}},
		{"phone shaped actor", map[string]any{"actor_filter": "13800138000"}},
	} {
		if _, err := coreaudit.EncodeDetail(tc.entry); err == nil {
			t.Fatalf("%s 未被拒绝: %v", tc.name, tc.entry)
		}
	}
}

// DetailStringOK 与 EncodeDetail 同口径：预筛器不能比落库门更宽。
func TestDetailStringOKMatchesEncode(t *testing.T) {
	if !coreaudit.DetailStringOK("ip_hash", strings.Repeat("0f", 32)) {
		t.Fatal("digest must pass the ip_hash rule")
	}
	if coreaudit.DetailStringOK("ip_hash", "deadbeef") {
		t.Fatal("short digest must fail the ip_hash rule")
	}
	if coreaudit.DetailStringOK("actor_filter", "alice@example.com") {
		t.Fatal("full email must fail the actor_filter rule")
	}
	if _, err := coreaudit.EncodeDetail(map[string]any{"ip_hash": "deadbeef"}); err == nil {
		t.Fatal("EncodeDetail must reject what DetailStringOK rejects")
	}
	if coreaudit.DetailStringOK("no_such_key", "x") {
		t.Fatal("unknown key must not pass the pre-screen")
	}
}

// 自选时间片偏移与照片保留期天数的 detail 键：只收限幅内的数值，清除时 offset_min 可为 null。
func TestEncodeDetailAcceptsTimePrefAndRetentionKeys(t *testing.T) {
	for _, detail := range []map[string]any{
		{"field": "offset_min", "offset_min": 0},
		{"field": "offset_min", "offset_min": 1435},
		{"field": "offset_min", "offset_min": nil},
		{"field": "retention_days", "retention_days": 30},
		{"field": "retention_days", "retention_days": 365},
	} {
		if _, err := coreaudit.EncodeDetail(detail); err != nil {
			t.Fatalf("detail %v must be accepted: %v", detail, err)
		}
	}
	for _, bad := range []map[string]any{
		{"offset_min": -5},
		{"offset_min": 1440},
		{"retention_days": 0},
		{"retention_days": 3651},
		{"retention_days": "30"},
		{"offset_min": "30"},
	} {
		if _, err := coreaudit.EncodeDetail(bad); err == nil {
			t.Fatalf("detail %v must be rejected", bad)
		}
	}
}
