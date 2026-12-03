package main

// 协议版本落库（Phase 1，迁移 00035）在真装配上的 e2e。
//
// # 功能
// 钉住两条用户可见不变式：
//  1. 公开注册成功后，users 行携带当前协议版本与同意时刻，
//     auth.register 审计仍含版本 detail；
//  2. master 建号不经同意门，协议列为 0/0/NULL＝「未接受」，
//     注册行与建号行可据三列区分。
//
// # 口径
// 版本常量取 app/auth 的 TermsVersion/PrivacyVersion，不在测试里复制数字。
// 拒绝形状不建半套行（陈旧版本 409 且 users 无行）已由 s05 覆盖，
// 本文件不重复钉；audit detail 是 text 列，按 ::jsonb 提取比较。

import (
	"net/http"
	"testing"

	appauth "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/auth"
)

// 注册路径：三列与同意时刻同事务落库，审计 detail 保留版本。
func TestRegisterPersistsTermsVersions(t *testing.T) {
	e := newAuthEnv(t)
	csrf := s05Master(t, e)
	s05SetRegistration(t, e, csrf, true)

	resp, payload := s05Do(t, e, s05Client(t), http.MethodPost, "/api/auth/register",
		s05RegisterBody("tos-persist@example.com", s05Password), nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register = %d, want 201; body=%q", resp.StatusCode, payload)
	}

	if got := e.scalarInt(
		"SELECT terms_version FROM users WHERE email = $1", "tos-persist@example.com"); got != appauth.TermsVersion {
		t.Fatalf("terms_version = %d, want %d", got, appauth.TermsVersion)
	}
	if got := e.scalarInt(
		"SELECT privacy_version FROM users WHERE email = $1", "tos-persist@example.com"); got != appauth.PrivacyVersion {
		t.Fatalf("privacy_version = %d, want %d", got, appauth.PrivacyVersion)
	}
	if got := e.scalarInt(`SELECT count(*) FROM users
		WHERE email = $1 AND terms_accepted_at IS NOT NULL`, "tos-persist@example.com"); got != 1 {
		t.Fatalf("terms_accepted_at set rows = %d, want 1", got)
	}
	if got := e.scalarInt(`SELECT count(*) FROM audit_logs
		WHERE action = 'auth.register'
		  AND detail::jsonb->>'terms_version' = '1'
		  AND detail::jsonb->>'privacy_version' = '1'`); got != 1 {
		t.Fatalf("auth.register audits with version detail = %d, want 1", got)
	}
}

// master 建号路径：协议列留 0/0/NULL，即未接受。
func TestMasterCreateLeavesTermsUnaccepted(t *testing.T) {
	e := newAuthEnv(t)
	csrf := s05Master(t, e)

	resp, payload := e.do(http.MethodPost, "/api/users", map[string]any{
		"email":            "tos-created@example.com",
		"password":         s05Password,
		"role":             "user",
		"current_password": "master-password-9!",
	}, map[string]string{"X-CSRF-Token": csrf})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create user = %d, want 201; body=%q", resp.StatusCode, payload)
	}

	if got := e.scalarInt(`SELECT count(*) FROM users
		WHERE email = $1 AND terms_version = 0 AND privacy_version = 0
		  AND terms_accepted_at IS NULL`, "tos-created@example.com"); got != 1 {
		t.Fatalf("created-without-acceptance rows with 0/0/NULL = %d, want 1", got)
	}
}
