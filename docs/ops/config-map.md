# 配置地图（运维一页）

> 适用：Go 栈（`server/` + `ui/`）。目的：运营者要知道「改什么去哪个文件、
> 改完怎么生效」，不用读源码。
> 键面唯一事实源是 `server/internal/configdata/registry.json`（编译期嵌进二进制）；
> 本页只讲文件位置与生效方式，不复制每个键的语义。
> 旧栈 SQLite 到新栈 PostgreSQL 的一次性导入见 [`legacy-import.md`](legacy-import.md)。

## 1. 运行文件（只有两份）

| 形态 | 运行文件 | 权限 | 谁读它 |
|---|---|---|---|
| 裸机（systemd） | `/etc/yiban/server.env` | `0600 root:root` | `yiban.service` 的 `EnvironmentFile` |
| 容器（compose） | `deploy/container/compose.env` | `0600`，已 gitignore | `docker compose --env-file`（插值）＋ `env_file`（注入 app） |
| 开发（本机） | `server/.env` | 本地文件 | `set -a; . server/.env; set +a` 后由进程环境读取 |

- Go 栈**不读**仓库根 `.env`。那是旧 Python 栈的配置；容器也不自动加载它
  （Compose 的隐式 `.env` 被显式 `--env-file` 取代）。
- 容器形态没有第二份运行配置：`POSTGRES_PASSWORD` 与所有 `YIBAN_*` 都在
  `compose.env` 这一份里；`YIBAN_DATABASE_URL` 由 compose 从
  `POSTGRES_PASSWORD` 派生，不手写第二遍。
- 裸机形态写入 `/etc/yiban/server.env` 的只有安装器与运维；模板落在
  `/etc/yiban/server.env.example`（0644，无密钥），供照键面补配置。

## 2. 模板与它们的去向

| 模板（入库） | 复制到 | 用途 |
|---|---|---|
| `deploy/baremetal/server.env.example` | `/etc/yiban/server.env`（安装器自动落） | 裸机运行配置；也装到 `/etc/yiban/server.env.example` |
| `deploy/container/compose.env.example` | `deploy/container/compose.env`（手工 `cp` + `chmod 600`） | 容器运行配置＋编排层口令 |
| `server/.env.example` | `server/.env`（开发用） | 本机开发 |
| `.env.example`（仓库根） | 不复制 | **旧 Python 栈专用**；Go 栈不读 |

三份新栈模板的键面由 `server/internal/adapters/config/registry_parity_test.go`
钉住：模板里的键必须与名册一致，秘密键必须为空。

## 3. 我要改什么，去哪改

