#!/usr/bin/env bash
# ============================================================
# scripts/tooling-gate.sh — 每 PR 的工具链快门。
#
# 五道检查，全部只看静态事实：
#   1. actionlint：GitHub Actions 工作流的语法/表达式/内置 shellcheck。
#   2. shellcheck：新栈部署与 e2e 脚本（旧线脚本冻结，不在扫描面）。
#   3. golangci-lint：标准五件套（errcheck/govet/ineffassign/staticcheck/unused）。
#   4. govulncheck：Go 依赖与调用面可达的已知漏洞。
#   5. npm audit：ui 与契约工具（server/contracts/tools）锁文件的高危/严重漏洞
#      （moderate 不拦）。上游无补丁版的 advisory 走 scripts/audit-allowlist.tsv
#      临时豁免，条目必须带到期日与理由，到期即失效。
#
# 口径：
#   - 缺工具 = 环境错误，exit 2（跳过 ≠ 绿）。
#   - npm audit 走当前 npm registry；镜像不支持 audit 时显式换官方源。
#   - shellcheck 只收 warning 及以上；info（如 trap 间接调用的函数）不拦。
#     同一条口径也经 SHELLCHECK_OPTS 传给 actionlint 内嵌的 shellcheck。
#   - 新增部署/e2e 脚本要登记到 SHELL_FILES，否则不在扫描面。
# ============================================================
set -euo pipefail

SELF_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$SELF_DIR/.." && pwd)"

# 新栈脚本清单。旧栈已于 2026-11-27 退役，扫描面只含在役脚本。
SHELL_FILES=(
    deploy/baremetal/install.sh
    deploy/baremetal/update.sh
    deploy/container/build.sh
    deploy/container/backup.sh
    scripts/e2e/deploy-container-e2e.sh
    scripts/e2e/deploy-baremetal-e2e.sh
    scripts/e2e/update-rollback-e2e.sh
    scripts/e2e/ui-signing-e2e.sh
    scripts/e2e/lib/deploy-e2e.sh
    scripts/verify-stacks.sh
    scripts/dev-verify.sh
    scripts/release-check.sh
    scripts/workflow-run-interp-gate.sh
    scripts/release/make-ui-sums.sh
    scripts/release/make-manifest.sh
    scripts/release/sign.sh
    scripts/release/verify.sh
    scripts/check-git-config.sh
    scripts/tooling-gate.sh
    scripts/contract-gate.sh
    server/scripts/build-release.sh
    server/scripts/generate.sh
    server/scripts/license.sh
    server/scripts/verify.sh
    server/scripts/gen_email_blocklist.sh
)

require() {
    command -v "$1" >/dev/null 2>&1 || {
        echo "tooling-gate: $1 not found; install it or set PATH" >&2
        exit 2
    }
}

require actionlint
require shellcheck
require golangci-lint
require govulncheck
require go
require npm

# actionlint 会对 workflow 的 run: 段调用 shellcheck，且不带 severity 过滤。
# 用 ShellCheck 自己的环境变量把 severity 统一到 warning：runner 镜像里的
# ShellCheck 的版本会漂移（0.9 对 SC2015 报 info，0.11 不报），口径不能跟着漂。
export SHELLCHECK_OPTS="-S warning"

cd "$ROOT"

echo "== actionlint =="
actionlint

echo "== shellcheck（warning 及以上）=="
shellcheck -S warning "${SHELL_FILES[@]}"

echo "== golangci-lint =="
(cd server && golangci-lint run ./...)

echo "== govulncheck =="
# stdlib 漏洞按工具链版本判定：值从 go.mod 的 toolchain 行取（单一事实源）。
# 教训（2026-11-11 GO-2026-6859）：此前此行手写版本号，go.mod 抬到 1.27.4
# 后本门仍按 1.27.3 扫描——双源手工同步必漂移，改为派生。
GO_TC="$(awk '/^toolchain /{print $2}' "$ROOT/server/go.mod" 2>/dev/null || true)"
[ -n "$GO_TC" ] || GO_TC=auto
(cd server && GOTOOLCHAIN="$GO_TC" govulncheck ./...)

echo "== npm audit（high 及以上，带期限白名单）=="
node scripts/audit-allow.mjs ui
# 契约工具的锁单独审计：它不在 ui 依赖图里（server/contracts/tools）。
node scripts/audit-allow.mjs server/contracts/tools

echo "tooling-gate: ok"
