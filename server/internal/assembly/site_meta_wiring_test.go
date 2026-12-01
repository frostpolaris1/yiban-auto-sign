package assembly

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/config"
)

// TestBuildWiresSiteMetaKeys 是接线门：config 三键必须原样进路由。
// 走真实 Build 再 GET /site-meta，断言回显；
// assembly 里 OfficialDomains/ReportContact/ServiceFree 任何一行路由
// 接线被删，本用例必红（包级单测测不到这条 cfg→Options 通路）。
func TestBuildWiresSiteMetaKeys(t *testing.T) {
	cfg := &config.Config{
		Env:             "test",
		HTTPAddr:        "127.0.0.1:0",
		Timezone:        config.DefaultTimezone,
		DatabaseURL:     "",
		HashPepper:      []byte("0123456789abcdef0123456789abcdef"),
		CredentialKey:   make([]byte, 32),
		PhotoDir:        t.TempDir(),
		OfficialDomains: []string{"one.example.test", "two.example.test"},
		ReportContact:   "report-channel-42",
		ServiceFree:     true,
	}
	stack, err := Build(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	defer stack.Close()

	srv := httptest.NewServer(stack.Engine)
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/site-meta")
	if err != nil {
		t.Fatalf("GET /site-meta: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/site-meta = %d, want 200（publicPaths 接线被删？）", resp.StatusCode)
	}
	var meta struct {
		OfficialDomains []string `json:"official_domains"`
		Free            bool     `json:"free"`
		ReportContact   string   `json:"report_contact"`
		Notice          string   `json:"notice"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&meta); err != nil {
		t.Fatalf("decode site-meta: %v", err)
	}
	if len(meta.OfficialDomains) != 2 || meta.OfficialDomains[0] != "one.example.test" ||
		meta.OfficialDomains[1] != "two.example.test" {
		t.Fatalf("official_domains = %v（cfg→Options 接线被删或串值）", meta.OfficialDomains)
	}
	if !meta.Free {
		t.Fatal("free = false，want true（ServiceFree 接线被删）")
	}
	if meta.ReportContact != "report-channel-42" {
		t.Fatalf("report_contact = %q（ReportContact 接线被删）", meta.ReportContact)
	}
	if meta.Notice == "" {
		t.Fatal("notice 不得为空")
	}
}
