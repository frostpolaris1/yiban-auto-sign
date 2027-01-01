package main

// 认证端点的端到端测试。真库、真 HTTP、真 cookie。
//
// # 功能
// 覆盖 E-20 至 E-25 与「改密撤销旧会话」。
// 本文件**不**测性能，**不**复制仓储层用例。
//
// # 归属
// cmd/server 是唯一可同时引用 adapters、app、entry 的位置。
// 故 HTTP 与真库的组合测试落在这里。
//
// # 口径
// 缺 DSN 时整包跳过，并打印横幅。CI 缺 DSN 即失败。
// 每个测试独占一个 schema，互不依赖。

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/config"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/pg"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/assembly"
	coreauth "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/auth"
	coreuser "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/user"
)

const authDSNEnv = "YIBAN_TEST_DATABASE_URL"

// 与 werkzeug scrypt 参数同形的固定向量。
// 向量由 Python hashlib.scrypt 生成，不是本仓代码算出。
const (
	legacyScryptHash = "scrypt:65536:8:1$testsalt12345678$b0e015afcf201322238638333e5680cb8a0cb7ac1e223bb488289c6a6156e3aa5a128ee8f9ba94ef3813684f5237992c248f9beb23f4fc946bcf25278795abf8"
	legacyPassword   = "legacy-pass"
)

var authTestPepper = []byte("0123456789abcdef0123456789abcdef")

// authTestCredentialKey 是凭据加密的固定 32 字节钥。
// 它与 pepper 不同源：轮换 pepper 不得导致凭据不可解密。
var authTestCredentialKey = []byte("fedcba9876543210fedcba9876543210")

// TestMain 让缺库显性可见。
func TestMain(m *testing.M) {
	if strings.TrimSpace(os.Getenv(authDSNEnv)) == "" {
		if strings.TrimSpace(os.Getenv("CI")) != "" {
			fmt.Fprintf(os.Stderr, "\nFAIL: %s is not set in CI. The auth e2e tests "+
				"DID NOT RUN. An unset database is never a green result.\n\n", authDSNEnv)
			os.Exit(1)
		}
		_, _ = fmt.Fprintf(os.Stdout, "\n"+
			"**********************************************************************\n"+
			"* SKIP: %s is not set.\n"+
			"* The auth e2e tests in cmd/server DID NOT RUN.\n"+
			"* An unset database is never a green result.\n"+
			"**********************************************************************\n\n", authDSNEnv)
	}
	os.Exit(m.Run())
}

type authEnv struct {
	t       *testing.T
	ctx     context.Context
	schema  string
	admin   *pg.DB
	stack   *assembly.Stack
	db      *pg.DB
	users   *pg.UserRepo
	resets  *pg.PasswordResetRepo
	client  *http.Client
	baseURL string
	httpSrv *httptest.Server
}

func newAuthEnv(t *testing.T) *authEnv {
	return newAuthEnvWith(t, nil, nil)
}

