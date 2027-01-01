#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

# 真库测试指向一次性测试库：会话级 synchronous_commit=off 让提交不等 WAL 落盘。
# 只影响测试库崩溃时已提交数据的持久性，不改变事务原子性、可见性，也不改任何
# 断言与通过数；设置只经环境变量传给本脚本启动的客户端，不落库、不影响生产。
# 实测同一棵树、同一个库：pg 包 80.0s → 34.6s，其中 goose 迁移 44.8s → 14.5s。
# pgx 与 libpq 客户端（psql/pg_dump）都认 PGOPTIONS。
if [ -n "${YIBAN_TEST_DATABASE_URL:-}" ]; then
  export PGOPTIONS="${PGOPTIONS:+$PGOPTIONS }-c synchronous_commit=off"
fi

unformatted="$(gofmt -l .)"
if [ -n "$unformatted" ]; then
  echo "gofmt required:" >&2
  echo "$unformatted" >&2
  exit 1
fi

go vet ./...
# -count=1：Go 的测试缓存会让 shell/fixture 改动看不见。
# 实测：改 deploy/baremetal/install.sh 后不带 -count=1 返回 cached 绿。
#
# 三个真库包下面还要带 -v 再跑一次（要数顶层 PASS）。有 DSN 时先把它们从这一轮
# 剔掉：同一批用例跑两遍是纯等待（CI 实测约 60s）。没有 DSN 时不剔——它们在这一轮
# 至少还编译一次，而下面的真库段只打 SKIP 行。
if [ -n "${YIBAN_TEST_DATABASE_URL:-}" ]; then
  # shellcheck disable=SC2046
  go test -count=1 $(go list ./... | grep -Ev \
    '^github.com/frostpolaris1/yiban-auto-sign/server/(internal/adapters/pg|cmd/server|cmd/cli)$')
else
  go test -count=1 ./...
fi
go run ./tools/gate -root . -rules canonical.tsv
# 默认口径不含 _test.go。这里再跑一遍 -tests，
# 使测试文件的 allow 登记被实际执行。
go run ./tools/gate -root . -rules canonical.tsv -tests

# 日志字段门：键必须是 core/logfield 的 Key* 常量，裸字符串即红。
go run ./tools/logfield -root .

# PostgreSQL e2e visibility. Without a DSN the suite skips, and a
# skipped suite is not a pass: say so on stdout. With a DSN the suite must
# actually run, and the top-level pass count must reach the P1 minimum.
# 阈值口径（2027-01-01 真库实测；阈值 = 不低于实测 × 0.97 的最小整数）：
# - Windows：本地真库实测 pg 239、auth 317、cmd/cli 105 个顶层 PASS（cmd/cli 有
#   78 个上层用例显性 SKIP：依赖 POSIX 权限位与 bash 语义、缺 pg_dump/psql、
#   容器 e2e）→ 232 / 308 / 102。
# - Linux（WSL，与 CI 同平台）：真库实测 pg 239、auth 317、cmd/cli 182 个顶层
#   PASS（仅容器 e2e SKIP）→ 232 / 308 / 177。
# pg 与 auth 两平台实测数相同（239/317），阈值统一 232/308；cmd/cli 按平台区分。
# 少于阈值说明整段没跑或大面跳过，不是绿。
run_pg_e2e() {
  local label="$1"
  local pkg="$2"
  local min_pass="$3"
  if [ -z "${YIBAN_TEST_DATABASE_URL:-}" ]; then
    echo "SKIP: $label e2e did not run: YIBAN_TEST_DATABASE_URL is not set."
    return 0
  fi
  local log
  log="$(mktemp)"
  if ! go test -count=1 -v "$pkg" | tee "$log"; then
    rm -f "$log"
    exit 1
  fi
  local pass
  pass="$(grep -c '^--- PASS' "$log" || true)"
  rm -f "$log"
  if [ "$pass" -lt "$min_pass" ]; then
    echo "FAIL: $label e2e ran $pass top-level tests; want at least $min_pass." >&2
    exit 1
  fi
  echo "$label e2e: $pass top-level tests passed."
}

