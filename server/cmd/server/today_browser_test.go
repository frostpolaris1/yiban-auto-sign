//go:build browser

package main

// 在一次性 PostgreSQL 中运行。先在 ui 构建并安装 Playwright Chromium，
// 再在 server 执行 go test -tags browser ./cmd/server -run '^TestTodayBrowser$' -count=1。
// 浏览器和真实 HTTP 共用测试会话，校外平台仅使用 p6Setup 的合成适配器。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	coreauth "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/auth"
)

func TestTodayBrowser(t *testing.T) {
	e, issued, acct := p6Setup(t)
	p5cSign(t, e, issued, acct)
	if _, err := e.worker.Step(e.ctx, 1); err != nil {
		t.Fatalf("Step: %v", err)
	}
	ui := filepath.Join("..", "..", "..", "ui")
	dist := filepath.Join(ui, "dist")
	mux := http.NewServeMux()
	mux.Handle("/api/", e.engine)
	mux.Handle("/assets/", http.FileServer(http.Dir(dist)))
	mux.HandleFunc("/app", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, filepath.Join(dist, "index.html"))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(e.ctx, 35*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", filepath.Join(ui, "scripts", "tests", "today-browser.mjs"),
		srv.URL, coreauth.InsecureCookieName)
	cmd.Stdin = strings.NewReader(issued.Token)
	if err := cmd.Run(); err != nil {
		t.Fatalf("browser: %v", err)
	}
}