// lockStartupSerial 在专用连接上等跨包串行键，返回释放函数。
// 启动锁按数据库生效，schema 隔离不了；cmd/server 的每个真装配
// 在 env 生命周期内持这把锁，与 pg/assembly 的启动锁用例互斥。
// 用 try 轮询而非阻塞等锁：卡住的等待也要能被 ctx 中止。
func lockStartupSerial(t *testing.T, dsn string) func() {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect serial connection: %v", err)
	}
	for {
		var acquired bool
		if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", pg.TestSerialLockKey).Scan(&acquired); err != nil {
			_ = conn.Close(context.Background())
			t.Fatalf("try serial advisory lock: %v", err)
		}
		if acquired {
			break
		}
		select {
		case <-ctx.Done():
			_ = conn.Close(context.Background())
			t.Fatalf("serial advisory lock not granted within 2m: %v", ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
	var once sync.Once
	return func() { once.Do(func() { _ = conn.Close(context.Background()) }) }
}

// newAuthEnvWith 在默认装配上应用配置改写与日志注入。
// mutate 为 nil 时不改配置；logger 为 nil 时丢弃日志。
func newAuthEnvWith(t *testing.T, mutate func(*config.Config), logger *slog.Logger) *authEnv {
	t.Helper()
	base := strings.TrimSpace(os.Getenv(authDSNEnv))
	if base == "" {
		t.Skip("SKIP: " + authDSNEnv + " is not set. Auth e2e DID NOT RUN.")
	}
	// 串行键先于 Build 取得，随 env 关闭释放；否则 go test 并行跑包时
	// 会与 pg/assembly 的启动锁用例互抢同一把锁。
	releaseSerial := lockStartupSerial(t, base)
	t.Cleanup(releaseSerial)
	ctx := t.Context()
	schema := "authtest_" + randomHex(8)

	admin, err := pg.Open(ctx, pg.Options{DSN: base, MaxConns: 1, StatementTimeout: 30 * time.Second})
	if err != nil {
		t.Fatalf("open admin connection: %v", err)
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		admin.Close()
		t.Fatalf("create schema %s: %v", schema, err)
	}

	cfg := &config.Config{
		Env:             "test",
		DatabaseURL:     withSearchPath(base, schema),
		InsecureCookies: true,
		HashPepper:      authTestPepper,
		CredentialKey:   authTestCredentialKey,
		PhotoDir:        t.TempDir(),
	}
	if mutate != nil {
		mutate(cfg)
	}
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	stack, err := assembly.Build(cfg, logger)
	if err != nil {
		releaseSerial()
		_, _ = admin.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
		admin.Close()
		t.Fatalf("build stack: %v", err)
	}
	// 串行键随 Stack.Close 释放：测试中途手动收尾（如 s05 再建 fresh env）
	// 时，下一个 env 才能取得它；重复关闭是幂等的。
	closeStack := stack.Close
	stack.Close = func() {
		closeStack()
		releaseSerial()
	}
	t.Cleanup(stack.Close)
	// 配额批 r4r：生产缺省是 1/1（master 自用紧档）。既有 e2e 的多用户/
	// 多账号场景在夹具里先把两键抬到 10000/10000（store 注入，与写面同源：
	// settings 覆盖行）；验证缺省 1/1 的用例自行删行，见 quota_e2e_test.go。
	seedQuota(t, ctx, stack.DB, 10000, 10000)

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookie jar: %v", err)
	}
	srv := httptest.NewServer(stack.Engine)
	env := &authEnv{
		t:       t,
		ctx:     ctx,
		schema:  schema,
		admin:   admin,
		stack:   stack,
		db:      stack.DB,
		users:   pg.NewUserRepo(stack.DB),
		resets:  pg.NewPasswordResetRepo(stack.DB),
		client:  &http.Client{Jar: jar, Timeout: 10 * time.Second},
		baseURL: srv.URL,
		httpSrv: srv,
	}
	t.Cleanup(func() {
		srv.Close()
		stack.Close()
		dropCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := admin.Exec(dropCtx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE"); err != nil {
			t.Logf("drop schema %s: %v", schema, err)
		}
		admin.Close()
	})
	return env
}

func withSearchPath(dsn, schema string) string {
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return dsn + sep + "search_path=" + schema
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("auth e2e: cannot read random bytes: " + err.Error())
	}
	return hex.EncodeToString(b)
}

func (e *authEnv) createUser(email, password string) coreuser.Record {
	e.t.Helper()
	hash, err := coreauth.HashPassword(password)
	if err != nil {
		e.t.Fatalf("hash password: %v", err)
	}
	return e.createUserWithHash(email, hash)
}

func (e *authEnv) createUserWithHash(email, hash string) coreuser.Record {
	e.t.Helper()
	var rec coreuser.Record
	err := e.db.InTx(e.ctx, func(ctx context.Context) error {
		var err error
		rec, err = e.users.Create(ctx, coreuser.New{
			Email:        email,
			PasswordHash: hash,
			Role:         coreauth.RoleUser,
		}, 10000)
		return err
	})
	if err != nil {
		e.t.Fatalf("create user %s: %v", email, err)
	}
	return rec
}

// do 用默认客户端发一次 JSON 请求并读完全部响应体。
func (e *authEnv) do(method, path string, body any, headers map[string]string) (*http.Response, []byte) {
	e.t.Helper()
	return e.doAs(e.client, method, path, body, headers)
}

type sessionUserBody struct {
	ID                 string `json:"id"`
	Email              string `json:"email"`
	Role               string `json:"role"`
	Status             string `json:"status"`
	MustChangePassword bool   `json:"must_change_password"`
	CSRFToken          string `json:"csrf_token"`
}

