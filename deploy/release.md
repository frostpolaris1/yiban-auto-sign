# 发布门清单（release checklist）

> 载体：`scripts/release-check.sh`。用法：`bash scripts/release-check.sh`；
> 单项 `--only <item>`；项名 `--list`；自测 `--selftest`。
> 状态口径：PASS／FAIL／SKIP／POINTER／MANUAL。SKIP 与 MANUAL 显性打印，不当绿。
> 汇总退出码：0 无 FAIL；1 有 FAIL；2 用法错误。
> 考古基准：ref `ad5b3639`，考古日 2026-10-27。命令在 WSL 跑。

## 项 1　版本单一来源与发布 tag（item 名 `version`）

命令：`bash scripts/release-check.sh --only version`

2026-11-27 旧 Python 栈退役后只剩 Go 线，版本口径收敛为一处：

1. **版本唯一来源**：仓库根 `VERSION`（单行 `X.Y.Z`，换行结尾）。
2. **CHANGELOG**：`CHANGELOG.md` 顶部 `[vX.Y.Z]` 条目必须等于 `v$VERSION`。
3. **git tag**：发布时打 `v$VERSION`；本项断言 tag 存在且指向 HEAD。
4. **二进制自报版本**：`yiban-server --version` 与 `yiban-cli version`
   的 version/commit/build_time 由构建期 `-ldflags -X` 注入
   `server/internal/buildinfo`；未注入时显性打印 dev/unknown。真构建断言见项 1b。
5. **openapi `info.version`：契约版本，不随发布走。**
   `server/contracts/openapi.yaml` 的 `version: "1.0.0"` 只在破坏性契约变更时升；
   产品发布版本仍是根 `VERSION`，两者独立（见 `server/contracts/README.md`）。

期望输出 `version: VERSION=…, CHANGELOG top=vX.Y.Z, tag vX.Y.Z -> HEAD ok`，退出码 0。
红：`VERSION` 缺失、非单行、非 semver、CHANGELOG 顶部不符、不是 git 检出、
tag 不存在或不指向 HEAD，退出码 1。

## 项 1b　Go 线产品版本与发布 tag（item 名 `go-version`；2026-11-05 版本批）

命令：`bash scripts/release-check.sh --only go-version`

口径：Go 线（`server/` + `ui/`）的产品版本单一来源是仓库根 `VERSION`
（单行 `X.Y.Z`，换行结尾）。旧线已退役，仓库里不再有第二个产品版本源；
`ui/package.json` 的 `version` 只是前端包元数据，不参与发布；契约版本独立
（项 1 第 5 条）。

本项三个动作：

1. **真构建**：调 `server/scripts/build-release.sh` 到 `mktemp` 临时目录，
   跑 `yiban-server --version` 与 `yiban-cli version`，断言两者自报
   `version == VERSION`（自报输出是稳定的三行文本 `version/commit/build_time`，
   机器可读）。构建注入口径见 `server/internal/buildinfo/buildinfo.go` 头注。
2. **发布 tag 对账**：`v$VERSION` 存在且指向 HEAD；不存在 ⇒ FAIL 并提示
   先打 tag。
3. **不碰契约版本**：openapi `info.version` 与本项无关。

期望输出含 `go-version: VERSION=…, yiban-server/yiban-cli self-report …, tag vX.Y.Z -> HEAD ok`，
退出码 0。红（退出码 1）：VERSION 缺失/非 semver/多行、构建脚本失败、
自报版本不符、tag 不存在或不指向 HEAD。
**真仓库在打 `v$VERSION` tag 之前本项 FAIL 是预期**（发布时才绿）；
`--selftest` 用桩 builder（不编译 Go）覆盖四类突变（缺 VERSION、坏 semver、
构建不注入自报 dev、tag 不指向 HEAD）且全部非零，一致夹具绿。
容器侧同一组值由 `deploy/container/build.sh`（读根 VERSION）传给 Dockerfile。

## 项 2　许可证清单重生成（item 名 `license`）

命令：`bash scripts/release-check.sh --only license`（实跑
`server/scripts/license.sh`）。

期望：重生成清单与 `server/THIRD_PARTY_LICENSES.md` diff 为空，退出码 0。
红：清单漂移或违禁许可证，`license.sh` 退出码 1 → 本项 FAIL。
SKIP：`license.sh` 退出码 2 ＝ 门没跑（首跑需联网把 go-licenses 装进用户
缓存；或扫描不可用）。脚本打印 SKIP 与原因，不计 FAIL，发布前必须补跑。

## 项 3　生成物不过期（item 名 `generate`）

命令：`bash scripts/release-check.sh --only generate`（实跑
`server/scripts/generate.sh --check`）。

期望：`generate: internal/entry/http/oapi/oapi.gen.go is up to date`，退出码 0。
红：生成物与规格不一致，或生成器产不出字节（该门自带 fail-closed，
「没跑」退 2 不当绿）→ 本项 FAIL。

## 项 4　全量测试＋真库（item 名 `tests`，POINTER）

本项是对既有门的调用引用；脚本只验指向存在，不代跑全量（全量由发布
收口跑一次）。指向：

