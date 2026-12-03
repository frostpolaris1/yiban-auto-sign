package main

// 审计取证 e2e：真库 + 全装配栈上钉住三件事——
// 注册审计带 ip_hash 且原文 IP 不落库；/api/audit-logs 的 actor_user_id
// 过滤只返回本人行；master 专属 NDJSON 导出按过滤收敛、非 master 403，
// 且导出动作本身写入 audit.export（detail 只有过滤条件与行数）。
//
// 归属 cmd/server。缺 DSN 时 newAuthEnv 打可见横幅再跳过。

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	coreauth "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/auth"
	"github.com/google/uuid"
)

// auditPage 是 /api/audit-logs 的响应形状（蛇形键与契约一致）。
type auditPage struct {
	Items []struct {
		ID     int64  `json:"id"`
		At     string `json:"at"`
		Action string `json:"action"`
		Actor  string `json:"actor"`
		Target string `json:"target"`
		Detail string `json:"detail"`
	} `json:"items"`
	Total int64 `json:"total"`
}

// 注册审计 detail 含 ip_hash=HMAC(pepper,"ip:127.0.0.1")，不含 IP 原文。
func TestRegisterAuditIPHashE2E(t *testing.T) {
	e := newAuthEnv(t)
	csrf := s05Master(t, e)
	s05SetRegistration(t, e, csrf, true)

	resp, payload := s05Do(t, e, s05Client(t), http.MethodPost, "/api/auth/register",
		s05RegisterBody("iphash-e2e@example.com", s05Password), nil)
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		t.Fatalf("register = %d, want 2xx; body=%q", resp.StatusCode, payload)
	}
	userID := e.scalarString(`SELECT id::text FROM users WHERE email = 'iphash-e2e@example.com'`)
	if userID == "" {
		t.Fatal("registered user missing after 2xx register")
	}
	detail := e.scalarString(`SELECT detail::text FROM audit_logs WHERE action = 'auth.register' AND target_id = $1`, userID)
	if detail == "" {
		t.Fatal("no auth.register audit row for the new user")
	}
	wantIP, err := coreauth.HashIP(authTestPepper, "127.0.0.1")
	if err != nil {
		t.Fatalf("HashIP: %v", err)
	}
	if !strings.Contains(detail, `"ip_hash":"`+wantIP.String()+`"`) {
		t.Fatalf("register detail has no expected ip_hash: %s", detail)
	}
	// 负向：IP 原文与邮箱都不许出现在 detail 里。
	if strings.Contains(detail, "127.0.0.1") {
		t.Fatalf("register detail leaked the raw IP: %s", detail)
	}
	if strings.Contains(detail, "iphash-e2e@") {
		t.Fatalf("register detail leaked the full email: %s", detail)
	}
	// terms/privacy 版本仍按原口径在位（回归负向：新字段没挤掉旧字段）。
	if !strings.Contains(detail, `"terms_version"`) || !strings.Contains(detail, `"privacy_version"`) {
		t.Fatalf("register detail lost version keys: %s", detail)
	}
}