func (e *authEnv) login(email, password string) (*http.Response, sessionUserBody) {
	e.t.Helper()
	resp, payload := e.do(http.MethodPost, "/api/auth/login",
		map[string]string{"email": email, "password": password}, nil)
	var body sessionUserBody
	if resp.StatusCode == http.StatusOK {
		if err := json.Unmarshal(payload, &body); err != nil {
			e.t.Fatalf("decode login body: %v; body=%q", err, payload)
		}
	}
	return resp, body
}

func (e *authEnv) scalarInt(sql string, args ...any) int64 {
	e.t.Helper()
	v, err := e.db.QueryInt64(e.ctx, sql, args...)
	if err != nil {
		e.t.Fatalf("query %q: %v", sql, err)
	}
	return v
}

func (e *authEnv) scalarString(sql string, args ...any) string {
	e.t.Helper()
	v, err := e.db.QueryString(e.ctx, sql, args...)
	if err != nil {
		e.t.Fatalf("query %q: %v", sql, err)
	}
	return v
}

func errorCode(t *testing.T, payload []byte) (code, message string) {
	t.Helper()
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(payload, &env); err != nil {
		t.Fatalf("decode error envelope: %v; body=%q", err, payload)
	}
	return env.Error.Code, env.Error.Message
}

// --- E-20：正确口令登录 ------------------------------------------------

// 模拟真实用户：输入邮箱与口令，拿到会话 cookie，然后读自己的资料。
// 断言用户可见结果：登录 200、me 可用、Cookie 是 HttpOnly 且 SameSite=Lax。
func TestE20LoginWithCorrectPassword(t *testing.T) {
	e := newAuthEnv(t)
	user := e.createUser("alice@example.com", "correct-horse")

	resp, body := e.login("alice@example.com", "correct-horse")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login status = %d, want 200; body=%+v", resp.StatusCode, body)
	}
	if body.ID != user.ID || body.Email != "alice@example.com" || body.Role != "user" {
		t.Fatalf("login body = %+v", body)
	}
	if body.CSRFToken == "" {
		t.Fatal("login body has no csrf_token")
	}

	cookie := findCookie(resp, coreauth.InsecureCookieName)
	if cookie == nil {
		t.Fatalf("login response has no %s cookie", coreauth.InsecureCookieName)
	}
	if !cookie.HttpOnly {
		t.Fatal("session cookie is not HttpOnly")
	}
	if cookie.Secure {
		t.Fatal("development session cookie must not set Secure")
	}
	if cookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("cookie SameSite = %v, want Lax", cookie.SameSite)
	}
	if cookie.Path != "/" {
		t.Fatalf("cookie Path = %q, want /", cookie.Path)
	}
	if cookie.Value == "" {
		t.Fatal("session cookie value is empty")
	}

	meResp, mePayload := e.do(http.MethodGet, "/api/auth/me", nil, nil)
	if meResp.StatusCode != http.StatusOK {
		t.Fatalf("me status = %d, want 200; body=%q", meResp.StatusCode, mePayload)
	}
	var me sessionUserBody
	if err := json.Unmarshal(mePayload, &me); err != nil {
		t.Fatalf("decode me: %v", err)
	}
	if me.Email != "alice@example.com" {
		t.Fatalf("me email = %q", me.Email)
	}
	if strings.Contains(string(mePayload), cookie.Value) {
		t.Fatal("me response leaked the session token")
	}

	if got := e.scalarInt("SELECT count(*) FROM audit_logs WHERE action = 'auth.login'"); got != 1 {
		t.Fatalf("auth.login audit rows = %d, want 1", got)
	}
	label := e.scalarString("SELECT actor_label FROM audit_logs WHERE action = 'auth.login'")
	if label != "a***@example.com" {
		t.Fatalf("actor_label = %q, want the masked email", label)
	}
}