# 阈值按包与平台区分：pg/auth 两平台统一 232/308；cmd/cli 按平台 102/177。
min_pass_for() {
  local label="$1"
  case "$label" in
    pg) echo 232 ;;
    auth) echo 308 ;;
    cli)
      case "$(go env GOOS)" in
        windows) echo 102 ;;
        *) echo 177 ;;
      esac
      ;;
    *)
      echo "verify.sh: unknown e2e label: $label" >&2
      exit 2
      ;;
  esac
}

# Auth e2e follows the same rule: a skipped suite is not a pass.
# The package holds the DB-backed login, logout and reset flows.
run_pg_e2e pg ./internal/adapters/pg/ "$(min_pass_for pg)"
run_pg_e2e auth ./cmd/server/ "$(min_pass_for auth)"
# 运维 CLI 的真库 e2e：backup/restore、create-master、对账表完整性。
# 与 pg/auth 同形：无 DSN 打显性 SKIP 行，有 DSN 必须真的跑够数。
run_pg_e2e cli ./cmd/cli/ "$(min_pass_for cli)"

# 符合性套件以 -v 跑一遍：未声明能力的判据会打印跳过行。
go test -v -count=1 ./internal/signing/conformance/

# 真实 Provider 的适用判据也带 -v：能力跳过行必须在常规门禁可见。
go test -v -count=1 ./internal/signing/providers/yiban/

# E-4 contract drift gate: regenerating must not change the checked-in code.
# The gate fails closed: a generator that produced nothing exits 2.
bash ./scripts/generate.sh --check

# Structure gate: top-level and layer directories match structure.tsv.
go run ./tools/structure -root .. -rules structure.tsv

# Workflow 静态门：run 段内不得直插 ${{ github.base_ref }} / ${{ github.event.before }}。
# 这两个表达式不经过 shell 转义，直插即 git 参数注入面；必须经 env:
# BASE_REF / BEFORE_SHA 再用带引号的变量。扫描面是 .github/workflows。
bash ../scripts/workflow-run-interp-gate.sh

# License gate: every third-party dependency must carry an allowed license,
# and THIRD_PARTY_LICENSES.md must match the scan. The gate fails closed:
# a missing scanner or an incomplete scan exits 2, never green.
bash ./scripts/license.sh

# 容器照片目录 e2e：命名卷由 root 拥有时 distroless
# nonroot 不可写。构建镜像耗时，故放在全量末尾并给 5 分钟上限。
# docker 缺失或 daemon 不可用必须显性 SKIP：跳过不是绿。
run_container_e2e() {
  if command -v timeout >/dev/null 2>&1; then
    YIBAN_DOCKER_E2E=1 timeout 300 go test -count=1 -v \
      -run '^TestContainerPhotoDirWritableByNonroot$' ./cmd/cli/ 2>&1
  else
    echo "note: timeout(1) not found; container e2e runs without a wall-clock cap." >&2
    YIBAN_DOCKER_E2E=1 go test -count=1 -v \
      -run '^TestContainerPhotoDirWritableByNonroot$' ./cmd/cli/ 2>&1
  fi
}
if ! command -v docker >/dev/null 2>&1; then
  echo "SKIP: container e2e did not run: docker CLI not found."
elif ! docker info >/dev/null 2>&1; then
  echo "SKIP: container e2e did not run: docker daemon is not reachable."
else
  docker_log="$(mktemp)"
  set +e
  run_container_e2e | tee "$docker_log"
  container_rc=${PIPESTATUS[0]}
  set -e
  if [ "$container_rc" -eq 124 ]; then
    rm -f "$docker_log"
    echo "FAIL: container e2e timed out after 300s." >&2
    exit 1
  fi
  if [ "$container_rc" -ne 0 ]; then
    rm -f "$docker_log"
    exit 1
  fi
  if ! grep -q '^--- PASS: TestContainerPhotoDirWritableByNonroot' "$docker_log"; then
    rm -f "$docker_log"
    echo "FAIL: container e2e did not actually run (pass line missing)." >&2
    exit 1
  fi
  rm -f "$docker_log"
  echo "container e2e: TestContainerPhotoDirWritableByNonroot passed."
fi