```bash
YIBAN_TEST_DATABASE_URL=<测试库 DSN> bash server/scripts/verify.sh
bash scripts/dev-verify.sh --ci      # 提交前；合并前跑全量
```

期望：两条退出码 0；`verify.sh` 里 pg／auth e2e 打印实测 PASS 数（未设
DSN 时它显性打 SKIP，不算绿）。红：任一退出码非 0。
脚本侧红：被引文件缺失。

## 项 5　部署烟测（item 名 `container`，POINTER）

指向：

```bash
# 容器：真跑干净环境 build→起服→/healthz→备份恢复→SIGTERM
bash scripts/e2e/deploy-container-e2e.sh

# 裸机：真跑 install.sh + systemd；需 docker --privileged 与 host cgroup
bash scripts/e2e/deploy-baremetal-e2e.sh --keep --log-dir /tmp/yiban-baremetal-e2e
```

期望：两条脚本退出码 0；摘要每步 PASS，失败时打印 `failed step: <ID>`。
红：任一退出码非 0，或摘要含 FAIL。脚本侧红：被引脚本缺失。

## 项 6　备份演练（item 名 `backup`，POINTER）

指向：

```bash
# Go 服务端形态（pg + GPG）：--out/--passphrase-file 必填，恢复目标须为空库
# 连接串走环境变量（推荐；--dsn 会触发告警并进入 argv）：备份读取 YIBAN_DATABASE_URL
# YIBAN_RESTORE_DSN 必须显式给出；未设置时参数展开直接失败，绝不回退生产 DSN
yiban-cli backup --out <备份文件> \
  --passphrase-file <0600 口令文件>
YIBAN_DATABASE_URL="${YIBAN_RESTORE_DSN:?must point at an empty restore target, never YIBAN_DATABASE_URL}" \
  yiban-cli restore --in <备份文件> \
  --passphrase-file <0600 口令文件> --force
bash scripts/e2e/deploy-container-e2e.sh   # 含 C4c 备份 / C4d 恢复冒烟
```

恢复后若 `audit_logs` 非空，必须提供与备份一致的 `YIBAN_HASH_PEPPER`；缺失或错误时审计链校验 exit 1。

期望：`deploy/container/backup.sh` 产出 `db.dump`、`photos.tar.gz`、
`SHA256SUMS`；`db.list` 证明转储可读；恢复后探针与库计数一致。CLI 路径的
通过判据是 restore 的行数对账与审计链校验全过。
红：任一退出码非 0，或备份件缺失/自校验失败。脚本侧红：被引脚本缺失，
或 `server/cmd/cli/main.go` 未登记 backup/restore 子命令。

## 项 7　回滚演练（item 名 `rollback`，POINTER）

考古结论：**回滚机制存在。** `deploy/baremetal/update.sh`（U2 起是一键更新）：

- 自检门：停服前跑 `yiban-cli selfcheck --json`，有 FAIL 即 exit 2，不碰旧件；
- 统一备份：`pg_dump -Fc` + `pg_restore --list` 校验 + 照片 tar + sha256 清单，
  失败即中止（仍不停服）；
- 迁移失败：保留旧二进制并重启服务（退出码 1）；
- 停服失败：什么都没换（退出码 2）；
- 健康检查或 `systemctl start` 失败：stop → 换回 `.bak` 旧二进制（与 UI、CLI）
  → start（退出码 1）；首次装页面时删新页面并撤掉 `YIBAN_UI_DIR`；
- 迁移后失败且库已改变：默认把 pre-migrate 备份恢复到新库
  `yiban_restore_<ts>`、原子切 `/etc/yiban/server.env` 的 DSN、起旧件；原库保留取证；
  `--no-restore-db` 显式关闭；
- 数据库恢复失败：退出码 2，打印 manual action，不启动旧件（库状态未知）；
- 回滚后仍不健康：退出码 2，报「manual action required」。

既有守卫与本项指向：

```bash
bash scripts/e2e/update-rollback-e2e.sh host --log-dir <日志目录>   # R1..R10 全矩阵，一次性 systemd 容器真跑（需 docker --privileged；用法与安全守卫见 docs/dev/deploy-e2e.md §8）
go test ./cmd/cli/ -run 'TestUpdateSh' -count=1
```

CI：拆成两条轨，都是 fail-closed（P1-6）：
- `deploy-gate.yml` 的 `update-rollback-e2e` job（required，托管 runner）只跑
  update.sh 干跑契约（上面第二条命令），任何非 0 退出判红；
- `update-rollback-privileged.yml`（手动 `workflow_dispatch`、自托管
  `yiban-privileged` runner、只读权限）跑上面第一条 R1..R10 全矩阵，脚本非 0
  原样判红。全矩阵不在托管 runner 上跑，rc=2 环境错误不再被当作跳过。