func findCookie(resp *http.Response, name string) *http.Cookie {
	for _, c := range resp.Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// --- E-21：错误口令与未知用户不可区分 ----------------------------------

// 模拟真实用户：先输错口令，再用不存在的邮箱登录。
// 断言用户可见结果：两次 401、同文案；审计留痕且详情无邮箱。
func TestE21LoginFailuresAreIndistinguishable(t *testing.T) {
	e := newAuthEnv(t)
	e.createUser("bob@example.com", "correct-horse")

	wrongResp, wrongPayload := e.do(http.MethodPost, "/api/auth/login",
		map[string]string{"email": "bob@example.com", "password": "wrong"}, nil)
	unknownResp, unknownPayload := e.do(http.MethodPost, "/api/auth/login",
		map[string]string{"email": "nobody@example.com", "password": "wrong"}, nil)

	if wrongResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong password status = %d, want 401; body=%q", wrongResp.StatusCode, wrongPayload)
	}
	if unknownResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unknown user status = %d, want 401; body=%q", unknownResp.StatusCode, unknownPayload)
	}
	wrongCode, wrongMessage := errorCode(t, wrongPayload)
	unknownCode, unknownMessage := errorCode(t, unknownPayload)
	if wrongCode != "unauthorized" || unknownCode != "unauthorized" {
		t.Fatalf("codes = %q and %q, want unauthorized", wrongCode, unknownCode)
	}
	if wrongMessage != unknownMessage {
		t.Fatalf("messages differ: %q and %q", wrongMessage, unknownMessage)
	}

	if got := e.scalarInt("SELECT count(*) FROM audit_logs WHERE action = 'auth.login_failed'"); got != 2 {
		t.Fatalf("auth.login_failed rows = %d, want 2", got)
	}
	details := e.scalarString(
		"SELECT coalesce(string_agg(detail, '|' ORDER BY id), '') FROM audit_logs WHERE action = 'auth.login_failed'")
	if strings.Contains(details, "bob@example.com") || strings.Contains(details, "nobody@example.com") {
		t.Fatalf("audit detail leaked an email: %q", details)
	}
	if strings.Contains(details, "@") {
		t.Fatalf("audit detail contains an address-like value: %q", details)
	}
}

// --- E-22：带会话但无 CSRF 的登出 --------------------------------------

// 模拟真实用户：登录后用不带 X-CSRF-Token 的请求登出。
// 断言用户可见结果：403，且会话仍然有效。
func TestE22LogoutWithoutCSRFIsForbidden(t *testing.T) {
	e := newAuthEnv(t)
	e.createUser("carol@example.com", "correct-horse")
	resp, _ := e.login("carol@example.com", "correct-horse")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login status = %d", resp.StatusCode)
	}

	logoutResp, payload := e.do(http.MethodPost, "/api/auth/logout", nil, nil)
	if logoutResp.StatusCode != http.StatusForbidden {
		t.Fatalf("logout without CSRF status = %d, want 403; body=%q", logoutResp.StatusCode, payload)
	}
	if code, _ := errorCode(t, payload); code != "forbidden" {
		t.Fatalf("logout error code = %q, want forbidden", code)
	}
	if got := e.scalarInt("SELECT count(*) FROM sessions WHERE revoked_at IS NOT NULL"); got != 0 {
		t.Fatalf("rejected logout revoked %d sessions", got)
	}
}

// --- E-23：登出后会话不可用 --------------------------------------------

// 模拟真实用户：登录、带 CSRF 登出，再读自己的资料。
// 断言用户可见结果：登出 204、me 401、会话行已撤销。
func TestE23LogoutRevokesSession(t *testing.T) {
	e := newAuthEnv(t)
	e.createUser("dave@example.com", "correct-horse")
	_, body := e.login("dave@example.com", "correct-horse")
	if body.CSRFToken == "" {
		t.Fatal("login returned no CSRF token")
	}

	logoutResp, logoutPayload := e.do(http.MethodPost, "/api/auth/logout", nil,
		map[string]string{"X-CSRF-Token": body.CSRFToken})
	if logoutResp.StatusCode != http.StatusNoContent {
		t.Fatalf("logout status = %d, want 204; body=%q", logoutResp.StatusCode, logoutPayload)
	}
	meResp, mePayload := e.do(http.MethodGet, "/api/auth/me", nil, nil)
	if meResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("me after logout status = %d, want 401; body=%q", meResp.StatusCode, mePayload)
	}
	if got := e.scalarInt("SELECT count(*) FROM sessions WHERE revoked_at IS NOT NULL"); got != 1 {
		t.Fatalf("revoked session rows = %d, want 1", got)
	}
}

// --- E-24：重置令牌只能使用一次 ----------------------------------------

