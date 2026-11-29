package assembly

// 多出口容量计数的装配接线守卫（规则 7：门要咬接线）。
//
// app/schedule 的 EgressCount 端口只在装配层注入。漏接或回退成 nil 时，
// 所有单元测试仍绿，但容量会静默退回单出口口径，多出口下截掉可执行的行。
// 源钉不依赖数据库：删掉或改写注入行即红。

import (
	"strings"
	"testing"
)

func TestAssemblyWiresEgressCount(t *testing.T) {
	src := readAssemblySources(t)
	if !strings.Contains(src, "EgressCount: pg.NewEgressRepo(db).CountUsable") {
		t.Fatal("schedule Deps 未接「已绑定且启用」出口计数：容量会退回单出口口径")
	}
}
