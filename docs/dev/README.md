# 开发文档（项目地图）

本目录是**可入库**的开发文档：门、发布与运维手册；架构总览见根目录 `STRUCTURE.md`。
项目地图与目录规则以根目录 [`../../STRUCTURE.md`](../../STRUCTURE.md) 为准。

> 2026-11-27 旧 Python 栈退役，旧栈文档已删除。需要追溯时看 git 历史，
> 不要把历史文档里的目录、脚本或命令当现行指引。

## 首版开发入口

在 `ui/` 执行一次 `npm ci`，按用途选择启动命令。

| 用途 | 在 `ui/` 执行 | 浏览器入口 |
|---|---|---|
| 用户端交互 | `npm run dev:mock -- --host 127.0.0.1` | 打开 `http://127.0.0.1:5173/app`，用合成账号登录。数据随开发服务重启重置 |
| 管理端展示 | `npm run build:showcase && npm run preview:showcase` | 打开 `http://127.0.0.1:4174/`。展示数据只读，不能验证写操作 |
| 真实接口联调 | `npm run dev` | 默认端口 5173，`/api` 与 `/healthz` 代理到本机 Go 服务的 47183 端口 |

两个开发模式共用默认端口。切换前先关闭旧服务，实际地址以终端输出为准。
联调使用隔离数据库与合成账号。配置见 [服务端说明](../../server/README.md)。

| 改动范围 | 主要目录 | 验收入口 |
|---|---|---|
| 用户端 | `ui/src/user-next/`、`ui/src/features/me/` | 在 `ui/` 构建后运行 `npm run test:e2e -- e2e/user-app.spec.ts` |
| 管理端 | `ui/src/pages/`、`ui/src/features/`、`ui/src/components/shell/` | 在 `ui/` 构建后运行 `npm run test:e2e -- e2e/dashboard.spec.ts e2e/showcase.spec.ts` |
| API 契约 | `server/contracts/openapi.yaml` | 在 `server/` 运行 `bash scripts/generate.sh --check`，在 `ui/` 运行 `npm run check:api` |
| 业务与存储 | `server/internal/app/`、`server/internal/core/`、`server/internal/adapters/` | 从仓根运行 `bash server/scripts/verify.sh`，真库测试需指向独立 PostgreSQL 18 |

前端构建与静态检查用 `npm run verify`。浏览器测试需安装 Playwright Chromium。
验收登录后的今日回执时，先构建前端，再在 `server/` 执行
`go test -tags browser ./cmd/server -run '^TestTodayBrowser$' -count=1 -v`。
该测试使用真实 HTTP 与合成平台。未配置 `YIBAN_TEST_DATABASE_URL` 时跳过，不能记作通过。

## 现行文档

| 文件 | 内容 |
|------|------|
| `acceptance-criteria.md` | D1 验收（改坏守卫必须报警）、负数条款、对外交付逐条核对清单 |
| `dev-verify.md` | 统一跑测入口 `scripts/dev-verify.sh`（ruff + pytest） |
| `deploy-e2e.md` | 部署 e2e：容器与裸机两条干净环境走通命令、断言、CI 与手跑登记 |
| `release-gate.md` | 分支分级、8 个必需检查、main 晋升排程与生产证据 |
| `release-signing.md` | 发布物签名：Ed25519 清单/签名/验签、信任锚、密钥红线、发布与升级流程 |
| `backup-restore.md` | 备份与恢复：容器与裸机两条路线、产物、校验与演练入口 |
| `retry-advice-wiring.md` | 接线 RetryAdvice：`After` 作等待下限、`MaxAttempts` 只压不抬 |
| `lease-deadline-guard.md` | 租约截止 / 回收冷却：双跑根因、7 格实测矩阵、生产参数建议 |
| `attempt-key-claim-cycle.md` | 幂等键 = 认领周期：回收后旧键折叠的根因、键形状决策、矩阵 distinct 1→2 |
| `time-prefs-backfill.md` | 旧库 time_prefs 一次性补录：§2 导出需旧栈检出；§3–§5 是现行 Go CLI |

## 文稿归属

设计/调研/计划类文稿的**唯一家**是主仓 `docs/`。
工作树（`work/*`）里出现的同名文稿一律视为草稿；要长期保留的内容必须收进主仓
`docs/`。本目录不再做文档编号巡检。

与设计/调研类文稿分开——这里的每条内容都按脱敏红线自查过：
不含真实域名/IP/邮箱/手机号/密钥与站点注册信息，示例一律用占位值。