// 模拟真实用户：用重置令牌改密，再用同一令牌改第二次。
// 断言用户可见结果：第一次 204，第二次 401，第二次未改口令。
func TestE24ResetTokenIsSingleUse(t *testing.T) {
	e := newAuthEnv(t)
	user := e.createUser("erin@example.com", "correct-horse")
	token := "reset-once-token-0123456789"
	now := time.Now().UTC()
	if _, err := e.resets.Create(e.ctx, coreauth.NewPasswordReset{
		UserID:    user.ID,
		TokenHash: coreauth.HashToken(token),
		Now:       now,
		ExpiresAt: now.Add(30 * time.Minute),
	}); err != nil {
		t.Fatalf("create reset token: %v", err)
	}

	firstResp, firstPayload := e.do(http.MethodPost, "/api/auth/reset-password",
		map[string]string{"token": token, "new_password": "first-new-password"}, nil)
	if firstResp.StatusCode != http.StatusNoContent {
		t.Fatalf("first reset status = %d, want 204; body=%q", firstResp.StatusCode, firstPayload)
	}
	hashAfterFirst := e.scalarString("SELECT password_hash FROM users WHERE id = $1", user.ID)
	if !strings.HasPrefix(hashAfterFirst, "$argon2id$") {
		t.Fatalf("password_hash after reset = %q, want argon2id", hashAfterFirst)
	}

	secondResp, secondPayload := e.do(http.MethodPost, "/api/auth/reset-password",
		map[string]string{"token": token, "new_password": "second-new-password"}, nil)
	if secondResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("second reset status = %d, want 401; body=%q", secondResp.StatusCode, secondPayload)
	}
	if code, _ := errorCode(t, secondPayload); code != "unauthorized" {
		t.Fatalf("second reset code = %q, want unauthorized", code)
	}
	if got := e.scalarString("SELECT password_hash FROM users WHERE id = $1", user.ID); got != hashAfterFirst {
		t.Fatal("a reused reset token changed the password")
	}
	if got := e.scalarInt("SELECT count(*) FROM password_resets WHERE used_at IS NOT NULL"); got != 1 {
		t.Fatalf("used reset rows = %d, want 1", got)
	}
}

// --- 重置令牌互斥：消费一个令牌即失效同用户其余令牌 --------------------

// 模拟真实用户：同一账号先后拿到两个重置令牌。
// 断言用户可见结果：第一个改密成功；第二个按既有失效语义回 401，
// 且没有改掉第一个令牌写入的口令。
// 另一账号的令牌不受影响；弱口令失败的回滚不消耗令牌。
func TestResetTokenInvalidatesSiblings(t *testing.T) {
	e := newAuthEnv(t)
	owner := e.createUser("sibling-owner@example.com", "correct-horse")
	other := e.createUser("sibling-other@example.com", "correct-horse")
	now := time.Now().UTC()

	create := func(userID, token string) {
		t.Helper()
		if _, err := e.resets.Create(e.ctx, coreauth.NewPasswordReset{
			UserID:    userID,
			TokenHash: coreauth.HashToken(token),
			Now:       now,
			ExpiresAt: now.Add(30 * time.Minute),
		}); err != nil {
			t.Fatalf("create reset token %s: %v", token, err)
		}
	}
	create(owner.ID, "sibling-first-token")
	create(owner.ID, "sibling-second-token")
	create(other.ID, "other-only-token")

	firstResp, firstPayload := e.do(http.MethodPost, "/api/auth/reset-password",
		map[string]string{"token": "sibling-first-token", "new_password": "first-new-password"}, nil)
	if firstResp.StatusCode != http.StatusNoContent {
		t.Fatalf("first reset = %d, want 204; body=%q", firstResp.StatusCode, firstPayload)
	}
	hashAfterFirst := e.scalarString("SELECT password_hash FROM users WHERE id = $1", owner.ID)

	secondResp, secondPayload := e.do(http.MethodPost, "/api/auth/reset-password",
		map[string]string{"token": "sibling-second-token", "new_password": "second-new-password"}, nil)
	if secondResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("sibling reset = %d, want 401; body=%q", secondResp.StatusCode, secondPayload)
	}
	if code, _ := errorCode(t, secondPayload); code != "unauthorized" {
		t.Fatalf("sibling reset code = %q, want unauthorized", code)
	}
	if got := e.scalarString("SELECT password_hash FROM users WHERE id = $1", owner.ID); got != hashAfterFirst {
		t.Fatal("a sibling reset token changed the password")
	}

	// 边界：另一个用户的令牌仍可用。
	otherResp, otherPayload := e.do(http.MethodPost, "/api/auth/reset-password",
		map[string]string{"token": "other-only-token", "new_password": "other-new-password"}, nil)
	if otherResp.StatusCode != http.StatusNoContent {
		t.Fatalf("another user's reset = %d, want 204; body=%q", otherResp.StatusCode, otherPayload)
	}

	// 弱口令失败整体回滚：令牌不被消费，随后仍可用。
	weakUser := e.createUser("sibling-weak@example.com", "correct-horse")
	create(weakUser.ID, "weak-token")
	weakResp, weakPayload := e.do(http.MethodPost, "/api/auth/reset-password",
		map[string]string{"token": "weak-token", "new_password": "short"}, nil)
	if weakResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("weak reset = %d, want 400; body=%q", weakResp.StatusCode, weakPayload)
	}
	retryResp, retryPayload := e.do(http.MethodPost, "/api/auth/reset-password",
		map[string]string{"token": "weak-token", "new_password": "strong-enough-password"}, nil)
	if retryResp.StatusCode != http.StatusNoContent {
		t.Fatalf("retry after weak reset = %d, want 204; body=%q", retryResp.StatusCode, retryPayload)
	}
}

