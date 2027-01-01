package main

// 重认证顺序的端到端判据（真库、真 HTTP、真会话）：
//   - 无权用户调用 master/admin 写端点先拿 403，不触发 KDF、不写
//     auth.reauth_failed、不消耗再认证节流（连续 6 次也不会变 429）；
//   - 有权用户仍按原门形要求二次口令：缺失 400、错误 403、连续失败 429。
//
// # 归属
// cmd/server 是唯一可同时引用 adapters、app、entry 的位置。
//
// # 口径
// 缺 DSN 时整包跳过并打印横幅。每个用例独占一个 schema。

import (
	"net/http"
	"testing"
)

func TestReauthOrderRoleBeforePasswordE2E(t *testing.T) {
	e := newAuthEnv(t)
	phcLoginMaster(t, e, "order-master@example.com", "master-pass-42")
	user := e.createUser("order-user@example.com", "correct-horse")

	// 普通用户用错误口令连续打 6 次 PATCH /api/users/{id}：
	// 角色门在先 -> 每次 403，不写 auth.reauth_failed，不会到 429。
	userClient := u1FreshClient(t)
	userSession := u1LoginOn(e, userClient, "order-user@example.com", "correct-horse")
	userCSRF := map[string]string{"X-CSRF-Token": userSession.CSRFToken}
	for i := 1; i <= 6; i++ {
		resp, payload := e.doAs(userClient, http.MethodPatch, "/api/users/"+user.ID,
			map[string]any{"role": "admin", "current_password": "wrong-pass-42"}, userCSRF)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("第 %d 次无权 PATCH = %d, want 403; body=%q", i, resp.StatusCode, payload)
		}
		if code, _ := errorCode(t, payload); code != "forbidden" {
			t.Fatalf("第 %d 次无权 PATCH code = %q, want forbidden", i, code)
		}
	}
	if got := e.scalarInt("SELECT count(*) FROM audit_logs WHERE action = 'auth.reauth_failed'"); got != 0 {
		t.Fatalf("无权用户触发了 %d 条 auth.reauth_failed 审计，want 0", got)
	}

	// 账号批量端点同样先判角色：普通用户 403 且不扣 account-actions 桶。
	resp, payload := e.doAs(userClient, http.MethodPost, "/api/accounts/batch",
		map[string]any{"action": "pause", "ids": []string{}, "current_password": "wrong-pass-42"}, userCSRF)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("普通用户批量 = %d, want 403; body=%q", resp.StatusCode, payload)
	}
	if got := e.scalarInt("SELECT count(*) FROM audit_logs WHERE action = 'auth.reauth_failed'"); got != 0 {
		t.Fatalf("批量无权请求后 auth.reauth_failed = %d, want 0", got)
	}

	// 有权 master 仍被要求二次口令：缺失 400、错误 403。
	masterClient := u1FreshClient(t)
	masterSession := u1LoginOn(e, masterClient, "order-master@example.com", "master-pass-42")
	masterCSRF := map[string]string{"X-CSRF-Token": masterSession.CSRFToken}
	resp, payload = e.doAs(masterClient, http.MethodPatch, "/api/users/"+user.ID,
		map[string]any{"role": "admin"}, masterCSRF)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("master 缺口令 = %d, want 400; body=%q", resp.StatusCode, payload)
	}
	resp, payload = e.doAs(masterClient, http.MethodPatch, "/api/users/"+user.ID,
		map[string]any{"role": "admin", "current_password": "wrong-pass-42"}, masterCSRF)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("master 错口令 = %d, want 403; body=%q", resp.StatusCode, payload)
	}
	if got := e.scalarInt("SELECT count(*) FROM audit_logs WHERE action = 'auth.reauth_failed'"); got != 1 {
		t.Fatalf("master 错口令后 auth.reauth_failed = %d, want 1", got)
	}
}