| 目标 | 改哪里 | 生效方式 |
|---|---|---|
| 服务端行为（`YIBAN_*`） | 裸机 `/etc/yiban/server.env`；容器 `deploy/container/compose.env` | 裸机 `sudo systemctl restart yiban.service`；容器 `docker compose --env-file deploy/container/compose.env -f deploy/container/docker-compose.yml up -d`（重建容器才重读 `env_file`，只 `restart` 不会） |
| 数据库口令 | 容器 `compose.env` 的 `POSTGRES_PASSWORD` | 只影响首次初始化。已有库要改角色口令：先 `ALTER ROLE yiban PASSWORD '…'`，再改 `compose.env`，最后 `up -d` 重建 app（DSN 由它派生） |
| 不可信代理 / 反代地址 | `YIBAN_TRUSTED_PROXIES` | 裸机写 `server.env` 后重启；容器可写 `compose.env`，也可 `export` 后 `up -d`（shell 环境 > `--env-file` > compose 缺省） |
| 照片目录 | `YIBAN_PHOTO_DIR` | 裸机改 `server.env` 后**重跑 `install.sh`**：它按新值重写 `ReadWritePaths` 并 `restart`（目录必须在 `/var/lib/yiban/` 下且不是软链）；容器改 `compose.env` 后 `up -d`，并确认卷挂载点同步 |
| 审计锚点 | `YIBAN_AUDIT_ANCHOR_FILE`（库外 append-only 文件，0600；空＝不做锚点比对） | 改 `server.env` / `compose.env` 后重启；写锚点用 `yiban-cli audit anchor`，裸机 systemd timer 示例见 `deploy/README.md` §6.1 |
| 公开注册人机验证 | `YIBAN_TURNSTILE_MODE`（auto/off/log/on）、`YIBAN_TURNSTILE_SITE_KEY`、`YIBAN_TURNSTILE_SECRET`、可选绑定 `YIBAN_TURNSTILE_EXPECTED_HOSTNAME` / `YIBAN_TURNSTILE_EXPECTED_ACTION` | 改 `server.env` / `compose.env` 后重启；`auto` 在缺密钥时即关闭，`log` 只记录不拦截，`on` 拒绝缺失或无效令牌；只作用于 `POST /api/auth/register`，开启时 CSP 放开 `challenges.cloudflare.com`。绑定项留空不校验；`EXPECTED_ACTION` 开启时必须为 `register`（注册界面控件已固定该动作），设成别的值会让开档注册必 400；任一期望非空而私钥为空即启动错误 |
| 备份落点 | 容器 `YIBAN_BACKUP_HOST_DIR`（宿主绝对路径，缺省 `./backups`） | 下一次 `--profile backup run` 生效；不在 Go 名册 |
| 前端产物 | 裸机 `YIBAN_UI_DIR`（安装器写；`--ui-dir` 升级会一并换页面） | 重跑 `install.sh` 或 `update.sh --ui-dir`；手改后重启 |
| 合规文档 | `YIBAN_DOCS_DIR`（含 `CHANGELOG.md`、`USER_AGREEMENT.md`、`PRIVACY_POLICY.md`；容器镜像自带 `/srv/docs`） | 改 `server.env` / `compose.env` 后重启；更新日志在进程内首读缓存，换文件要重启 |
| systemd 隔离面 | 不手改单元；改 `install.sh` 的生成模板并重装 | 重跑 `install.sh`（重写单元 + `daemon-reload` + `restart`） |
| 版本 / 构建参数 | 仓库根 `VERSION`、`BUILD_VERSION/BUILD_COMMIT/BUILD_TIME` | **构建期**，不是运行配置；改后重新构建发布件 |

## 4. 秘密与非秘密

**秘密（只进运行文件，0600；不进仓库/argv/日志/镜像）**

- `YIBAN_DATABASE_URL`（含口令）
- `YIBAN_HASH_PEPPER`（摘要与审计链；轮换会让审计链断）
- `YIBAN_CREDENTIAL_KEY`（32 字节；轮换会让既有凭据密文无法解密）
- `YIBAN_MAIL_USER`、`YIBAN_MAIL_PASS`、`YIBAN_MAIL_FROM`
  （`YIBAN_RESET_MAIL_ENABLE` 打开时；发件账号、授权码与发件地址）
- `YIBAN_TURNSTILE_SECRET`（公开注册人机验证；不进日志、审计与错误文本）
- `YIBAN_WEBHOOK_SECRET`（`YIBAN_WEBHOOK_ENABLE` 打开时；
  serverchan 的 SendKey 或 custom 的完整 webhook URL）
- `POSTGRES_PASSWORD`（容器编排层；db 初始化与 DSN 派生）

**非秘密（可写模板/文档）**

- 监听地址、`YIBAN_EDGE_MODE`（部署形态；非回环监听必须声明前置
  TLS/VPN，否则启动失败）、时区、并发/节流/窗口、`YIBAN_TRUSTED_PROXIES`、
  `YIBAN_UI_DIR`、`YIBAN_DOCS_DIR`、`YIBAN_PHOTO_DIR`、`YIBAN_AUDIT_ANCHOR_FILE`、SMTP 主机/端口/模式、`YIBAN_BACKUP_HOST_DIR`。
- `YIBAN_TURNSTILE_EXPECTED_HOSTNAME`、`YIBAN_TURNSTILE_EXPECTED_ACTION`
  （令牌绑定的公开期望值；不含秘密，空表示不校验）。