// --- E-25：旧 scrypt 用户登录后透明升级 --------------------------------

// 模拟真实用户：旧库用户用原口令登录。
// 断言用户可见结果：登录成功，库内变为 argon2id，再次登录仍成功。
func TestE25LegacyScryptIsUpgraded(t *testing.T) {
	e := newAuthEnv(t)
	user := e.createUserWithHash("frank@example.com", legacyScryptHash)

	resp, body := e.login("frank@example.com", legacyPassword)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("legacy login status = %d, want 200", resp.StatusCode)
	}
	if body.ID != user.ID {
		t.Fatalf("legacy login returned user %s, want %s", body.ID, user.ID)
	}
	upgraded := e.scalarString("SELECT password_hash FROM users WHERE id = $1", user.ID)
	if !strings.HasPrefix(upgraded, "$argon2id$") {
		t.Fatalf("password_hash after login = %q, want argon2id", upgraded)
	}
	if upgraded == legacyScryptHash {
		t.Fatal("password_hash was not rewritten")
	}

	again, _ := e.login("frank@example.com", legacyPassword)
	if again.StatusCode != http.StatusOK {
		t.Fatalf("second login status = %d, want 200", again.StatusCode)
	}
}

// --- 口令重置撤销全部旧会话 --------------------------------------------

// 模拟真实用户：在一台设备登录，然后用重置令牌改密。
// 断言用户可见结果：旧 cookie 立即失效，会话行已撤销。
func TestResetRevokesEverySession(t *testing.T) {
	e := newAuthEnv(t)
	user := e.createUser("grace@example.com", "correct-horse")
	loginResp, _ := e.login("grace@example.com", "correct-horse")
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("login status = %d", loginResp.StatusCode)
	}

	token := "reset-revoke-token-0123456789"
	now := time.Now().UTC()
	if _, err := e.resets.Create(e.ctx, coreauth.NewPasswordReset{
		UserID:    user.ID,
		TokenHash: coreauth.HashToken(token),
		Now:       now,
		ExpiresAt: now.Add(30 * time.Minute),
	}); err != nil {
		t.Fatalf("create reset token: %v", err)
	}
	resetResp, payload := e.do(http.MethodPost, "/api/auth/reset-password",
		map[string]string{"token": token, "new_password": "after-reset-password"}, nil)
	if resetResp.StatusCode != http.StatusNoContent {
		t.Fatalf("reset status = %d, want 204; body=%q", resetResp.StatusCode, payload)
	}

	meResp, mePayload := e.do(http.MethodGet, "/api/auth/me", nil, nil)
	if meResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("me after reset status = %d, want 401; body=%q", meResp.StatusCode, mePayload)
	}
	if got := e.scalarInt("SELECT count(*) FROM sessions WHERE user_id = $1 AND revoked_at IS NULL", user.ID); got != 0 {
		t.Fatalf("live session rows after reset = %d, want 0", got)
	}
	if got := e.scalarInt("SELECT count(*) FROM audit_logs WHERE action = 'auth.password_reset'"); got != 1 {
		t.Fatalf("auth.password_reset rows = %d, want 1", got)
	}
}

// --- 审计与会话同事务 --------------------------------------------------

