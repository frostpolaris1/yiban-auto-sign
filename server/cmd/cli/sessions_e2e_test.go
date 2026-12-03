package main

// sessions revoke-all 的真库 e2e。
//
// # 功能
// 两用户各一条会话：一次吊销两条，全部不可解析；第二次运行幂等 0 条；
// 每次运行都留下 session.revoke_all 审计行，detail 含 count 与可选 reason。
// 审计拒绝 reason 形状时整笔事务回滚，会话保持有效。
//
// # 口径
// 缺 YIBAN_TEST_DATABASE_URL 时 userTestSchema 显性 SKIP：跳过不是绿。

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/pg"
	coreauth "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/auth"
)

// insertCLISession 直接播种一条有效会话，不经过登录用例。
func insertCLISession(t *testing.T, db *pg.DB, ctx context.Context, userID, token string) {
	t.Helper()
	_, err := db.Exec(ctx, `
		INSERT INTO sessions (user_id, token_hash, auth_method, idle_expires_at, expires_at)
		VALUES ($1::uuid, $2, 'password', now() + interval '30 minutes', now() + interval '12 hours')`,
		userID, coreauth.HashToken(token).Bytes())
	if err != nil {
		t.Fatalf("insert session %s: %v", token, err)
	}
}

func TestSessionsRevokeAllE2E(t *testing.T) {
	dsn := userTestSchema(t)
	ctx := context.Background()
	db, err := pg.Open(ctx, pg.Options{DSN: dsn, MaxConns: 2, StatementTimeout: 10 * time.Second})
	if err != nil {
		t.Fatalf("open schema db: %v", err)
	}
	defer db.Close()

	aliceID, err := db.QueryString(ctx,
		`INSERT INTO users (email, password_hash) VALUES ('all-alice@example.com', 'x') RETURNING id::text`)
	if err != nil {
		t.Fatalf("create alice: %v", err)
	}
	bobID, err := db.QueryString(ctx,
		`INSERT INTO users (email, password_hash) VALUES ('all-bob@example.com', 'x') RETURNING id::text`)
	if err != nil {
		t.Fatalf("create bob: %v", err)
	}
	insertCLISession(t, db, ctx, aliceID, "all-alice-token")
	insertCLISession(t, db, ctx, bobID, "all-bob-token")

	t.Setenv("YIBAN_DATABASE_URL", dsn)
	t.Setenv("YIBAN_HASH_PEPPER", cliTestPepper)

	out, code := runCLI(t, []string{"sessions", "revoke-all", "--reason", "incident drill"})
	if code != 0 {
		t.Fatalf("revoke-all code = %d, out=%s", code, out)
	}
	if !strings.Contains(out, "revoked=2") {
		t.Fatalf("revoke-all output = %q, want revoked=2", out)
	}
	live, err := db.QueryInt64(ctx, `SELECT count(*) FROM sessions WHERE revoked_at IS NULL`)
	if err != nil {
		t.Fatalf("count live sessions: %v", err)
	}
	if live != 0 {
		t.Fatalf("live sessions after revoke-all = %d, want 0", live)
	}
	detail, err := db.QueryString(ctx,
		`SELECT detail FROM audit_logs WHERE action = 'session.revoke_all' ORDER BY id DESC LIMIT 1`)
	if err != nil {
		t.Fatalf("query audit detail: %v", err)
	}
	if !strings.Contains(detail, `"count":2`) || !strings.Contains(detail, `"reason":"incident drill"`) {
		t.Fatalf("audit detail = %s, want count=2 and the reason", detail)
	}
	actor, err := db.QueryString(ctx,
		`SELECT actor_label || ':' || actor_role::text FROM audit_logs WHERE action = 'session.revoke_all' ORDER BY id DESC LIMIT 1`)
	if err != nil {
		t.Fatalf("query audit actor: %v", err)
	}
	if actor != "cli:master" {
		t.Fatalf("audit actor = %q, want cli:master", actor)
	}

	// 幂等：第二次 0 条，仍留一行 count=0 的审计。
	out, code = runCLI(t, []string{"sessions", "revoke-all"})
	if code != 0 {
		t.Fatalf("second revoke-all code = %d, out=%s", code, out)
	}
	if !strings.Contains(out, "revoked=0") {
		t.Fatalf("second revoke-all output = %q, want revoked=0", out)
	}
	audits, err := db.QueryInt64(ctx, `SELECT count(*) FROM audit_logs WHERE action = 'session.revoke_all'`)
	if err != nil {
		t.Fatalf("count audit rows: %v", err)
	}
	if audits != 2 {
		t.Fatalf("audit rows after idempotent replay = %d, want 2", audits)
	}

	// 负向：reason 含邮箱形状会被审计拒绝；吊销必须整笔回滚。
	insertCLISession(t, db, ctx, aliceID, "all-alice-token-2")
	out, code = runCLI(t, []string{"sessions", "revoke-all",
		"--reason", "contact all-alice@example.com"})
	if code != 1 {
		t.Fatalf("PII reason code = %d, want 1; out=%s", code, out)
	}
	live, err = db.QueryInt64(ctx, `SELECT count(*) FROM sessions WHERE revoked_at IS NULL`)
	if err != nil {
		t.Fatalf("count live sessions after rollback: %v", err)
	}
	if live != 1 {
		t.Fatalf("live sessions after rejected audit = %d, want 1", live)
	}
	audits, err = db.QueryInt64(ctx, `SELECT count(*) FROM audit_logs WHERE action = 'session.revoke_all'`)
	if err != nil {
		t.Fatalf("count audit rows after rollback: %v", err)
	}
	if audits != 2 {
		t.Fatalf("audit rows after rejected audit = %d, want 2", audits)
	}
}

// 用法与配置错误退出码 2，且发生在连库之前。
func TestSessionsRevokeAllUsageCodes(t *testing.T) {
	// 凭据不进 argv 的回归门：--dsn/--pepper 若被加回，--dsn x 会
	// 带着合法 pepper 走到连库步失败退 1，本用例即红。
	t.Setenv("YIBAN_DATABASE_URL", "")
	t.Setenv("YIBAN_HASH_PEPPER", cliTestPepper)
	for _, args := range [][]string{{"sessions"}, {"sessions", "revoke"}} {
		if _, code := runCLI(t, args); code != 2 {
			t.Fatalf("%v code = %d, want 2", args, code)
		}
	}
	for _, args := range [][]string{
		{"sessions", "revoke-all", "--nope"},
		{"sessions", "revoke-all", "--dsn", "x"},
		{"sessions", "revoke-all", "--pepper", "x"},
	} {
		if _, code := runCLI(t, args); code != 2 {
			t.Fatalf("%v code = %d, want 2", args, code)
		}
	}
	if _, code := runCLI(t, []string{"sessions", "revoke-all"}); code != 2 {
		t.Fatalf("missing dsn code = %d, want 2", code)
	}
	t.Setenv("YIBAN_DATABASE_URL", "postgres://x:y@127.0.0.1:1/none?sslmode=disable")
	t.Setenv("YIBAN_HASH_PEPPER", "short")
	if _, code := runCLI(t, []string{"sessions", "revoke-all"}); code != 2 {
		t.Fatalf("short pepper code = %d, want 2", code)
	}
}