// actor 过滤、导出收敛、角色门与导出自审计的全栈口径。
func TestAuditActorFilterAndExportE2E(t *testing.T) {
	e := newAuthEnv(t)
	s05Master(t, e) // 默认客户端此后是 master 会话。

	alice := e.createUser("alice-e2e@example.com", s05Password)
	bob := e.createUser("bob-e2e@example.com", s05Password)
	for _, u := range []struct{ email, id string }{
		{"alice-e2e@example.com", alice.ID},
		{"bob-e2e@example.com", bob.ID},
	} {
		resp, payload := s05Do(t, e, s05Client(t), http.MethodPost, "/api/auth/login",
			map[string]string{"email": u.email, "password": s05Password}, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("login %s = %d, want 200; body=%q", u.email, resp.StatusCode, payload)
		}
	}

	// actor_user_id 过滤只返回本人：alice 与 bob 各一条 auth.login。
	for _, tc := range []struct {
		id, email, wantActor string
	}{
		{alice.ID, "alice-e2e@example.com", "a***@example.com"},
		{bob.ID, "bob-e2e@example.com", "b***@example.com"},
	} {
		resp, payload := e.do(http.MethodGet, "/api/audit-logs?actor_user_id="+tc.id, nil, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("audit-logs by actor = %d, want 200; body=%q", resp.StatusCode, payload)
		}
		var page auditPage
		if err := json.Unmarshal(payload, &page); err != nil {
			t.Fatalf("decode page: %v; body=%q", err, payload)
		}
		if len(page.Items) == 0 || page.Total == 0 {
			t.Fatalf("actor %s page empty, want own login rows", tc.email)
		}
		dbCount := e.scalarInt(`SELECT count(*) FROM audit_logs WHERE actor_user_id = $1`, tc.id)
		if page.Total != dbCount {
			t.Fatalf("actor %s total = %d, db = %d", tc.email, page.Total, dbCount)
		}
		for _, item := range page.Items {
			if item.Actor != tc.wantActor {
				t.Fatalf("actor %s leaked foreign row actor=%q (%s)", tc.email, item.Actor, item.Action)
			}
		}
	}

	// 从未出现的 id：200 空页，而不是全量。
	ghost := uuid.NewString()
	resp, payload := e.do(http.MethodGet, "/api/audit-logs?actor_user_id="+ghost, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ghost actor filter = %d, want 200; body=%q", resp.StatusCode, payload)
	}
	var empty auditPage
	if err := json.Unmarshal(payload, &empty); err != nil {
		t.Fatalf("decode ghost page: %v", err)
	}
	if len(empty.Items) != 0 || empty.Total != 0 {
		t.Fatalf("ghost filter = %d items / total %d, want 0/0", len(empty.Items), empty.Total)
	}

	// 非法 uuid 在绑定层 400，不下发到仓储。
	resp, payload = e.do(http.MethodGet, "/api/audit-logs?actor_user_id=nope", nil, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("malformed actor_user_id = %d, want 400; body=%q", resp.StatusCode, payload)
	}

	// master 全量导出：NDJSON 行数等于库内总行数，且不含未掩码身份。
	resp, body := e.do(http.MethodGet, "/api/admin/audit/export", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("export = %d, want 200; body=%q", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/x-ndjson") {
		t.Fatalf("export content-type = %q", ct)
	}
	if resp.Header.Get("X-Export-Truncated") != "" {
		t.Fatal("small export must not claim truncation")
	}
	lines := splitNDJSON(t, body)
	// 导出正文收集于自审计行写入之前：口径 = 除 audit.export 外的全部行。
	dbTotal := e.scalarInt(`SELECT count(*) FROM audit_logs WHERE action <> 'audit.export'`)
	if int64(len(lines)) != dbTotal {
		t.Fatalf("export lines = %d, db rows = %d", len(lines), dbTotal)
	}
	for _, line := range lines {
		if strings.Contains(line, "alice-e2e@") || strings.Contains(line, "bob-e2e@") ||
			strings.Contains(line, "s05-master@") {
			t.Fatalf("export line leaked an unmasked identity: %s", line)
		}
	}

	// 过滤导出：只出 alice 的行；audit.export 落链记录行数与过滤条件。
	resp, body = e.do(http.MethodGet, "/api/admin/audit/export?actor_user_id="+alice.ID, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("filtered export = %d, want 200; body=%q", resp.StatusCode, body)
	}
	filtered := splitNDJSON(t, body)
	aliceCount := e.scalarInt(`SELECT count(*) FROM audit_logs WHERE actor_user_id = $1`, alice.ID)
	if int64(len(filtered)) != aliceCount {
		t.Fatalf("filtered export lines = %d, actor rows = %d", len(filtered), aliceCount)
	}
	for _, line := range filtered {
		var parsed map[string]any
		if err := json.Unmarshal([]byte(line), &parsed); err != nil {
			t.Fatalf("export line is not JSON: %v; line=%s", err, line)
		}
		if parsed["actor"] != "a***@example.com" {
			t.Fatalf("filtered export leaked foreign actor: %v", parsed["actor"])
		}
	}
	exportRows := e.scalarInt(`SELECT count(*) FROM audit_logs WHERE action = 'audit.export'`)
	if exportRows != 2 {
		t.Fatalf("audit.export rows = %d, want 2", exportRows)
	}
	exportDetail := e.scalarString(`SELECT detail::text FROM audit_logs WHERE action = 'audit.export' ORDER BY id DESC LIMIT 1`)
	if !strings.Contains(exportDetail, fmt.Sprintf(`"count":%d`, aliceCount)) ||
		!strings.Contains(exportDetail, alice.ID) {
		t.Fatalf("export audit detail = %s, want count=%d and actor id", exportDetail, aliceCount)
	}
	if strings.Contains(exportDetail, "alice-e2e@") {
		t.Fatalf("export audit detail leaked unmasked actor email: %s", exportDetail)
	}

	// 非 master：user 403 且不落导出审计行。
	userClient := s05Client(t)
	if resp, payload := s05Do(t, e, userClient, http.MethodPost, "/api/auth/login",
		map[string]string{"email": "bob-e2e@example.com", "password": s05Password}, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("bob login = %d; body=%q", resp.StatusCode, payload)
	}
	resp, payload = s05Do(t, e, userClient, http.MethodGet, "/api/admin/audit/export", nil, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("user export = %d, want 403; body=%q", resp.StatusCode, payload)
	}
	if code, _ := errorCode(t, payload); code != "forbidden" {
		t.Fatalf("user export code = %q, want forbidden", code)
	}
	if got := e.scalarInt(`SELECT count(*) FROM audit_logs WHERE action = 'audit.export'`); got != 2 {
		t.Fatalf("denied export wrote %d audit rows, want 0", got-2)
	}
}

// splitNDJSON 按行切开导出正文并去掉尾部空行。
func splitNDJSON(t *testing.T, body []byte) []string {
	t.Helper()
	raw := strings.Split(strings.TrimRight(string(body), "\n"), "\n")
	if len(raw) == 1 && raw[0] == "" {
		return nil
	}
	return raw
}
