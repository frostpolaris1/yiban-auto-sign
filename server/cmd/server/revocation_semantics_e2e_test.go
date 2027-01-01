package main

// 吊销语义的端到端判据（真库、真 HTTP、真 cookie）：
//   - 改密后该用户未用的密码重置令牌作废（旧令牌使用回 401）；
//   - 管理员重置口令后未用的重置令牌作废；
//   - 停用用户立即撤销其会话；重新启用不会复活旧会话，新登录不受影响；
//   - 非停用变更（角色变更/重复置 active）不误踢会话。
//
// # 归属
// cmd/server 是唯一可同时引用 adapters、app、entry 的位置。
//
// # 口径
// 缺 DSN 时整包跳过并打印横幅。每个用例独占一个 schema，互不依赖。

import (
	"net/http"
	"testing"
	"time"

	coreauth "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/auth"
	coreclock "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
)

func seedResetToken(t *testing.T, e *authEnv, userID, token string) time.Time {
	t.Helper()
	now := coreclock.System{}.Now().UTC()
	if _, err := e.resets.Create(e.ctx, coreauth.NewPasswordReset{
		UserID:    userID,
		TokenHash: coreauth.HashToken(token),
		Now:       now,
		ExpiresAt: now.Add(30 * time.Minute),
	}); err != nil {
		t.Fatalf("create reset token: %v", err)
	}
	return now
}

// 改密后旧重置令牌不可用：reset-password 回 401，口令保持改密后的值。
func TestChangePasswordInvalidatesResetTokensE2E(t *testing.T) {
	e := newAuthEnv(t)
	user := e.createUser("revoke-change@example.com", "correct-horse")
	seedResetToken(t, e, user.ID, "change-password-old-token")

	loginResp, session := e.login("revoke-change@example.com", "correct-horse")
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d, want 200", loginResp.StatusCode)
	}
	resp, payload := e.changePassword(session.CSRFToken, "correct-horse", "new-password-1")
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("change password = %d, want 204; body=%q", resp.StatusCode, payload)
	}
	hashAfterChange := e.scalarString("SELECT password_hash FROM users WHERE id = $1::uuid", user.ID)

	resetResp, resetPayload := e.do(http.MethodPost, "/api/auth/reset-password",
		map[string]string{"token": "change-password-old-token", "new_password": "reset-password-2"}, nil)
	if resetResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("改密后使用旧重置令牌 = %d, want 401; body=%q", resetResp.StatusCode, resetPayload)
	}
	if code, _ := errorCode(t, resetPayload); code != "unauthorized" {
		t.Fatalf("旧重置令牌 code = %q, want unauthorized", code)
	}
	if got := e.scalarString("SELECT password_hash FROM users WHERE id = $1::uuid", user.ID); got != hashAfterChange {
		t.Fatal("旧重置令牌改掉了改密后的口令")
	}
	if got := e.scalarInt("SELECT count(*) FROM password_resets WHERE user_id = $1::uuid AND used_at IS NULL", user.ID); got != 0 {
		t.Fatalf("未用重置令牌 = %d, want 0", got)
	}
}

// 管理员重置口令后旧重置令牌不可用：reset-password 回 401。
func TestAdminPasswordResetInvalidatesResetTokensE2E(t *testing.T) {
	e := newAuthEnv(t)
	masterSession := phcLoginMaster(t, e, "revoke-admin-master@example.com", "master-pass-42")
	target := e.createUser("revoke-admin-target@example.com", "correct-horse")
	seedResetToken(t, e, target.ID, "admin-reset-old-token")

	resp, payload := e.do(http.MethodPost, "/api/users/"+target.ID+"/password-reset",
		map[string]string{"current_password": "master-pass-42"},
		map[string]string{"X-CSRF-Token": masterSession.CSRFToken})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("管理员重置口令 = %d, want 200; body=%q", resp.StatusCode, payload)
	}
	hashAfterReset := e.scalarString("SELECT password_hash FROM users WHERE id = $1::uuid", target.ID)

	oldResp, oldPayload := e.do(http.MethodPost, "/api/auth/reset-password",
		map[string]string{"token": "admin-reset-old-token", "new_password": "reset-password-3"}, nil)
	if oldResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("管理员重置后使用旧重置令牌 = %d, want 401; body=%q", oldResp.StatusCode, oldPayload)
	}
	if got := e.scalarString("SELECT password_hash FROM users WHERE id = $1::uuid", target.ID); got != hashAfterReset {
		t.Fatal("旧重置令牌改掉了管理员重置后的口令")
	}
}

