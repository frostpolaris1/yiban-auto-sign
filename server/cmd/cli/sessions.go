// sessions 子命令：事故止损用的全局会话吊销。
//
// # 功能
// `yiban-cli sessions revoke-all` 把 sessions 表中所有未撤销的行标记为
// 已撤销，并在同一事务内追加一行 session.revoke_all 审计。
// 本命令**不**起服务、**不**改用户状态、**不**删除会话行。
//
// # 归属
// cmd/cli 薄装配层。吊销 SQL 在 adapters/pg.SessionRepo；
// 审计链追加在 adapters/pg.AuditRepo。
//
// # 口径
// 退出码：0 吊销成功（含 0 条幂等重放）；1 连库、吊销或审计失败；2 用法错误。
// 吊销与审计同事务：审计校验失败时整笔回滚，会话保持原状。
// 幂等：第二次运行命中 0 行，仍追加一行 count=0 的审计。
// --reason 可选，进 detail.reason；含手机号或邮箱的形状会被审计拒绝。
// DSN 与 pepper 优先取 flag，缺省读 YIBAN_DATABASE_URL / YIBAN_HASH_PEPPER。
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/config"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/pg"
	coreaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/audit"
	coreauth "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/auth"
	coreclock "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
)

// runSessions 处理 sessions 子命令。当前只有 revoke-all。
func runSessions(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "revoke-all" {
		_, _ = fmt.Fprintln(stderr, `用法: yiban-cli sessions revoke-all [--reason 文本] [--dsn <串>] [--pepper <串>]
吊销全部用户的有效会话，并在同一事务内写 session.revoke_all 审计。
DSN 与 pepper 缺省读 YIBAN_DATABASE_URL / YIBAN_HASH_PEPPER。
--reason 是可选的运维说明，进审计 detail.reason（最多 200 字符，不得含手机号或邮箱）。
幂等：没有有效会话时输出 revoked=0，退出码仍为 0。`)
		return 2
	}
	fs := flag.NewFlagSet("sessions revoke-all", flag.ContinueOnError)
	fs.SetOutput(stderr)
	reason := fs.String("reason", "", "运维说明，写入审计 detail.reason（可选）")
	dsn := fs.String("dsn", "", "覆盖 YIBAN_DATABASE_URL")
	pepper := fs.String("pepper", "", "覆盖 YIBAN_HASH_PEPPER（至少 16 字符）")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	url := strings.TrimSpace(*dsn)
	if url == "" {
		v, _ := config.Env{}.Lookup("YIBAN_DATABASE_URL")
		url = strings.TrimSpace(v)
	}
	if url == "" {
		_, _ = fmt.Fprintln(stderr, "sessions revoke-all: YIBAN_DATABASE_URL 未设置（或用 --dsn 传入）")
		return 2
	}
	pep := strings.TrimSpace(*pepper)
	if pep == "" {
		v, _ := config.Env{}.Lookup("YIBAN_HASH_PEPPER")
		pep = strings.TrimSpace(v)
	}
	if len(pep) < 16 {
		_, _ = fmt.Fprintln(stderr, "sessions revoke-all: YIBAN_HASH_PEPPER 未设置或不足 16 字符（审计链钥由它派生）")
		return 2
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	db, err := pg.Open(ctx, pg.Options{DSN: url, MaxConns: 1, StatementTimeout: 10 * time.Second})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "sessions revoke-all: %v\n", err)
		return 1
	}
	defer db.Close()
	key, err := coreaudit.DeriveKey([]byte(pep))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "sessions revoke-all: %v\n", err)
		return 1
	}
	audits, err := pg.NewAuditRepo(db, key)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "sessions revoke-all: %v\n", err)
		return 1
	}
	sessions := pg.NewSessionRepo(db)
	now := coreclock.System{}.Now().UTC()
	reasonText := strings.TrimSpace(*reason)

	var revoked int64
	err = db.InTx(ctx, func(ctx context.Context) error {
		n, err := sessions.RevokeAllSessions(ctx, now)
		if err != nil {
			return err
		}
		revoked = n
		detail := map[string]any{"count": n}
		if reasonText != "" {
			detail["reason"] = reasonText
		}
		_, err = audits.Append(ctx, coreaudit.Entry{
			TS:         now,
			ActorRole:  coreauth.RoleMaster,
			ActorLabel: "cli",
			Action:     coreaudit.ActionSessionRevokeAll,
			TargetType: "session",
			TargetID:   "all",
			Detail:     detail,
		})
		return err
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "sessions revoke-all: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "sessions revoke-all: revoked=%d\n", revoked)
	return 0
}