// 模拟真实用户：审计表坏掉时用正确口令登录。
// 断言用户可见结果：登录失败（5xx），且服务端**没有**留下会话。
// 审计完整性是自持项：会话不得先于审计提交。
func TestLoginRollsBackSessionWhenAuditFails(t *testing.T) {
	e := newAuthEnv(t)
	e.createUser("ivy@example.com", "correct-horse")

	if _, err := e.db.Exec(e.ctx, "ALTER TABLE audit_logs RENAME TO audit_logs_muted"); err != nil {
		t.Fatalf("mute audit_logs: %v", err)
	}
	restored := false
	restore := func() {
		if restored {
			return
		}
		restored = true
		if _, err := e.db.Exec(context.Background(),
			"ALTER TABLE audit_logs_muted RENAME TO audit_logs"); err != nil {
			t.Errorf("restore audit_logs: %v", err)
		}
	}
	t.Cleanup(restore)

	resp, payload := e.do(http.MethodPost, "/api/auth/login",
		map[string]string{"email": "ivy@example.com", "password": "correct-horse"}, nil)
	if resp.StatusCode < 500 {
		t.Fatalf("login with a broken audit table = %d, want 5xx; body=%q", resp.StatusCode, payload)
	}
	if got := e.scalarInt("SELECT count(*) FROM sessions"); got != 0 {
		t.Fatalf("sessions after a failed audit write = %d, want 0; the session must roll back", got)
	}

	// 恢复审计表后同一账号必须能登录：证明上面的失败只是审计故障所致。
	restore()
	again, body := e.login("ivy@example.com", "correct-horse")
	if again.StatusCode != http.StatusOK {
		t.Fatalf("login after restoring audit_logs = %d, want 200; body=%+v", again.StatusCode, body)
	}
	if got := e.scalarInt("SELECT count(*) FROM sessions"); got != 1 {
		t.Fatalf("sessions after a successful login = %d, want 1", got)
	}
}

// --- 禁用用户不可登录 --------------------------------------------------

// 模拟真实用户：账号被停用后仍用正确口令登录。
// 断言用户可见结果：401，且不签发会话。
func TestDisabledUserCannotLogIn(t *testing.T) {
	e := newAuthEnv(t)
	user := e.createUser("judy@example.com", "correct-horse")
	if err := e.users.SetStatus(e.ctx, user.ID, coreauth.StatusDisabled, time.Now().UTC()); err != nil {
		t.Fatalf("disable user: %v", err)
	}

	resp, payload := e.do(http.MethodPost, "/api/auth/login",
		map[string]string{"email": "judy@example.com", "password": "correct-horse"}, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("disabled user login = %d, want 401; body=%q", resp.StatusCode, payload)
	}
	if code, _ := errorCode(t, payload); code != "unauthorized" {
		t.Fatalf("disabled user login code = %q, want unauthorized", code)
	}
	if got := e.scalarInt("SELECT count(*) FROM sessions WHERE user_id = $1", user.ID); got != 0 {
		t.Fatalf("sessions for a disabled user = %d, want 0", got)
	}
}

// --- 忘记口令不泄露账号是否存在 ----------------------------------------

// 模拟真实用户：分别对已知与未知邮箱发起重置。
// 断言用户可见结果：两次都 204；只有已知账号产生令牌行。
func TestForgotPasswordDoesNotRevealExistence(t *testing.T) {
	e := newAuthEnv(t)
	e.createUser("heidi@example.com", "correct-horse")

	knownResp, knownPayload := e.do(http.MethodPost, "/api/auth/forgot-password",
		map[string]string{"email": "heidi@example.com"}, nil)
	unknownResp, unknownPayload := e.do(http.MethodPost, "/api/auth/forgot-password",
		map[string]string{"email": "absent@example.com"}, nil)

	if knownResp.StatusCode != http.StatusNoContent || unknownResp.StatusCode != http.StatusNoContent {
		t.Fatalf("forgot status = %d and %d, want 204; bodies=%q / %q",
			knownResp.StatusCode, unknownResp.StatusCode, knownPayload, unknownPayload)
	}
	if got := e.scalarInt("SELECT count(*) FROM password_resets"); got != 1 {
		t.Fatalf("reset rows = %d, want 1", got)
	}
	if got := e.scalarInt("SELECT count(*) FROM audit_logs WHERE action LIKE 'auth.%'"); got != 0 {
		t.Fatalf("forgot-password wrote %d auth audit rows; the action is not in the vocabulary", got)
	}
}

// --- 登录失败洪水不得锁死 forgot/restore --------------------------------

