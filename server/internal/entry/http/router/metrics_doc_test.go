package router_test

// deploy/README.md 的 /metrics 边界说明与反代片段断言。
// 仓库门冻结，不新增 Python 门；用最小 Go 断言钉住文档与配置片段一致：
//   - Tunnel ingress、nginx、Caddy 三个片段都拒绝 /metrics；
//   - §6.3 不再声称「转发面不含 /metrics」，而是写明反代拒绝是主控、
//     应用层网段白名单是纵深、应用端口不得直接对外。

import (
	"os"
	"strings"
	"testing"
)

func readDeployReadme(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("../../../../../deploy/README.md")
	if err != nil {
		t.Fatalf("read deploy/README.md: %v", err)
	}
	doc := string(raw)
	if len(strings.TrimSpace(doc)) == 0 {
		t.Fatal("deploy/README.md 为空；断言没有运行")
	}
	return doc
}

// fencedBlocks 返回所有围栏代码块的正文。
func fencedBlocks(doc string) []string {
	var blocks []string
	lines := strings.Split(doc, "\n")
	var cur []string
	in := false
	for _, line := range lines {
		if strings.HasPrefix(line, "```") {
			if in {
				blocks = append(blocks, strings.Join(cur, "\n"))
				cur = nil
				in = false
			} else {
				in = true
			}
			continue
		}
		if in {
			cur = append(cur, line)
		}
	}
	return blocks
}

func blockContaining(blocks []string, needles ...string) (string, bool) {
	for _, block := range blocks {
		ok := true
		for _, needle := range needles {
			if !strings.Contains(block, needle) {
				ok = false
				break
			}
		}
		if ok {
			return block, true
		}
	}
	return "", false
}

func TestDeployReadmeReverseProxyDeniesMetrics(t *testing.T) {
	doc := readDeployReadme(t)
	blocks := fencedBlocks(doc)
	if len(blocks) < 10 {
		t.Fatalf("只解析到 %d 个代码块，解析面塌了", len(blocks))
	}
	if _, ok := blockContaining(blocks,
		"ingress:", "path: ^/metrics$", "http_status:403", "service: http://127.0.0.1:47183"); !ok {
		t.Error("Tunnel ingress 片段缺少 /metrics -> 403 的拒绝规则")
	}
	if _, ok := blockContaining(blocks,
		"location = /metrics { return 403; }", "proxy_pass http://127.0.0.1:47183"); !ok {
		t.Error("nginx 片段缺少 location = /metrics { return 403; }")
	}
	if _, ok := blockContaining(blocks,
		"@metrics path /metrics", `respond "forbidden" 403`, "reverse_proxy 127.0.0.1:47183"); !ok {
		t.Error("Caddy 片段缺少 /metrics 的 403 拒绝规则")
	}
}

func TestDeployReadmeMetricsSectionTellsTruth(t *testing.T) {
	doc := readDeployReadme(t)
	if strings.Contains(doc, "§5 的转发面即不含它") {
		t.Fatal("deploy/README.md 仍声称转发面不含 /metrics；反代片段实际已加拒绝规则，应如实描述")
	}
	idx := strings.Index(doc, "### 6.3 指标端点")
	if idx < 0 {
		t.Fatal("deploy/README.md 缺少指标端点小节")
	}
	section := doc[idx:]
	if next := strings.Index(section[len("### 6.3 指标端点"):], "\n### "); next >= 0 {
		section = section[:len("### 6.3 指标端点")+next]
	}
	for _, want := range []string{
		"YIBAN_METRICS_ALLOWED_CIDRS",
		"主控",
		"纵深",
		"应用端口不得直接对外",
	} {
		if !strings.Contains(section, want) {
			t.Errorf("指标端点小节缺少 %q 的如实描述", want)
		}
	}
}