// 停用用户即时吊销其会话；重新启用不复活旧 cookie；新登录正常；非停用变更不误踢。
func TestDisableUserRevokesSessionsE2E(t *testing.T) {
	e := newAuthEnv(t)
	masterSession := phcLoginMaster(t, e, "revoke-disable-master@example.com", "master-pass-42")
	user := e.createUser("revoke-disable-user@example.com", "correct-horse")

	oldClient := u1FreshClient(t)
	u1LoginOn(e, oldClient, "revoke-disable-user@example.com", "correct-horse")
	csrf := map[string]string{"X-CSRF-Token": masterSession.CSRFToken}

	// 非停用变更：改角色不误踢。
	resp, payload := e.do(http.MethodPatch, "/api/users/"+user.ID,
		map[string]any{"role": "admin", "current_password": "master-pass-42"}, csrf)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("改角色 = %d, want 200; body=%q", resp.StatusCode, payload)
	}
	if me, _ := u1Do(e, oldClient, http.MethodGet, "/api/auth/me", nil, ""); me.StatusCode != http.StatusOK {
		t.Fatalf("改角色后旧会话 = %d, want 200（不得误踢）", me.StatusCode)
	}
	// 恢复 user 角色并重复置 active：状态未变，不误踢。
	resp, payload = e.do(http.MethodPatch, "/api/users/"+user.ID,
		map[string]any{"role": "user", "status": "active", "current_password": "master-pass-42"}, csrf)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("角色恢复 = %d, want 200; body=%q", resp.StatusCode, payload)
	}
	if me, _ := u1Do(e, oldClient, http.MethodGet, "/api/auth/me", nil, ""); me.StatusCode != http.StatusOK {
		t.Fatalf("重复置 active 后旧会话 = %d, want 200（不得误踢）", me.StatusCode)
	}

	// 停用：会话必须被撤销。
	resp, payload = e.do(http.MethodPatch, "/api/users/"+user.ID,
		map[string]any{"status": "disabled", "current_password": "master-pass-42"}, csrf)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("停用 = %d, want 200; body=%q", resp.StatusCode, payload)
	}
	if got := e.scalarInt("SELECT count(*) FROM sessions WHERE user_id = $1::uuid AND revoked_at IS NOT NULL", user.ID); got == 0 {
		t.Fatal("停用用户后没有任何会话被撤销")
	}
	if me, _ := u1Do(e, oldClient, http.MethodGet, "/api/auth/me", nil, ""); me.StatusCode != http.StatusUnauthorized {
		t.Fatalf("停用后旧会话 = %d, want 401", me.StatusCode)
	}

	// 重新启用：旧 cookie 不得复活；新登录正常。
	resp, payload = e.do(http.MethodPatch, "/api/users/"+user.ID,
		map[string]any{"status": "active", "current_password": "master-pass-42"}, csrf)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("重新启用 = %d, want 200; body=%q", resp.StatusCode, payload)
	}
	if me, _ := u1Do(e, oldClient, http.MethodGet, "/api/auth/me", nil, ""); me.StatusCode != http.StatusUnauthorized {
		t.Fatalf("重新启用后旧 cookie = %d, want 401（旧会话不得复活）", me.StatusCode)
	}
	resp, payload = e.doAs(oldClient, http.MethodPost, "/api/auth/login",
		map[string]string{"email": "revoke-disable-user@example.com", "password": "correct-horse"}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("启用后新登录 = %d, want 200; body=%q", resp.StatusCode, payload)
	}
}