// 模拟攻击者：用错误口令把登录账号桶打满。
// 断言用户可见结果：同邮箱的 forgot 仍回 204，restore 仍走到用例（401），
// 都不被登录桶的 429 连带锁死。
func TestLoginFailureFloodDoesNotLockForgotOrRestore(t *testing.T) {
	e := newAuthEnvWith(t, func(cfg *config.Config) {
		cfg.RateLimitEnabled = true
		cfg.RateIPPerMin = 1000
		cfg.RateIPBurst = 1000
		cfg.RateAccountPerMin = 1
		cfg.RateAccountBurst = 1
		cfg.RateCreatePerMin = 1000
		cfg.RateCreateBurst = 1000
		cfg.RateExportPerMin = 1000
		cfg.RateExportBurst = 1000
	}, nil)
	e.createUser("flood@example.com", "correct-horse")

	first, _ := e.login("flood@example.com", "wrong-password")
	if first.StatusCode != http.StatusUnauthorized {
		t.Fatalf("first login = %d, want 401", first.StatusCode)
	}
	second, _ := e.login("flood@example.com", "wrong-password")
	if second.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("second login = %d, want 429", second.StatusCode)
	}

	// forgot 有自己的桶：登录桶打满后仍应走到用例并回 204。
	forgotResp, forgotPayload := e.do(http.MethodPost, "/api/auth/forgot-password",
		map[string]string{"email": "flood@example.com"}, nil)
	if forgotResp.StatusCode != http.StatusNoContent {
		t.Fatalf("forgot after login flood = %d, want 204; body=%q", forgotResp.StatusCode, forgotPayload)
	}

	// restore 也有自己的桶：活跃用户走「不存在」路径回 401，而不是 429。
	restoreResp, restorePayload := e.do(http.MethodPost, "/api/me/restore",
		map[string]string{"email": "flood@example.com", "password": "wrong-password"}, nil)
	if restoreResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("restore after login flood = %d, want 401 (not 429); body=%q",
			restoreResp.StatusCode, restorePayload)
	}
}

// --- 会话记录客户端来源摘要 --------------------------------------------

// 模拟真实用户：带自定义 User-Agent 登录，然后登出。
// 断言用户可见结果：会话行的 ip_hash/user_agent_hash 非 NULL 且与预期摘要一致；
// 登出撤销后摘要列不被改写。
func TestLoginRecordsSessionClientMetadata(t *testing.T) {
	e := newAuthEnv(t)
	user := e.createUser("client-meta@example.com", "correct-horse")

	resp, payload := e.do(http.MethodPost, "/api/auth/login",
		map[string]string{"email": "client-meta@example.com", "password": "correct-horse"},
		map[string]string{"User-Agent": "yiban-e2e-agent"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d, want 200; body=%q", resp.StatusCode, payload)
	}
	var body sessionUserBody
	if err := json.Unmarshal(payload, &body); err != nil {
		t.Fatalf("decode login body: %v; body=%q", err, payload)
	}

	wantIP, err := coreauth.HashIP(authTestPepper, "127.0.0.1")
	if err != nil {
		t.Fatalf("HashIP: %v", err)
	}
	wantUA, err := coreauth.HashUserAgent(authTestPepper, "yiban-e2e-agent")
	if err != nil {
		t.Fatalf("HashUserAgent: %v", err)
	}
	if got := e.scalarString("SELECT ip_hash FROM sessions WHERE user_id = $1", user.ID); got != wantIP.String() {
		t.Fatalf("ip_hash = %q, want %q", got, wantIP.String())
	}
	if got := e.scalarString("SELECT user_agent_hash FROM sessions WHERE user_id = $1", user.ID); got != wantUA.String() {
		t.Fatalf("user_agent_hash = %q, want %q", got, wantUA.String())
	}

	logoutResp, logoutPayload := e.do(http.MethodPost, "/api/auth/logout", nil,
		map[string]string{"X-CSRF-Token": body.CSRFToken})
	if logoutResp.StatusCode != http.StatusNoContent {
		t.Fatalf("logout = %d, want 204; body=%q", logoutResp.StatusCode, logoutPayload)
	}
	if got := e.scalarInt("SELECT count(*) FROM sessions WHERE user_id = $1 AND revoked_at IS NOT NULL", user.ID); got != 1 {
		t.Fatalf("revoked sessions = %d, want 1", got)
	}
	if got := e.scalarString("SELECT ip_hash FROM sessions WHERE user_id = $1", user.ID); got != wantIP.String() {
		t.Fatalf("ip_hash changed on logout: %q", got)
	}
}
