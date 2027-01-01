package router

// 限流面与契约的对账门：
// 每个按 IP 限流的端点必须在 openapi 里声明 429，且指向具名响应。
// 本文件**不**启动 HTTP 服务、**不**读数据库。

import (
	"os"
	"strings"
	"testing"
)

// TestRateLimitedRoutesDeclare429 钉住「实现限流的面 == 契约声明的面」。
// 少一条声明，客户端会把 429 当内部错误；扫空不得当绿。
// 按 **operation（method+path）** 对账而非整段路径：/api/accounts 同时挂
// GET 列表与 POST 建号，只有建号声明并实现 429；路径级扫描会让
// 「建号桶误盖 GET」这类方法级回归绿着过去。
func TestRateLimitedRoutesDeclare429(t *testing.T) {
	raw, err := os.ReadFile(contractSpecPath)
	if err != nil {
		t.Fatalf("read contract: %v", err)
	}
	doc := string(raw)
	if len(strings.TrimSpace(doc)) == 0 {
		t.Fatal("contract is empty; the gate DID NOT RUN")
	}
	if len(rateLimitedPaths) < 6 || len(createLimitedPaths) < 1 || len(registerLimitedPaths) < 1 || len(exportLimitedPaths) < 2 {
		t.Fatalf("限流端点 = %d/%d/%d/%d, want at least 6/1/1/2",
			len(rateLimitedPaths), len(createLimitedPaths), len(registerLimitedPaths), len(exportLimitedPaths))
	}
	// 通用表、建号表与注册表在路由注册面上只有 POST；
	// 导出表只有 GET（导出是读面，方法分发只认 GET）。
	for route := range rateLimitedPaths {
		requireContractRateLimit(t, doc, "post", route)
	}
	for route := range createLimitedPaths {
		requireContractRateLimit(t, doc, "post", route)
	}
	for route := range registerLimitedPaths {
		requireContractRateLimit(t, doc, "post", route)
	}
	for route := range exportLimitedPaths {
		requireContractRateLimit(t, doc, "get", route)
	}
}

// requireContractRateLimit 断言受限路由在指定契约操作里声明了具名 429。
func requireContractRateLimit(t *testing.T, doc, method, route string) {
	t.Helper()
	path := strings.ReplaceAll(route, ":id", "{id}")
	block, ok := pathBlock(doc, path)
	if !ok {
		t.Errorf("契约缺路径 %s（实现已限流）", path)
		return
	}
	op, ok := operationBlock(block, method)
	if !ok {
		t.Errorf("契约缺操作 %s %s（实现已限流）", strings.ToUpper(method), path)
		return
	}
	if !strings.Contains(op, "'429':") {
		t.Errorf("%s %s 已限流但未声明 429", strings.ToUpper(method), route)
		return
	}
	if !strings.Contains(op, "TooManyRequestsError") {
		t.Errorf("%s %s 的 429 未指向 TooManyRequestsError", strings.ToUpper(method), route)
	}
}

// operationBlock 从路径段里抠出某个方法的操作块（4 空格缩进的 `post:` 等）。
func operationBlock(block, method string) (string, bool) {
	lines := strings.Split(block, "\n")
	start := -1
	for i, line := range lines {
		if line == "    "+method+":" {
			start = i
			break
		}
	}
	if start < 0 {
		return "", false
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if isOperationKey(lines[i]) {
			end = i
			break
		}
	}
	return strings.Join(lines[start:end], "\n"), true
}

// isOperationKey 判断一行是否是下一个 4 空格缩进的方法键。
func isOperationKey(line string) bool {
	if !strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "     ") {
		return false
	}
	switch strings.TrimSpace(line) {
	case "get:", "put:", "post:", "delete:", "options:", "head:", "patch:", "trace:":
		return true
	}
	return false
}

// pathBlock 返回一个路径段：从 `  /path:` 到下一个路径段之前。
func pathBlock(doc, path string) (string, bool) {
	lines := strings.Split(doc, "\n")
	start := -1
	for i, line := range lines {
		if line == "  "+path+":" {
			start = i
			break
		}
	}
	if start < 0 {
		return "", false
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "  /") || lines[i] == "components:" {
			end = i
			break
		}
	}
	return strings.Join(lines[start:end], "\n"), true
}
