package router_test

// GET /site-meta 的门。
//
// # 功能
// 钉住公开声明面的用户可见不变式：
//   - 无会话 200，且无 CSRF 头也能读（GET 无副作用）；
//   - JSON 形状四键齐全；官方域名表空时回 []，不得回 null；
//   - 配置值原样回显（域名表、联系方式、free）；
//   - 公告文案固定，不随 YIBAN_SERVICE_FREE 改写；
//   - 空域名表启动留一条 WARN——缺配置必须显性可见。
//
// # 归属
// entry/http/router 拥有该路由，门与实现同层。
// 本文件不连数据库、不读环境变量。

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/router"
)

// newSiteMetaEngine 造一个只挂声明面的引擎，并返回捕获日志。
func newSiteMetaEngine(t *testing.T, opts router.Options) (http.Handler, *strings.Builder) {
	t.Helper()
	var logs strings.Builder
	opts.Sessions = newStubIssuer()
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	}
	engine, err := router.New(opts)
	if err != nil {
		t.Fatalf("router.New: %v", err)
	}
	return engine, &logs
}

// siteMetaShape 用指针接住四键：null 或缺字段都会留 nil，便于逐键判缺。
type siteMetaShape = struct {
	OfficialDomains *[]string `json:"official_domains"`
	Free            *bool     `json:"free"`
	ReportContact   *string   `json:"report_contact"`
	Notice          *string   `json:"notice"`
}

func TestSiteMetaPublicShape(t *testing.T) {
	h, _ := newSiteMetaEngine(t, router.Options{
		OfficialDomains: []string{"one.example.test", "two.example.test"},
		ReportContact:   "report-channel-42",
		ServiceFree:     true,
	})

	rec := get(t, h, "/site-meta")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /site-meta（无会话） = %d, want 200", rec.Code)
	}
	var body siteMetaShape
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode /site-meta: %v; body=%q", err, rec.Body.String())
	}
	// 四键必须齐全；null 视为缺键（指针为 nil 即 null 或缺字段）。
	if body.OfficialDomains == nil || body.Free == nil || body.ReportContact == nil || body.Notice == nil {
		t.Fatalf("响应缺键或含 null: %q", rec.Body.String())
	}
	if got := *body.OfficialDomains; len(got) != 2 || got[0] != "one.example.test" || got[1] != "two.example.test" {
		t.Fatalf("official_domains = %v, want 配置原样回显", got)
	}
	if !*body.Free {
		t.Fatal("free = false, want true")
	}
	if *body.ReportContact != "report-channel-42" {
		t.Fatalf("report_contact = %q, want 原样回显", *body.ReportContact)
	}
	if want := "本服务永久免费；任何收费均为诈骗；官方不会索要密码"; *body.Notice != want {
		t.Fatalf("notice = %q, want 固定公告文案", *body.Notice)
	}
}

func TestSiteMetaEmptyDomainsReturnsList(t *testing.T) {
	// 空表是合法形态：[] 而非 null，且启动留一条 WARN。
	h, logs := newSiteMetaEngine(t, router.Options{})

	rec := get(t, h, "/site-meta")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /site-meta（空配置） = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"official_domains":[]`) {
		t.Fatalf("body = %q, want official_domains 序列化为空数组", rec.Body.String())
	}
	if !strings.Contains(logs.String(), "WARN") || !strings.Contains(logs.String(), "official domains") {
		t.Fatalf("空域名表必须留启动 WARN, logs=%q", logs.String())
	}
}

func TestSiteMetaFreeFlagFollowsConfig(t *testing.T) {
	// free=false 只改字段；公告文案固定不变。
	h, _ := newSiteMetaEngine(t, router.Options{
		OfficialDomains: []string{"one.example.test"},
		ServiceFree:     false,
	})
	rec := get(t, h, "/site-meta")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /site-meta = %d, want 200", rec.Code)
	}
	var body siteMetaShape
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v; body=%q", err, rec.Body.String())
	}
	if body.Free == nil || *body.Free {
		t.Fatalf("free = %v, want false", body.Free)
	}
	if body.Notice == nil || !strings.Contains(*body.Notice, "永久免费") {
		t.Fatalf("notice 必须保持固定防诈文案, got %v", body.Notice)
	}
}

func TestSiteMetaFrozenDomains(t *testing.T) {
	domains := []string{"one.example.test", "two.example.test"}
	h, _ := newSiteMetaEngine(t, router.Options{
		OfficialDomains: domains,
	})
	domains[0], domains[1] = domains[1], domains[0]

	rec := get(t, h, "/site-meta")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /site-meta = %d, want 200", rec.Code)
	}
	var body siteMetaShape
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode /site-meta: %v; body=%q", err, rec.Body.String())
	}
	if body.OfficialDomains == nil {
		t.Fatalf("official_domains = null; body=%q", rec.Body.String())
	}
	want := []string{"one.example.test", "two.example.test"}
	if got := *body.OfficialDomains; len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("official_domains = %v, want frozen %v", got, want)
	}
}