期望：演练脚本退出码 0，`run.log` 末尾 `result=PASS`，R1..R10（含 R8b install 重跑、
R8c 状态目录软链、R9b 备份件被篡改）全 PASS
（签名错／自检 FAIL／备份失败／无 CREATEDB／迁移失败／健康失败+回库／
正常升级+首次装页面／健康失败+UI 回滚／数据库恢复失败）。
同一脚本连跑两遍 rc 均 0。
红：任一退出码非 0 或摘要含 FAIL。
安全边界：演练步骤只在一次性容器内执行；容器外跑 `run` 子命令被守卫
拒绝（退出码 2、零写入），该拒绝本身是演练脚本 H1 步的常演断言。
旧线 `deploy_gate.sh` 已随旧栈退役删除，本项不再指向任何旧脚本。
脚本侧红：`update.sh` 无 `.bak` 回滚路径、无自检门/统一备份/数据库恢复标记、
`deploy-gate.yml` 没有 `update-rollback-e2e` job 或没跑干跑契约、演练调用回流到
托管 runner、`update-rollback-privileged.yml` 缺失或带自动触发/降级分支，
或演练脚本/守卫用例名消失。

## 项 8　ed25519/SPA 发布件检查（item 名 `signing`，可执行门；2026-10-29 起）

考古（2026-10-27，ref ad5b3639）：无既有门，曾登记 MANUAL。2026-10-29 发布物签名链
落地（`scripts/release/make-manifest.sh` / `sign.sh` / `verify.sh`；
`docs/dev/release-signing.md`），本项升级为可执行门：

- 信任锚（P0，2026-10-29 裁决 4）：只认发布件目录**之外**的来源——
  `YIBAN_RELEASE_PUBKEY_SHA256`（环境）或 `--pubkey-sha256-file <路径>`。
  目录内的 `release-pubkey.sha256` 一律不认（整包不可信时锚也不可信）。
  缺锚 → SKIP（默认档）／FAIL（`--require-signing`），报
  `anchored fingerprint must come from outside the release directory`；
  指纹不符 → FAIL。不得接受「随便给的公钥」。
- 发布件目录（缺省 `$ROOT/release/`，`YIBAN_RELEASE_DIR` 覆盖）三件齐全
  （`manifest.json`＋`manifest.json.sig`＋`release-pubkey.pem`）且指纹匹配 →
  跑 `verify.sh`：验签通过 PASS；rc=1 FAIL。
- 三件不齐 → SKIP 并点名缺件；openssl 不可用 → SKIP 显性（验证没跑，不算绿）。
- `--require-signing`（发布操作档）：上述 SKIP 全部升为 FAIL。发布操作必须用。
- `--selftest` 含突变：「篡改一字节必红」「错指纹必红」「缺锚必红」
  「私钥不得被 `--out` 覆盖」（openssl 在时执行，否则显性跳过）。
- 发布件目录现含第四件 `ui-SHA256SUMS`（与前端产物目录 `ui/dist` 平级，
  由 `scripts/release/make-ui-sums.sh` 生成）：全部普通文件、相对路径、
  `LC_ALL=C` 排序、`<sha256>  <相对路径>` 两空格格式，可被 `sha256sum -c`
  直接吃。它是签名清单的第三项：
  `make-manifest.sh <ver> yiban-server yiban-cli ui-SHA256SUMS`；
  清单里以普通文件条目出现，不许重名、basename 只允许 `[A-Za-z0-9._-]`。
- sha256 与本地二进制、版本与 `--expect-version` 的对账由
  `update.sh --manifest/--signature/--pubkey` 在升级时承担。
  未给三件时 `update.sh` 默认拒绝升级（exit 2，停服务之前）；
  显式 `--allow-unsigned` 才跳过验签，逃生口与三件互斥。
- UI 与二进制同批入清单：清单里有 `ui-SHA256SUMS` 条目时，`update.sh` 必须
  同时给 `--ui-dir`（缺则 exit 1 显性失败），并从 `--ui-checksums`（缺省
  与 manifest 同目录的 `ui-SHA256SUMS`）读逐文件清单；校验 =
  对清单自身做 sha256 对账 + `sha256sum -c` 全量 + 拒绝清单外多余文件、
  软链、非普通文件、路径逃逸。反过来，清单没有 ui 条目却给 `--ui-dir` 也
  exit 1（不许把未签名的页面塞进已签名升级）。任一项红即 exit 1 且零写入
  （发生在停服/换件之前）。`--allow-unsigned` 走无签名逃生口，整体跳过
  签名清单校验（含 UI 清单），不属于已签名升级路径。

## 已登记缺口（待立项，本清单不现场补造）

1. ~~openapi `info.version` 与发布版本无同步~~ **口径已落定（2026-11-05 版本批）**：
   契约版本只在破坏性契约变更时升（`server/contracts/README.md`），发布 tag 用
   `v$VERSION`（根 `VERSION`），两者独立、不同步；见项 1 第 5 条与项 1b。
2. 迁移无 down 迁移，schema 不随二进制回滚（项 7 边界，
   `deploy/baremetal/update.sh` 头注登记）。
3. 已签名旧包可重放（降级）：不传 `--expect-version` 时无版本下限。
   该参数已提供；发布操作必须传（`docs/dev/release-signing.md` §7）。