**邮件投递开关**

`YIBAN_RESET_MAIL_ENABLE` 是 Go 侧 SMTP 投递总开关（名称是历史遗留，
不只是重置邮件）：口令重置、设置页测试邮件、通知与每日摘要邮件都受它控制。
关闭时这些邮件都不投递；通知类投递在通知账本记
`skipped(smtp_not_configured)`，启动日志给出显性警告。SMTP 主机/端口/TLS
与发件账号见
`YIBAN_MAIL_SMTP_HOST`、`YIBAN_MAIL_SMTP_PORT`、`YIBAN_MAIL_TLS_MODE`、
`YIBAN_MAIL_USER`、`YIBAN_MAIL_PASS`、`YIBAN_MAIL_FROM`；旧线的
`YIBAN_MAIL_ENABLE` Go 侧不读。

**webhook 推送开关**

`YIBAN_WEBHOOK_ENABLE` 是 webhook 推送渠道总开关，
`YIBAN_WEBHOOK_TYPE` 选出口（serverchan=Server酱 Turbo / custom=自建
webhook，custom 仅 https 且经 SSRF 白名单与解析复核），
`YIBAN_WEBHOOK_SECRET` 是出口凭据（SendKey 或完整 URL，不进日志、
审计与错误文本），`YIBAN_WEBHOOK_COOLDOWN_SEC`（0=不节流）与
`YIBAN_WEBHOOK_DAILY_MAX`（0=不限额）控制同题节流与日额度。webhook 是部署者级的
单一出口，该上限按业务日统计**整条通道**的已发送量，用来镜像第三方通道
（如 Server酱免费版 5 条/天）的日配额，不是按用户计；部署者应按自己通道的
实际额度设置。额度单源在通知账本（只有真发成功才占用，失败不计数）。关闭或密钥为空时通知的 webhook
账本行记 `skipped(webhook_not_configured)`，测试推送回 409。
旧线的 `YIBAN_NOTIFY_*` 键 Go 侧不读，不迁移。

**操作约束**

- 生成：`openssl rand -hex 32`（pepper）、`openssl rand -base64 32`
  （credential key）、`openssl rand -hex 16`（数据库口令）。
- `install.sh` 首配只打印写入路径与指纹（sha256 前 16 位），**不打印值**；
  值只留在 `/etc/yiban/server.env`，root 可读。
- 模板里秘密键一律留空；真实值只出现在运行文件。
- 备份（裸机 `update.sh`、容器 `backup` profile）含凭据密文：目录 0700、
  文件 0600，按秘密级保管。容器备份需要静态加密时在宿主做 GPG，
  口令不放进 `compose.env`。
- production 缺 DSN 直接启动失败；`YIBAN_ALLOW_NO_DB=1` 会被拒绝。

## 5. 校验与查看

```bash
# 已装 CLI 自检（裸机；只读，不改任何文件）
sudo bash deploy/baremetal/update.sh --selfcheck-only   # 0 全 PASS/SKIP；2 有 FAIL

# 容器：看渲染结果，先去敏再输出。完整 config 含秘密，禁止直接粘贴。
docker compose --env-file deploy/container/compose.env \
  -f deploy/container/docker-compose.yml config \
  | sed -E 's/(YIBAN_HASH_PEPPER|YIBAN_CREDENTIAL_KEY|YIBAN_DATABASE_URL|YIBAN_MAIL_PASS|PGPASSWORD|POSTGRES_PASSWORD):.*/\1: <redacted>/'

# 生效中的键面（管理接口，需 master）
curl -fsS https://<域名>/api/admin/settings
```

`docker compose config` 的原始输出包含数据库口令、pepper 与凭据钥：
它只用于本机核对，不得粘进工单、CI 日志或聊天记录。

名册、默认值与每键说明在 `server/internal/configdata/registry.json`；
部署步骤与排障见 `deploy/README.md`。
