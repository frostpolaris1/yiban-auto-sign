# 部署（Go + React 线）

> 适用对象：本仓的**新架构**（`server/` + `ui/`）。
> 根 `README.md` 是项目总览，本文只讲部署。
> 部署 e2e 的命令与断言见 [`docs/dev/deploy-e2e.md`](../docs/dev/deploy-e2e.md)。
> 「改什么去哪、秘密与非秘密、怎么生效」的一页地图见
> [`docs/ops/config-map.md`](../docs/ops/config-map.md)。

## 1. 产物形态

一个 Go 进程同时提供两件事：

- `/api/*`：JSON 接口。
- 其余路径：前端页面。未命中的无扩展名路径回 `index.html`，由前端路由接管深链。

外部依赖只有 PostgreSQL 18。页面文件由 `YIBAN_UI_DIR` 指定；不设该键时进程只提供 API。

TLS 由进程外的反向代理终结。Go 进程不监听公网端口。
Go 进程不做 gzip/brotli 压缩；压缩交给外层反向代理（它已在链路上）。

## 2. 准备

三件必须准备好：

1. PostgreSQL 18，以及一个可连的 DSN。
2. 两个随机的服务端密钥：
   ```bash
   openssl rand -hex 32      # YIBAN_HASH_PEPPER
   openssl rand -base64 32   # YIBAN_CREDENTIAL_KEY
   ```
3. 反向代理与证书。对外必须是 HTTPS：`production` 环境拒绝不安全 cookie。

## 3. 容器部署（推荐）

在仓库根执行：

```bash
cp deploy/container/compose.env.example deploy/container/compose.env
chmod 600 deploy/container/compose.env
# 编辑 compose.env：填 POSTGRES_PASSWORD / YIBAN_HASH_PEPPER / YIBAN_CREDENTIAL_KEY
openssl rand -hex 32      # YIBAN_HASH_PEPPER
openssl rand -base64 32   # YIBAN_CREDENTIAL_KEY
openssl rand -hex 16      # POSTGRES_PASSWORD

docker compose --env-file deploy/container/compose.env \
  -f deploy/container/docker-compose.yml up -d --build
```

镜像里的二进制版本身份来自三个构建参数（`BUILD_VERSION/BUILD_COMMIT/BUILD_TIME`）。
正式构建入口是 `deploy/container/build.sh`：它从仓库根 `VERSION` 读版本，三个值
一次给齐后调 `docker build`：

```bash
bash deploy/container/build.sh "yiban-server:v$(cat VERSION)"
```

不走该入口时（例如上面 `compose up -d --build`），compose 的 `build.args`
从环境取这三个变量，不导出即落 Dockerfile 的显性缺省 `dev/unknown`。
三个值是构建期参数，不进运行时配置名册。构建后验自报版本见 §4.1。

运行配置只来自 `deploy/container/compose.env`（0600 宿主）：
compose 用 `env_file` 把它注入 app，`--env-file` 供 db 的服务口令插值。
**不读取仓库根 `.env`**——旧 Python 栈的配置因此不可能混进 Go 容器。
`YIBAN_DATABASE_URL` 由 compose 从 `POSTGRES_PASSWORD` 派生（口令只有一处来源）。
这三个键只放一份：模板 `deploy/container/compose.env.example` → 运行文件
`deploy/container/compose.env`（0600，已 gitignore）；没有第二份容器配置。

compose 文件顶部固定了项目名 `name: yiban`：首次部署的卷名是
`yiban_pgdata`、`yiban_photos`，与仓库目录名无关；e2e 的 `-p` 仍然优先。
**没有存量迁移**：新线从未部署。只有更早的实验配置（未固定项目名）起过栈时，
旧卷前缀才不同；那种情况按旧项目名手工迁移卷，正常安装不需要。

配置名册随二进制嵌入（`server/internal/configdata/registry.json`），
镜像与安装位里都没有 `registry.json` 文件；`GET /api/admin/settings`
读的就是编译进二进制的那一份。

镜像包含页面：前端在构建段执行 `npm ci && npm run build`，产物落在 `/srv/ui`。

验证：

```bash
curl -fsS http://127.0.0.1:8080/healthz     # {"status":"ok"}
curl -fsS http://127.0.0.1:8080/ | head     # 前端首页 HTML
```

创建第一个 master（同样要显式 `--env-file`：compose 文件里有
`${POSTGRES_PASSWORD:?}` 插值，缺它连 `exec` 都解析不了）：

```bash
docker compose --env-file deploy/container/compose.env \
  -f deploy/container/docker-compose.yml exec -T app \
  /usr/local/bin/yiban-cli user create-master \
  --email you@example.com --password-stdin <<< "$PASSWORD"
```

### 3.1 容器备份（数据库＋照片）

数据卷有两个：`pgdata`（数据库）与 `photos`（签到照片）。
备份是同一条一次性任务，两个都覆盖——只备数据库会丢照片，只备卷会在
数据库写入中途拿到不一致的副本。

```bash
# 在仓库根执行；产物落 deploy/container/backups/<UTC 时间戳>/
docker compose --env-file deploy/container/compose.env \
  -f deploy/container/docker-compose.yml --profile backup run --rm backup
```

任务用 `postgres:18` 镜像（客户端与 db 同版本），产物：

| 文件 | 内容 |
|---|---|
| `db.dump` | `pg_dump -Fc`（含凭据密文与审计行） |
| `db.list` | `pg_restore --list` 清单（证明转储可读；读不了等于没备份） |
| `photos.tar.gz` | 照片卷快照（照片不进数据库备份） |
| `SHA256SUMS` | 以上文件的 sha256；任务内写入后立即 `-c` 校验 |

目录与文件按 `umask 077` 落盘（目录 0700、文件 0600）：备份含凭据密文。
默认落点 `deploy/container/backups`（已 gitignore）；换路径用
`YIBAN_BACKUP_HOST_DIR=/srv/backups`（宿主绝对路径），命令里其余部分不变。

**调度。** 任务不常驻，用宿主 cron 或 systemd timer 定时跑。cron 例：

```cron
15 3 * * * cd /path/to/yiban-auto-sign && /usr/bin/docker compose \
  --env-file deploy/container/compose.env \
  -f deploy/container/docker-compose.yml --profile backup run --rm backup \
  >> /var/log/yiban-backup.log 2>&1
```

systemd timer 等价：`OnCalendar=*-*-* 03:15:00`，service 的 `ExecStart` 就是上面
那条 `docker compose … run --rm backup`。两种方式都只管“拉起任务”，不复制
compose.env 里的秘密（任务自己从同一个 `--env-file` 取）。

**恢复。**

```bash
# 1) 停 app，避免恢复期间还有写入
docker compose --env-file deploy/container/compose.env \
  -f deploy/container/docker-compose.yml stop app

# 2) 数据库：pg_restore 从 stdin 读宿主上的 db.dump（--clean 覆盖同名对象）
docker compose --env-file deploy/container/compose.env \
  -f deploy/container/docker-compose.yml exec -T db \
  pg_restore -U yiban -d yiban --clean --if-exists --no-owner --no-privileges \
  < deploy/container/backups/<时间戳>/db.dump

# 3) 照片：用同一个一次性任务解包到 photos 卷
docker compose --env-file deploy/container/compose.env \
  -f deploy/container/docker-compose.yml --profile backup run --rm \
  --entrypoint sh backup -c 'tar -xzf /backups/<时间戳>/photos.tar.gz -C /photos'

# 4) 起 app 并验活
docker compose --env-file deploy/container/compose.env \
  -f deploy/container/docker-compose.yml start app
curl -fsS http://127.0.0.1:8080/healthz
```

恢复前先把 `<时间戳>` 换成备份目录名，并确认 `sha256sum -c SHA256SUMS` 通过。
需要静态加密时，在宿主对备份目录执行
`gpg --symmetric --cipher-algo AES256 db.dump`，把口令存到独立位置；
容器任务本身不加密（GPG 口令不应进 compose.env 或容器环境）。

保留策略由宿主负责：按需删除旧时间戳目录。不要删除仍被
`update.sh`/人工回退引用的备份。

### 3.2 镜像升级（先补边缘形态键）

拉新镜像或 `--build` 之前，先确认 `deploy/container/compose.env` 里有
`YIBAN_EDGE_MODE=proxy-tls`（§3 首次部署的 compose.env 模板已带；存量部署
往往没有）。容器内监听 `0.0.0.0:8080` 是常规，宿主只发布 `127.0.0.1:8080`，
TLS 由宿主反代终结——这正是 `proxy-tls` 声明的含义。

不加这个键就升级的后果：新二进制的启动边缘判据拒绝「非回环监听＋未声明
形态」，容器起不来；`restart: unless-stopped` 会把进程变成长期重启循环，
而 `docker compose up -d` **仍返回 0**（拉起成功 ≠ 服务活着）。升级后必须验：

```bash
docker compose --env-file deploy/container/compose.env \
  -f deploy/container/docker-compose.yml ps          # app 不得是 Restarting
docker compose --env-file deploy/container/compose.env \
  -f deploy/container/docker-compose.yml logs --tail 20 app
curl -fsS http://127.0.0.1:8080/healthz
```

日志出现 `refusing plaintext edge exposure` 就是缺键：补
`YIBAN_EDGE_MODE=proxy-tls` 后重新 `up -d` 即可，无需回滚镜像。

## 4. 裸机部署（systemd）

前提：宿主机已装 PostgreSQL 18，并能用 DSN 连上。

### 4.1 构建

```bash
# 后端。版本身份由 server/scripts/build-release.sh 注入：它从仓库根
# VERSION（Go 线产品版本单一来源）读版本，连同 commit/build_time 用
# ldflags -X 写进两个二进制，并打印 version/commit/build_time 一行汇总。
# 缺 VERSION / 非 X.Y.Z / 非 git 检出时 exit 2，不产发布件。
bash server/scripts/build-release.sh dist
# Linux 产物：dist/yiban-server 与 dist/yiban-cli（Windows 宿主加 .exe 后缀）。

# 前端
cd ui
npm ci
npm run build      # 产物：ui/dist
cd ..
```

装好后验一下自报版本与 `VERSION` 一致：`dist/yiban-server --version`
（CLI 是 `dist/yiban-cli version`）。发布 tag 用 `v$VERSION`；openapi
`info.version` 是契约版本，不随产品版本走（`server/contracts/README.md`）。

### 4.2 安装

```bash
sudo bash deploy/baremetal/install.sh \
  --server-bin dist/yiban-server \
  --cli-bin dist/yiban-cli \
  --ui-dir ui/dist \
  --database-url 'postgres://yiban:<password>@127.0.0.1:5432/yiban?sslmode=disable'
```

口令含 `@`、`:`、`/` 等字符时必须百分号编码，否则 DSN 解析失败。

安装器完成这些事：

- 建 `yiban` 服务用户与 `/var/lib/yiban`。
- 二进制落 `/usr/local/bin`。
- 页面落 `/var/lib/yiban/ui`（重装时旧页面留 `ui.bak`），并在 `/etc/yiban/server.env` 写 `YIBAN_UI_DIR`。
- 生成密钥并写 `/etc/yiban/server.env`（0600 root:root）；只打印写入位置与
  指纹（sha256 前 16 位），不打印值。
- 同时落一份无密钥模板 `/etc/yiban/server.env.example`（0644）。
- 装 systemd 单元，`enable`＋`restart`（重装也换进程），再探测 `/healthz`。

不给 `--ui-dir` 时只装 API。安装器会打印显性提示。

**systemd 加固。** 安装器生成的 `yiban.service` 在 `User=`/`Group=` 之外带：

| 指令 | 作用 |
|---|---|
| `NoNewPrivileges=true` | 进程及其子进程不得提权 |
| `PrivateTmp=true` | 私有 `/tmp`、`/var/tmp`，不与其他服务共享 |
| `UMask=0077` | 新建文件默认 0600（照片仍由同一进程读取） |
| `ProtectSystem=strict` | 除 `/dev`、`/proc`、`/sys` 外整个文件系统只读 |
| `ProtectHome=true` | `/home`、`/root`、`/run/user` 不可见 |
| `ReadWritePaths=-/var/lib/yiban/photos` | 只开照片目录可写 |

`ReadWritePaths` 取 `server.env` 的 `YIBAN_PHOTO_DIR`（缺省
`/var/lib/yiban/photos`）。安装器会先建好该目录并把它交给服务用户
（`ProtectSystem=strict` 下进程自己建不了目录）。判据是**白名单**：
路径先用 `realpath -m` 归一化（`..` 与软链一起解析），归一化结果必须是
`/var/lib/yiban/` 下的真实子目录；`/var/lib/yiban` 本身、
`/var/lib/yiban-updater` 与其它裸目录一律拒绝。路径本身是软链也拒绝，
`chown` 前再用 `realpath -e` 复核，且只做非递归 `chown -h`。
拒绝发生在任何写入或 `chown` 之前（exit 2）。改照片目录要同时改
`server.env` 并重跑 `install.sh`（它会按新值重写 `ReadWritePaths` 并
`restart` 服务），不需要手写 `systemctl restart`。

升级、回滚、自检与备份都在服务进程之外运行（`update.sh` 以 root 停服、
`pg_dump`、tar 照片、换件、再起服），加固不改变这些路径；`update.sh` 不改写
systemd 单元——已由旧安装器装过的机器要获得加固，重跑一次 `install.sh`。
真 systemd 容器里的 `systemd-analyze verify` 与 `systemctl show` 断言见
`scripts/e2e/deploy-baremetal-e2e.sh` 的 B6b。

创建第一个 master：

```bash
set -a; . /etc/yiban/server.env; set +a
printf '%s\n' "$PASSWORD" | yiban-cli user create-master \
  --email you@example.com --password-stdin
```

### 4.3 升级（一键更新 U2）

```bash
sudo bash deploy/baremetal/update.sh \
  --server-bin dist/yiban-server \
  --cli-bin dist/yiban-cli \
  --ui-dir ui/dist \
  --manifest release/manifest.json \
  --signature release/manifest.sig \
  --pubkey release-pubkey.pem \
  --expect-version 0.7.5
```

一条命令走完：**自检 → 备份（数据库＋照片）→ 停服 → 迁移 → 换件 → 健康检查 →
失败回滚**。脚本不做静默自动应用：它是命令，不是守护进程。

- 大表迁移（如 `00032` 的并发建索引）优先在停服窗口跑 `yiban-cli migrate`
  （5 分钟预算）或本脚本，不要靠重启服务兜底：启动迁移预算 10 分钟，
  被 systemd 取消的 CIC 可能留下 INVALID 索引，处理见 §7.1。
- 签名是默认要求。未签名升级必须显式给 `--allow-unsigned`，脚本会打印 WARN。
- 页面在二进制就位后激活，不会先于新 API 生效；回滚时页面一起换回，
  旧页面留在 `/var/lib/yiban/ui.bak`。
- 漏给 `--ui-dir` 时页面停在旧版本，脚本打印 WARN。

**自检门（停服前，fail-closed）**

用**已安装**的 `yiban-cli selfcheck --json` 跑 U1 判据（配置、数据库 schema、
工具、目录权限、密钥指纹、服务状态）。任何 FAIL 即 `exit 2`，不停服、不写安装位。
已安装 CLI 太旧（不含 `selfcheck`）同样拒绝：自检不可用不等于绿。

只跑自检、不做任何修改（不取锁、不写文件）：

```bash
sudo bash deploy/baremetal/update.sh --selfcheck-only    # 0 全 PASS/SKIP；2 有 FAIL
```
追加 `--cli-bin <新 CLI>` 时同跑边缘形态门（§4.3 的标准命令含该参数）；未给时
只读模式会明说边缘形态面未覆盖——0 不代表形态问题不存在。

**统一备份（停服前，失败即中止）**

落在 `/var/lib/yiban-updater/backups/<UTC时间戳>/`（目录 0700、文件 0600；
`/var/lib/yiban-updater/state/` 只放状态与日志）。**备份根与状态目录都是
root:root 0700**：备份含凭据密文，回滚还会执行备份内的 CLI，因此服务用户
不得能写（U1 自检的 `fs.backup_dir` 也按调用者 root 判权）；每份子目录
0700、文件 0600。

| 文件 | 内容 |
|---|---|
| `db.dump` | `pg_dump -Fc`（含凭据密文与审计行） |
| `db.list` | `pg_restore --list` 的清单（证明转储可读） |
| `db-schema.txt` | 迁移前库名、goose 版本与 public 基表数（恢复后的对账基线） |
| `env.backup` | `/etc/yiban/server.env` 快照（0600；库回滚会改写 DSN，人工回退要用） |
| `photos.tar` | 照片目录快照（照片不进数据库备份）。目录路径先 `readlink -f` 解析（含尾斜杠/软链挂载）；解析结果若是 `/`、系统目录、更新器根或状态/备份根则拒绝备份；**目录内部的软链只存链接本身，不跟随**——避免把软链指向的 root-only 文件读进备份 |
| `bin/yiban-server`、`bin/yiban-cli` | 更新前的二进制（含既有 `.bak` 的归档） |
| `SHA256SUMS` | 以上文件的 sha256，写入后立即校验 |

给了口令（`--backup-passphrase-file` 或环境 `YIBAN_BACKUP_PASSPHRASE`）时，
另外跑 `yiban-cli backup` 产出 `db.sql.gpg`（GPG 对称加密，含行数清单）。
没有口令时只留未加密的 `-Fc` 转储，脚本打印 WARN（跳过 ≠ 绿）。

保留最近 `--keep-backups N` 份（缺省 5；`0` = 不清理）。只删本目录下形如
`20261104T101500Z` 的备份目录；备份失败不删任何东西，半成品目录直接清掉。

更新器的状态/备份根放在 `/var/lib/yiban-updater/{state,backups}`：它与服务用户的
`/var/lib/yiban` **同级**，install.sh 只把 `photos`/`ui` 交给服务用户（不再对整棵
树递归 chown），因此重装不会把更新器根改成 yiban 属主。

**从旧布局升级**：旧版本写在 `/var/lib/yiban/{pre-migrate,backups,updates}` 下的
备份与状态**不会删**。新备份落新根；旧备份仍可按上面「看本次备份」的方式手工
`pg_restore`（文件是 root 0600，需 root 读）。自检的 `fs.backup_dir` 判的是新根，
旧目录（典型是 root:root 0700 的 `pre-migrate`）在场也不会误红。

**状态与日志**

| 路径 | 内容 |
|---|---|
| `/var/lib/yiban-updater/state/update-state.json` | 最近一次更新：`result`（running/success/failed/aborted/interrupted）、`exit_code`、`phase`、版本、备份路径、`db_name_before/after`、`db_schema_before/after`、`db_restore` |
| `/var/lib/yiban-updater/state/update.log` | 追加日志（时间／阶段／结果），一行一事件 |
| `/var/lib/yiban-updater/state/selfcheck-latest.json` | 停服前自检的完整 JSON 报告 |

`/var/lib/yiban/update-state.json`（与更新器的 `/var/lib/yiban-updater/state/`
不是一份）是 U1 的**密钥指纹**状态，只由 `yiban-cli selfcheck --record-keys` 写；
更新成功时脚本会自动调用它。
两份文件都不含 DSN 口令、密钥原文与 GPG 口令。

**失败回滚**

| 失败点 | 行为 | 退出码 |
|---|---|---|
| 签名/对账/版本校验 | 不碰旧件、不停服 | 1 |
| 自检 FAIL / 无 CREATEDB / 备份失败 | 不开始（不停服） | 2 |
| 停服失败 | 什么都没换，服务保持原样 | 2 |
| 迁移失败 | 旧二进制继续服务；库没变就不动库 | 1 |
| 换件后 `systemctl start` 失败 | 与健康失败同一条回滚（换回 server/CLI/UI） | 1（回滚健康）/ 2（仍不健康） |
| 迁移后（换件/健康）失败 | 二进制与 UI 换回旧件；**数据库默认恢复到升级前** | 1 |
| 旧件健康，但备份里的 CLI 没换回（缺件/被篡改拒绝执行） | 旧件继续服务但 CLI 版本不配对；打印 manual action | 2 |
| 数据库恢复失败 | 停住（不启动旧件），打印 manual action | 2 |
| 回滚后仍不健康 | 打印 manual action | 2 |

口令不进 argv：`update.sh` 把 DSN 里的口令摘出来写进 0600 的
`PGPASSFILE`（暂存目录内，进程退出即删），交给 libpq；`psql`/`pg_dump`/
`pg_restore` 的 argv 只留去掉口令的 DSN。URI 的百分号编码会解码，
key=value 形态按 libpq 词法解析；解析不了就 `exit 2`（绝不再把口令塞回 argv）。

页面回滚：换过旧目录就删新目录、把 `ui.bak` 换回；首次装页面就删新目录、
撤掉本轮写的 `YIBAN_UI_DIR`（旧二进制恢复「无页面」形态）。

数据库回滚（默认开启，`--no-restore-db` 关闭）：

1. 只在**停服后**、且本次 `db.dump` 通过 `pg_restore --list` 校验时执行；
2. 迁移前后 goose 版本相同（库没变）就跳过——不为了回滚而回滚；
3. 迁移改变了库时：`CREATE DATABASE yiban_restore_<UTC时间戳>` →
   `pg_restore` 到新库 → 校验新 DSN 的 `current_database()` 与新库同名（绝不写回原库）
   → 校验 goose 版本与基表数和备份基线一致 → 原子改写 `/etc/yiban/server.env` 的
   `YIBAN_DATABASE_URL` → 起旧二进制；
4. **原库原样保留**（迁移过的失败库）供取证；不删、不 `--clean`、不原地覆盖。

前提：连接角色必须有 `CREATEDB`。没有且未给 `--no-restore-db` 时预检直接
`exit 2`，不允许在「失败后回不了库」的状态下开始。
已知代价：健康探测窗口内新二进制写入的行不会保留（恢复到备份时刻）；旧库仍在。

**回滚点与并发**

- 二进制回滚点始终是 `yiban-server.bak`（与旧版相同）；本次升级开始前若已有
  `.bak`，先原样归档进备份目录 `bin/yiban-server.rollback-point`，不覆盖。
- 升级成功后 `.bak` 保留旧件，供人工回退；`--no-restore-db` 时尤其重要。
- `flock` 保证同一时刻只有一个更新；第二个进程 `exit 2`。

**退出码**

| 码 | 含义 |
|---|---|
| 0 | 成功（含 `--selfcheck-only` 全 PASS/SKIP） |
| 1 | 升级失败但已回滚到旧件（旧件在跑且健康）；验签/对账失败 |
| 2 | 用法错误、并发锁、自检 FAIL、预检/备份失败、数据库恢复失败、回滚后仍不健康 |

**runbook：看状态与人工恢复**

```bash
# 1) 看最近一次更新做了什么
sudo cat /var/lib/yiban-updater/state/update-state.json
sudo tail -n 50 /var/lib/yiban-updater/state/update.log

# 2) 看停服前自检的完整报告（FAIL 项在 checks[] 里，status=FAIL）
sudo python3 -m json.tool /var/lib/yiban-updater/state/selfcheck-latest.json | less

# 3) 看本次备份与校验
sudo ls -l /var/lib/yiban-updater/backups/
sudo sh -c 'cd /var/lib/yiban-updater/backups/<ts> && sha256sum -c SHA256SUMS'

# 4) 数据库恢复失败（exit 2）时，按打印的 manual action 操作，等价命令：
#    注意：db.dump 是 root 0600（含凭据密文），postgres 用户读不到原文，
#    先复制一份给它（用完即删），不要改 dump 权限。
sudo -u postgres createdb yiban_restore_manual
sudo install -m 0640 -o postgres -g postgres \
  /var/lib/yiban-updater/backups/<ts>/db.dump /tmp/yiban-restore.dump
sudo -u postgres pg_restore --no-owner --no-privileges \
  -d yiban_restore_manual /tmp/yiban-restore.dump
sudo rm -f /tmp/yiban-restore.dump
sudo sed -i 's|^YIBAN_DATABASE_URL=.*|YIBAN_DATABASE_URL=postgres://…/yiban_restore_manual|' /etc/yiban/server.env
sudo systemctl start yiban.service

# 5) 确认旧件与新 schema 兼容、选择不回库时：
sudo systemctl start yiban.service
```

人工恢复后重跑 `sudo bash deploy/baremetal/update.sh --selfcheck-only` 确认全 PASS，
再重新执行升级。

**自动验证**

`.github/workflows/deploy-gate.yml` 的 `update-rollback-e2e` job 是 required
检查，真跑 update.sh 的干跑契约（`go test ./cmd/cli/ -run 'TestUpdateSh|TestInstallSh'`），
任何非 0 退出判红。需要特权 systemd 容器的完整失败矩阵 R1..R10 不在托管 runner
上跑：它由 `.github/workflows/update-rollback-privileged.yml` 承载（手动触发、
自托管 runner），同样 fail-closed。发布前仍按 `docs/dev/deploy-e2e.md` §8 手跑一遍。

## 5. 反向代理

浏览器只访问代理，代理转给 Go 进程。代理必须做三件事：

1. 终结 TLS。
2. 传 `X-Forwarded-Proto: https`。
3. 传 `X-Forwarded-For`。

建议代理同时下发 HSTS（`Strict-Transport-Security: max-age=31536000; includeSubDomains`）。
Go 进程**不**设 HSTS：TLS 在代理终结，HSTS 必须由同一层统一下发，避免双头取值不一致；
只在确认全站与子域都可长期 HTTPS 后再加 `includeSubDomains`。

服务端只采信 `YIBAN_TRUSTED_PROXIES` 里来源的转发头。不配时：

- 所有请求按代理地址计，登录等受限端点共用同一个 IP 桶（默认 60 次/分钟）。
- 外部 TLS 的登录来源判定看到 `http`：带同源 Fetch Metadata 的现代浏览器走 401，旧浏览器与非浏览器客户端回 403。

容器部署的 compose 默认值已覆盖 Docker 网桥与回环（compose 文件里
`${YIBAN_TRUSTED_PROXIES:-172.16.0.0/12,127.0.0.1}` 插值透传）：

```text
YIBAN_TRUSTED_PROXIES=172.16.0.0/12,127.0.0.1
```

原因：发布端口经网桥网关转发，容器看到的来源是网关，不是 `127.0.0.1`（2026-11-01 实测：`127.0.0.1:8080` 发布 → 容器内 `RemoteAddr=172.18.0.1`）。
外层代理在别的地址时有两种覆盖方式，取值优先级为 shell 环境 > compose.env > compose 缺省：

```bash
# 方式一：shell 环境覆盖（插值透传，优先级最高）
export YIBAN_TRUSTED_PROXIES=192.0.2.10
docker compose --env-file deploy/container/compose.env \
  -f deploy/container/docker-compose.yml up -d
```

```bash
# 方式二：改 deploy/container/compose.env 里的 YIBAN_TRUSTED_PROXIES 行，
# 再用 --env-file 启动（运行配置以 compose.env 为正本）。
```

裸机部署的代理在宿主回环。`install.sh` 新装的 `server.env` 已写入：

```text
YIBAN_TRUSTED_PROXIES=127.0.0.1
```

已有 `server.env` 手工补一行后重启：

```bash
sudo sh -c "printf 'YIBAN_TRUSTED_PROXIES=127.0.0.1\n' >> /etc/yiban/server.env"
sudo systemctl restart yiban.service
```

判据：带 `Origin: https://<你的域名>` 与 `X-Forwarded-Proto: https` 的登录请求不得回 403。

### 5.1 部署形态与公网明文拒绝

三种上线形态都由 `YIBAN_EDGE_MODE` 声明：

| 形态 | 典型拓扑 | 配置 |
|---|---|---|
| A 有域名＋Cloudflare | 回环反向代理或 Tunnel | 回环反代：`YIBAN_EDGE_MODE=loopback`；Tunnel：`tunnel` |
| B 无域名 | TLS 反向代理，或 VPN/内网 | 回环反代：`loopback`；只在内网暴露：`vpn`；非回环监听必须 `proxy-tls` 或 `vpn` |
| C 源站隐藏 | Cloudflare Tunnel | 回环回源：`YIBAN_EDGE_MODE=tunnel` |

判据在启动、`yiban-cli selfcheck` 与 `yiban-cli doctor` 三处同源（`core/edge`）：

- 监听回环（`127.0.0.1`/`::1`）→ 放行，形态闭集内任意（未知形态即使回环也 FAIL）。
- 非回环 ＋ `proxy-tls`/`tunnel`/`vpn` → 放行并 WARN：前面必须有 TLS/VPN。
- 非回环 ＋ `auto`（未声明）→ 拒绝启动；selfcheck 报 FAIL。
- 非回环 ＋ `plain-http-dev` → 仅 `development`/`test` 放行；production 拒绝。

缺省拒绝公网明文：回环是唯一无需声明的安全形态。
`0.0.0.0:8080` 这类监听必须说清前面是谁终结 TLS，否则服务拒绝启动。
`plain-http-dev` 不是上线形态，只给本地联调。
容器模板监听 `0.0.0.0:8080`，因此固定声明 `proxy-tls`；宿主仍只发布 `127.0.0.1:8080`。
升级前 `update.sh` 会用**暂存的新 CLI** 再跑一道「边缘形态门」（§4.3 的标准命令含
`--cli-bin`）：新件判「公网明文＋未声明形态」即 exit 2，不停服、不写安装位——
已装旧 CLI 没有 edge 行，首升级不再假绿。未给 `--cli-bin` 或新件早于边缘判据时
门只 WARN：这种情况首次升级先按上表给 `server.env` 补 `YIBAN_EDGE_MODE`。
只读预检（`--selfcheck-only`）同口径：给 `--cli-bin` 会一并跑该门，未给则显式提示边缘面未覆盖。

### 5.2 边缘诊断（doctor）

`yiban-cli doctor` 的边缘诊断面看 `edge.diagnosis` 行（形态判据与启动同源
`core/edge`，可信代理表解析与启动同源 `ratelimit.ParseTrustedProxies`——
启动会拒绝的坏值这里同判 FAIL；只做只读配置诊断，不做网络探测）：

| 组合 | 判定 | 含义 |
|---|---|---|
| `proxy-tls`/`tunnel` ＋ `YIBAN_TRUSTED_PROXIES` 为空 | **FAIL** | 转发头一律不采信：客户端 IP 退化为代理对端，限流与审计全记同一来源 |
| 代理表含解析不了的值（如 `127.0.0.1/33`） | **FAIL** | 启动装配同款解析器会拒绝启动：体检与启动同口径，不留「体检绿、启动炸」缝 |
| `loopback` ＋ 代理表含覆盖非回环地址的条目（`10.0.0.0/8`、`127.0.0.0/7` 均算） | WARN | 回环监听收不到这类对端，反代声明与形态不符（同机反代填 `127.0.0.1` 是裸机正确形态，不 WARN） |
| `proxy-tls` ＋ 代理表已配 | OK＋提示 | 确认源站只允许可信段直达：防火墙只放行 CF 段，或源站启 mTLS；否则绕过声明直连源站仍是明文 |
| 形态与监听不一致（含 `auto`×非回环） | FAIL | 即 §5.1 启动拒绝的情形，与 `env.edge_mode` 行同判据 |

第一行的修复示例：同机 Caddy/Nginx/cloudflared 填
`YIBAN_TRUSTED_PROXIES=127.0.0.1,::1`；cloudflared 在他机或经 CF 边缘直连源站时
填 CF 段（清单见 https://www.cloudflare.com/ips/ ，如 `173.245.48.0/20,103.21.244.0/22`）。

手工核对（对外形态与监听面，各一条命令）：

```bash
# ① 对外响应头：经 Cloudflare 应有 cf-ray；Server 值是反代下发的，不是 Go 进程的。
curl -sI https://<你的域名>/healthz | grep -iE '^HTTP/|cf-ray|server:'
# ② 监听面：production 只应绑回环；公网口属于反代，不属于 Go 进程。
ss -ltn | grep -E '47183|8080'
```

### 5.3 源站隐藏（三选一）

目标：公网请求只能经预期入口（隧道／CDN／VPN）到达，绕过入口直连源站 IP 的流量
一律不通。共同不变式与 §1 相同：应用只绑回环（`YIBAN_HTTP_ADDR` 缺省
`127.0.0.1:47183`），公网网卡上不存在应用端口。形态键 `YIBAN_EDGE_MODE` 的取值
闭集与拒绝启动判据见 §5.1；本节只讲拓扑怎么选（有无域名、用户是否装客户端），
每个方案末尾给出对应的形态与代理信任取值。
容器形态例外在监听不在形态：容器内监听 `0.0.0.0:8080`，形态缺省声明
`proxy-tls`（前置＝宿主反代终结 TLS），宿主只发布 `127.0.0.1:8080`，
`YIBAN_TRUSTED_PROXIES` 用模板缺省 `172.16.0.0/12,127.0.0.1`（§3）。宿主侧改按
方案一回源时把 `YIBAN_EDGE_MODE` 换成 `tunnel`，按方案三换成 `vpn`——
**容器监听保持 `0.0.0.0` 不动，改回回环端口发布会直接失效**。下文监听与
取值写法是裸机形态；容器部署时三个方案都配在宿主侧。

#### 方案一：Cloudflare Tunnel（首选，零入站端口）

原理：`cloudflared` 只向 Cloudflare 边缘发起**出站**连接，源站不开任何入站端口；
公网流量经隧道回到本机回环再转给应用。

```bash
# 安装 cloudflared：按发行版用官方 apt/rpm/deb 源（官方文档 Origin Outbound 页）。
cloudflared tunnel login                        # 浏览器授权，取回 cert.pem
cloudflared tunnel create yiban                 # 输出 tunnel UUID 与凭据 JSON 路径
cloudflared tunnel route dns yiban <你的域名>     # 给域名加隧道记录，无需手填 IP
```

`/etc/cloudflared/config.yml`（UUID 与路径按上一步输出替换）：

```yaml
tunnel: <TUNNEL_UUID>
credentials-file: /etc/cloudflared/<TUNNEL_UUID>.json
ingress:
  # 运维指标不对外：在隧道入口直接拒绝（部署面是主控，应用层白名单是纵深）。
  - hostname: <你的域名>
    path: ^/metrics$
    service: http_status:403
  - hostname: <你的域名>
    service: http://127.0.0.1:47183   # 应用监听地址：回环回源
  - service: http_status:404          # 兜底项必带，否则配置校验失败
```

```bash
cloudflared tunnel ingress validate   # 先校验，红则不装服务
sudo cloudflared service install      # 注册 systemd 服务并开机自启
```

应用侧：`YIBAN_EDGE_MODE=tunnel`；`YIBAN_TRUSTED_PROXIES=127.0.0.1`
（cloudflared 与进程同机，来源恒为回环；装在另一台机器时填那台的地址）。
cloudflared 回源带 `X-Forwarded-For` 与 `CF-Connecting-IP`，限速与登录来源判定
因此拿到客户端真实 IP，而不是隧道地址。防火墙不需要为 80/443 放行任何入站。

#### 方案二：橙云代理＋源站防直连（有域名，保留本机反代）

前提：域名托管 Cloudflare 且 A/AAAA 记录开启代理（橙云）。TLS 在 Cloudflare
边缘终结；源站 nginx/caddy 监听**公网 443**（经防火墙只对 Cloudflare 段可达），
再经本机回环把流量转给应用。控制台 SSL/TLS 模式必须 **Full (strict)** 并开启
Always Use HTTPS：Flexible（或放行 http 访客）时边缘会去连源站 **80**——被防火墙
白名单挡死，表现为 522。

第一道防线——防火墙白名单（真正的防线）：公网入站只放行 Cloudflare 当前 IP 段
的 443，其余全拒。**IP 段会变动，不要抄死列表**：以
<https://www.cloudflare.com/ips/>（等价 JSON API
`https://api.cloudflare.com/client/v4/ips`）为准，配成每周任务重新拉取。
ufw 命令模板（执行前确认带外访问可用，避免把自己锁在门外）：

```bash
set -euo pipefail
# 1) 取回 Cloudflare v4/v6 段并校验非空：空值＝API/网络异常，立即中止，不动防火墙。
#    jq 缺失时改按 https://www.cloudflare.com/ips/ 手列 CIDR。
ips_json=$(curl -fsS https://api.cloudflare.com/client/v4/ips)
cf_v4=$(jq -r '.result.ipv4_cidrs[]' <<<"$ips_json")
cf_v6=$(jq -r '.result.ipv6_cidrs[]' <<<"$ips_json")
{ [ -n "$cf_v4" ] && [ -n "$cf_v6" ]; } || { echo "Cloudflare 段为空，中止" >&2; exit 1; }
# 2) 启用前确认管理通道：已放行 22/tcp，或云平台控制台（带外）可用；否则先停下。
sudo ufw status | grep -qE '^22/' || echo "WARN: 未见 SSH 入站规则，确认带外可达再继续" >&2
# 3) 改策略：默认拒入站，仅对 Cloudflare 段开 443（v4＋v6）。
#    ufw 需 /etc/default/ufw 的 IPV6=yes（缺省即开）。源站即使暂无 AAAA 记录，
#    v6 循环也无害；留着它，日后加 AAAA 不会踩「规则漏配」的坑。
sudo ufw default deny incoming
for cidr in $cf_v4; do sudo ufw allow from "$cidr" to any port 443 proto tcp; done
for cidr in $cf_v6; do sudo ufw allow from "$cidr" to any port 443 proto tcp; done
# 4) 启用并逐条核对；确认无误才断开当前会话。
sudo ufw enable
sudo ufw status numbered
```

第二道——反代层拒绝不带 CDN 头的请求（只防误连）：经 Cloudflare 回源的请求必带
`CF-Connecting-IP`，缺失说明对方在直连源站 IP。Nginx：

```nginx
server {
    listen 443 ssl;                      # 证书用 Cloudflare 的源站证书或 Let's Encrypt
    server_name <你的域名>;
    # 缺 CF-Connecting-IP＝绕过 CDN 的直连。注意：该头可伪造，此条只防误连与
    # 裸扫描；真正的防线是上面的防火墙白名单或下面的 Authenticated Origin Pulls。
    if ($http_cf_connecting_ip = "") { return 444; }
    # 运维指标不对外：反代层显式拒绝（主控），不依赖应用层网段白名单。
    location = /metrics { return 403; }
    location / {
        proxy_pass http://127.0.0.1:47183;
        # Host 必须透传公网域名：缺 Sec-Fetch-Site 的客户端走服务端兜底同源判据
        # scheme://Host，不透传时 Host 是 127.0.0.1:47183，这类登录回 403。
        # 同时把 YIBAN_PUBLIC_BASE_URL 设为公网 https 基址（判据与之同源）。
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Proto https;
        # 前提：防火墙白名单/mTLS 保证连接只来自 Cloudflare，客户端 IP 直接取
        # CF-Connecting-IP。不要用 $proxy_add_x_forwarded_for——那会把边缘 IP 追加成客户端。
        proxy_set_header X-Forwarded-For $http_cf_connecting_ip;
    }
}
```

Caddyfile 等价（`handle` 顺序：先拒直连，再回源）：

```caddyfile
<你的域名> {
	# 运维指标不对外：反代层显式拒绝（主控）。
	@metrics path /metrics
	handle @metrics {
		respond "forbidden" 403
	}
	@no-cf {
		not header CF-Connecting-IP *
	}
	handle @no-cf {
		respond "forbidden" 403
	}
	handle {
		reverse_proxy 127.0.0.1:47183 {
			# 与 nginx 同前提：直连对端是 CF 边缘，缺省会把它追加进 XFF。必须用
			# header_up 覆盖为 CF-Connecting-IP（防火墙/mTLS 保证对端是 CF）；
			# 仅配 trusted_proxies 不够——信任后 Caddy 仍追加边缘 IP 一跳，应用
			# 右起取首个不可信跳仍是边缘 IP。Host 缺省透传。
			header_up X-Forwarded-For {http.request.header.CF-Connecting-IP}
		}
	}
}
```

可选加固——Authenticated Origin Pulls（mTLS）：控制台 SSL/TLS → Origin Server
开启后，Cloudflare 回源出示客户端证书，非 Cloudflare 连接在 TLS 握手层即被拒，
比头部判据不可伪造。nginx 配 `ssl_client_certificate <CF client CA.pem>` 加
`ssl_verify_client on`，caddy 用 `client_auth` trust pool；证书与步骤见官方文档
<https://developers.cloudflare.com/ssl/origin-configuration/authenticated-origin-pull/>。

应用侧：`YIBAN_EDGE_MODE=loopback`（应用绑回环；非回环监听才需 `proxy-tls`）；
`YIBAN_TRUSTED_PROXIES=127.0.0.1`。

#### 方案三：VPN／内网（无公网域名兜底）

适用：自用或小范围，不暴露任何公网入口。源站与访问者加入同一 Tailscale 或
WireGuard 网络，成员之外不可达。**应用仍绑回环，TLS 必须在 VPN 边缘终结**：
production cookie 是 `Secure`＋`__Host-` 前缀，浏览器在非 https 源直接拒收——
「应用监听 VPN 地址、明文直连」不是上线形态，登录必败（现象对照 §7 排障表）。
两种终结写法：

```bash
# A. Tailscale：serve 在 VPN 边界自动签 tailnet 域证书并终结 TLS，
#    回源本机回环；应用侧不需要任何公网入口。
sudo tailscale up
sudo tailscale serve --bg 47183  # https://<机名>.<tailnet>.ts.net → 127.0.0.1:47183
#                                 （tailscaled 以 root 运行需 sudo；rootless 装法可省）

# B. WireGuard／本机反代：nginx/caddy 只绑 VPN 地址收 TLS，回环回源。
#    listen 100.x.y.z:443 ssl; proxy_pass http://127.0.0.1:47183;
#    并传 X-Forwarded-Proto: https（§5 代理三件事）。
```

应用侧：`YIBAN_EDGE_MODE=vpn`（声明拓扑意图；回环监听本身已满足判据）；
`YIBAN_TRUSTED_PROXIES=127.0.0.1`（TLS 终结组件与应用同机，经回环转发）。

- 防火墙：**WireGuard 的 UDP 监听端口（默认 51820）必须放行入站**，可把源限制为
  对端公网地址（`sudo ufw allow from <对端公网IP> to any port 51820 proto udp`）；
  「全部公网入站拒绝」对 WG 不成立，`wg0.conf` 里再用 AllowedIPs 收网段。
  Tailscale 无需开端口，但防火墙全拒**入站** UDP 时会退化为 DERP 中继，延迟与
  带宽明显受损；要保留直连打洞，放行**入站** UDP 41641（tailscaled 的监听端口；
  ufw 缺省允许出站，写「放行出站」是空操作）。
- 代价：每个使用者都要装客户端；公开注册场景不适用。

#### 源站 IP 泄露自查（发布前必跑）

三个方案的前提都是源站公网 IP 未曾泄露。逐项检查，任一项命中就先处置再上线：

1. DNS 历史：用 SecurityTrails、ViewDNS.info、OTX Passive DNS 等第三方工具查
   域名历史 A 记录。出现过源站 IP：要么更换源站 IP，要么改用方案一（Tunnel
   路由与 IP 解耦，旧 IP 泄露不再影响隐藏性）。
2. CT 日志：`curl -s "https://crt.sh/?q=%25.<你的域名>&output=json"` 枚举本域及
   全部子域的历史证书；再用 `curl -s "https://crt.sh/?q=<源站公网IP>&output=json"`
   直接按 IP 检索。签给过 IP（CN/SAN 含 IP）即该 IP 已永久进入公开日志。
3. 子域扫描：dev/www/mail/api/old 等历史子域最常见源站直连记录。证书名穷举加
   逐个 `dig +short <子域>`，确认现存解析目标都是 CDN/隧道地址而非源站 IP。
4. 旁路通道：邮件头 `Received`、第三方拨测监控、直连源站的 webhook 回调都会
   带出源站 IP；发布前通读一遍对外配置。

#### SSH 最小面

源站隐藏不含 SSH，管理通道自己也要收口（防火墙收紧前先确认下列任一条已就位，
避免锁死）：

- 只允许密钥、禁口令、禁 root 直登：`/etc/ssh/sshd_config` 设
  `PasswordAuthentication no`、`PermitRootLogin no`，白名单 `AllowGroups ssh-users`。
- 改动生效方式：保持一个已登录会话，`sudo systemctl restart sshd` 后另开终端
  验证能登再退出旧会话。
- 再收一层：非默认端口（`Port 22022`，只降扫描噪音，不是防线），或直接关掉
  22 入站，改走 Cloudflare Access（浏览器→SSH）或 Tailscale SSH。

## 6. 关键配置

| 键 | 作用 | 缺省 |
|---|---|---|
| `YIBAN_DATABASE_URL` | PostgreSQL DSN | production 必填；其他环境留空须显式 `YIBAN_ALLOW_NO_DB=1` |
| `YIBAN_HASH_PEPPER` | 摘要与审计链密钥 | 必填 |
| `YIBAN_CREDENTIAL_KEY` | 凭据加密钥（32 字节；单密钥，不支持轮换，更换会使既有凭据与 SMTP 口令密文全部不可解密，多 kid 重加密未实现） | 必填 |
| `YIBAN_HTTP_ADDR` | 监听地址 | `127.0.0.1:47183` |
| `YIBAN_EDGE_MODE` | 部署形态（`auto`/`loopback`/`proxy-tls`/`tunnel`/`vpn`/`plain-http-dev`）；非回环监听必须声明前置 TLS/VPN，否则拒绝启动 | `auto`：非回环即拒绝 |
| `YIBAN_UI_DIR` | 前端产物目录（含 `index.html`） | 空：只提供 API |
| `YIBAN_DOCS_DIR` | 合规文档目录（`CHANGELOG.md`、`USER_AGREEMENT.md`、`PRIVACY_POLICY.md`） | 空或文件缺失：`/api/changelog` 回「暂无更新日志」，`/terms` 与 `/privacy` 回占位页 |
| `YIBAN_TRUSTED_PROXIES` | 可信代理 IP/CIDR，逗号分隔 | 空：不信任转发头（compose 默认 `172.16.0.0/12,127.0.0.1`） |
| `YIBAN_METRICS_ALLOWED_CIDRS` | `/metrics` 应用层允许来源网段（逗号分隔 CIDR）；网段外一律 404；未设置用缺省，显式设为空/纯空白=全部拒绝；非法值启动失败 | 回环 + RFC1918 + 链路本地 + ULA |
| `YIBAN_PHOTO_DIR` | 照片目录 | `data/photos` |
| `YIBAN_AUDIT_ANCHOR_FILE` | 库外审计锚点文件（append-only，0600） | 空：巡检端点不做锚点比对 |
| `YIBAN_TURNSTILE_MODE` / `_SITE_KEY` / `_SECRET` | 公开注册的人机验证（auto/off/log/on）；两把密钥成对设置，开启时 CSP 放开 Cloudflare 源 | `auto`：缺密钥即关闭 |
| `YIBAN_TURNSTILE_EXPECTED_HOSTNAME` / `_EXPECTED_ACTION` | 可选的令牌绑定：回执 hostname（忽略大小写）或 action（区分大小写）不匹配即判令牌不合格；留空不校验。开启 action 时必须设为 `register`——注册界面控件已固定携带该动作，设成别的值会让开档注册必 400。任一期望非空而私钥为空即启动错误 | 两项都空 |
| `YIBAN_EMAIL_DOMAIN_ALLOWLIST` / `_BLOCKLIST_EXTRA` | 注册邮箱域名管控：白名单非空即白名单制（仅精确命中放行，黑名单不再参与；配了却解析不出有效域名则**拒绝启动**，不静默回落）；追加表与内置一次性域名黑名单合并（祖先域匹配，表内 `x.com` 连带拦 `sub.x.com`）。拒绝回 400，文案不回显命中哪张表 | 两项都空（内置一次性域名黑名单生效） |
| `YIBAN_EMAIL_DOMAIN_REGISTER_LIMIT` / `_WINDOW_SEC` | 同一邮箱域名滑动窗口内注册成功的账号上限（只计成功，失败自动释放）与窗口秒数；到顶该域回 429 并带 `Retry-After`。它是跨 IP 兜底，与公开注册每 IP 桶（下表）配合：每 IP 桶挡单一来源，域名桶防跨 IP 灌号，不会因少数假地址就封死整个公共邮箱域。单进程内存态，多副本各自计 | 20 / 600；上限设 0 关闭 |
| `YIBAN_REGISTER_IP_LIMIT` / `_WINDOW_SEC` | 公开注册（`POST /api/auth/register`）每客户端 IP 在滑动窗口内的请求上限与窗口秒数；超限回 429 并带 `Retry-After`。来源 IP 走 `YIBAN_TRUSTED_PROXIES` 的可信代理解析。单进程内存态，多副本各自计 | 5 / 600（沿用旧栈生产实测的 5 次/10 分钟）；上限设 0 关闭 |

完整名册与每键说明见 `server/internal/configdata/registry.json`（编译期嵌入二进制）。

### 6.1 审计锚点（建议开启）

`GET /api/admin/audit-status` 只复算链内自洽；DB owner 禁用触发器后删首/尾行，
链内仍然自洽。库外锚点把链头（seq/count/hash）写到数据库之外，巡检时比对：
删前缀、截尾、整表清空与链尾重签都会 `ok=false`。库内 `anchor_meta` 单行高水位
（seq＋head_hash）再兜一层：锚点文件末行被删或整文件消失时，巡检报
`anchor_truncated`，不会因为剩余行仍自洽而放行。
锚点只覆盖到写入时刻，其后的新增行被删需要离机副本（备份/外发）才能发现。
锚点文件本身必须放在数据库权限之外（0600，只有服务/运维用户可写）；
同一 uid 仍可同时改写文件和库内高水位，离机副本是最后一道防线。
备份时把锚点文件一并归档；恢复旧备份后按下面的第 3 步重新播种。

1. 在运行配置里设 `YIBAN_AUDIT_ANCHOR_FILE`（空值＝不启用）：
   - 裸机建议 `/var/lib/yiban/audit-anchor.log`（服务用户可写；服务进程只读）。
   - 容器建议 `/data/photos/audit-anchor.log`（落在 photos 卷，随卷保留；
     blob 回收只认两层摘要目录，不会碰根下这个文件）。
2. 裸机：用 systemd timer 每日追加一次链头。`/etc/yiban/server.env` 是
   0600 root:root，`yiban` 用户直跑 cron 读不到它；systemd 以 root 读
   `EnvironmentFile` 后再降权到 `yiban`，这是唯一能同时满足权限与身份的写法。
   把下面两个单元装进 `/etc/systemd/system/`：
   ```ini
   # yiban-audit-anchor.service
   [Unit]
   Description=Yiban audit anchor
   After=network-online.target postgresql.service
   Wants=network-online.target

   [Service]
   Type=oneshot
   User=yiban
   Group=yiban
   EnvironmentFile=/etc/yiban/server.env
   ExecStart=/usr/local/bin/yiban-cli audit anchor
   ProtectSystem=strict
   ProtectHome=true
   ReadWritePaths=/var/lib/yiban
   NoNewPrivileges=true
   PrivateTmp=true
   UMask=0077
   ```
   ```ini
   # yiban-audit-anchor.timer
   [Unit]
   Description=Daily Yiban audit anchor

   [Timer]
   OnCalendar=*-*-* 03:10:00
   Persistent=true
   RandomizedDelaySec=300

   [Install]
   WantedBy=timers.target
   ```
   ```bash
   sudo systemctl daemon-reload
   sudo systemctl enable --now yiban-audit-anchor.timer
   sudo systemctl list-timers yiban-audit-anchor.timer
   journalctl -u yiban-audit-anchor.service   # 链头前进一行 seq/count/hash，安静日一行 already anchored
   ```
   容器：在宿主用 cron 进容器执行（compose 已把运行配置注入 app 容器）：
   ```cron
   10 3 * * * root cd /opt/yiban && docker compose --env-file deploy/container/compose.env -f deploy/container/docker-compose.yml exec -T app /usr/local/bin/yiban-cli audit anchor >> /var/log/yiban/audit-anchor-cron.log 2>&1
   ```
   命令输出是一行 `audit anchor: seq=… count=… hash=…`；锚点文件本身由命令追加，
   不要把 stdout 重定向到同一个锚点文件（日志的 `>>` 目标不是锚点文件）。
   链头未前进时重跑是幂等的：输出 `already anchored`，不追加、不写 meta，
   安静日的每日 timer 不再往文件里堆"同 seq 新时间戳"行。
3. 恢复旧备份或手工整表清理后，锚点会指向已不存在的链头并持续判红
   （`anchor_status=mismatch`、`anchor_reason=anchor_truncated`）。这是预期。
   确认是合法回滚后走闭环：**停服 → 移走旧锚点文件（留取证）→
   `--reseed` 显式重播种 → 巡检回 `ok`**。重播种必须走单元同款身份：
   `/etc/yiban/server.env` 是 0600 root:root，`yiban` 直跑读不到，systemd
   以 root 读 `EnvironmentFile` 后降权到 `yiban`——锚点文件属主保持 `yiban`，
   后续 timer 才接得上。用一次性 transient 单元，**不要**给常驻 service 的
   `ExecStart` 加 `--reseed`（那等于天天放弃检测）：
   ```bash
   sudo systemctl stop yiban.service
   sudo mv /var/lib/yiban/audit-anchor.log /var/lib/yiban/audit-anchor.log.forensic-$(date +%F)
   sudo systemd-run --unit=yiban-anchor-reseed --wait \
     -p EnvironmentFile=/etc/yiban/server.env \
     -p User=yiban -p Group=yiban -p ReadWritePaths=/var/lib/yiban \
     /usr/local/bin/yiban-cli audit anchor --reseed
   # stderr 一行 "--reseed 显式重播种（运维动作）…"，stdout 一行 reseed seq=…
   sudo systemctl start yiban.service
   ```
   巡检回到 `anchor_status=ok` 即闭环完成（`GET /api/admin/audit-status`；
   或再跑一次**不带 flag** 的 `audit anchor`——输出 `already anchored`
   同样说明文件与 meta 已一致）。信任假设同时写进 flag 说明与代码注释：
   `--reseed` 走 `OverwriteAnchorMeta` 无条件覆盖 `anchor_meta`（绕开棘轮），
   只允许人工确认过的恢复动作使用；日常路径的同 seq 异哈希直写会被新棘轮
   （`seq >` 或 `seq =` 且 `line_hash` 相同）拒绝。
   容器形态同理（compose 已注入运行配置），恢复窗口里手动进容器跑：
   ```bash
   docker compose --env-file deploy/container/compose.env -f deploy/container/docker-compose.yml \
     exec -T app /usr/local/bin/yiban-cli audit anchor --reseed
   ```

容器形态另有两个编排层变量，不进 Go 名册，也不在镜像里：`POSTGRES_PASSWORD`
（db 初始口令，同时是派生 `YIBAN_DATABASE_URL` 的唯一来源）与
`YIBAN_BACKUP_HOST_DIR`（备份宿主目录，缺省 `./backups`）。两者都只在
`deploy/container/compose.env` 或 shell 环境里给。

### 6.2 人机验证（Cloudflare Turnstile）

公开注册可接人机验证，只在配好密钥时生效；密钥属于运行配置，**不进仓库**。

1. 在 Cloudflare 控制台 → Turnstile → Add widget，填站点域名，拿到
   site key（公开）与 secret（秘密）。Cloudflare 提供恒过/恒败测试密钥，
   本地联调可先用测试值。
2. 只把两把密钥写进运行配置，二者要么都给、要么都不给：
   - 裸机：`sudo sh -c "printf 'YIBAN_TURNSTILE_SITE_KEY=...\nYIBAN_TURNSTILE_SECRET=...\n' >> /etc/yiban/server.env"`
     （`install.sh` 生成，0600 root:root；systemd 以 root 读后降权，普通用户读不到）。
   - 容器：改 `deploy/container/compose.env`（`.gitignore` 已忽略，经
     `--env-file` 注入；不要写进 `docker-compose.yml`）。
   仓库里三份 `*.env.example` 只留空占位；`TestTemplatesMatchRegistry`
   会钉住键面与「sensitive 键必须为空」，改动模板即红。
   还可选配 `YIBAN_TURNSTILE_EXPECTED_HOSTNAME` 与 `YIBAN_TURNSTILE_EXPECTED_ACTION`
   把令牌绑到站点与动作：留空不校验；填了就必须与回执一致，否则算令牌不合格
   （`on` 档 400，不是 502）。**开 `_EXPECTED_ACTION` 时必须填 `register`**：
   注册界面控件固定带 `action: 'register'`，填别的值会让开档注册全部失败。
   任一期望非空而私钥为空是启动错误。
3. `YIBAN_TURNSTILE_MODE`：缺省 `auto`（两把齐备即强制校验）；先设 `log`
   观察几天（只记 outcome/codes，不拦注册），确认无误再设 `on`；
   `off` 等于关闭，CSP 回到不含 Cloudflare 源的旧基线。
4. 重启服务后验：`GET /api/auth/registration` 的 `turnstile_site_key` 非空；
   注册页出现控件；响应头 CSP 含 `https://challenges.cloudflare.com`；
   日志只出现校验结果与错误码，不出现令牌或私钥。
5. 轮换：在 Cloudflare 侧 roll secret，改文件、重启即可，无需重新构建——
   密钥不编译进二进制，也不进镜像、CI 或前端产物。
6. 形态分级提示：`yiban-cli doctor` 的 `db.registration_guard` 会在
   「公开注册已开启＋Turnstile 关闭＋监听可公网访问」时打 `[WARN]` 并给出
   建议（配 `on` 或关注册）；纯回环绑定因无法排除 Tunnel/反代前置，按
   fail-closed 也告警。注册关闭与私网（VPN/内网）绑定不告警。该检查只提示，
   不影响 doctor 退出码，也不改变注册强制逻辑。

### 6.3 入站限流（含建号闸）

总开关 `YIBAN_RATE_LIMIT_ENABLE`（缺省 `true`；production 下关它是启动错误）。
进程内令牌桶，单实例语义；多实例部署时限流只在各进程内成立。
超限一律回 HTTP 429 `rate_limited`（带 `Retry-After` 秒数）。三个独立每 IP 桶
加每账号桶：

| 桶 | 键（缺省） | 覆盖路由 |
|---|---|---|
| 通用每 IP | `YIBAN_RATE_IP_PER_MIN`（60）/ `YIBAN_RATE_IP_BURST`（20） | 登录、忘记密码、重置、改密、`/api/me/restore`、`/api/accounts/detect`、`/api/accounts/:id/verify`、`/api/accounts/:id/person-name`、`/api/accounts/:id/sign`、`/api/accounts/batch/sign`、`/api/accounts/:id/device-refresh` |
| 每账号键 | `YIBAN_RATE_ACCOUNT_PER_MIN`（10）/ `YIBAN_RATE_ACCOUNT_BURST`（5） | 按规范化邮箱、令牌摘要、用户/账号 id 等账号键计数（登录失败、改密、账号写操作等） |
| 建号每 IP | `YIBAN_RATE_CREATE_PER_MIN`（10）/ `YIBAN_RATE_CREATE_BURST`（5） | 仅 `POST /api/accounts` |
| 导出每 IP | `YIBAN_RATE_EXPORT_PER_MIN`（6）/ `YIBAN_RATE_EXPORT_BURST`（2） | 仅 `GET /api/admin/audit/export`、`GET /api/admin/tasks/export` |
| 公开注册每 IP | `YIBAN_REGISTER_IP_LIMIT`（5）/ `YIBAN_REGISTER_IP_WINDOW_SEC`（600） | 仅 `POST /api/auth/register` |

公开注册单独成闸：默认 5 次/10 分钟沿用旧栈生产实测值，与通用桶（60/分钟）
分开后，单一来源的注册洪水既不占登录/签到额度，也不能用 5 个假地址把整个
公共邮箱域打到 429。域名桶（`YIBAN_EMAIL_DOMAIN_REGISTER_LIMIT`，默认 20；
只数成功注册、失败自动释放）保留为**跨 IP 兜底**，封顶分布式灌号速率。
两种桶都是单进程内存态，多副本各自计。注册闸位于会话解析与口令派生之前，
超限请求不付 KDF、不落库。

建号单独成闸：批量建号脚本是主要风险面，通用桶的 60/min 对它太松；独立桶
又保证建号洪峰与登录/签到流量互不挤兑。闸位于会话解析之前，超限请求不进
口令派生与数据库。批量建号端点不存在——`/api/accounts/batch` 是对既有账号
施加动作（审核驳回等），不在每 IP 名单内：它受每账号键桶（同账号写操作的
`account-actions` 桶）限流，且契约对重认证（`current_password`）重复失败
单独声明 429。

### 6.3 指标端点（/metrics：同机 cron 抓取与阈值告警）

**端点与边界。** `GET /metrics` 输出 Prometheus 文本格式，属运维面、**不进契约**：
免会话（路由登记为公开路径），不出现在 OpenAPI 里。
**主控是部署面**：§5 的三个片段（Tunnel ingress、nginx、Caddy）都显式拒绝
`/metrics`（403），按模板部署时公网读不到指标；
**应用层网段白名单是纵深**：`GET /metrics` 只放行 `YIBAN_METRICS_ALLOWED_CIDRS`
内的来源（默认回环 + RFC1918 + 链路本地 + ULA），其余一律 404；来源判定走
可信代理解析（配了 `YIBAN_TRUSTED_PROXIES` 时取真实客户端 IP，否则只看直连
对端、忽略转发头）。经反代/隧道进来的请求对端是回环，应用层分不出来，
所以反代片段才是主控。**应用端口不得直接对外**：裸机只绑回环
（`127.0.0.1:47183`），容器只把宿主端口发布到回环，防火墙不放行应用端口。
未配置数据库时端点仍服务：只缺队列积压四表（没有库就没有水位可读），
计数与直方图照常。

**指标族（前缀 `yiban_`）。**

| 族 | 标签 | 口径 |
|---|---|---|
| `worker_settle_total` | `outcome` | 结算结论词计数，含退避重试等非终态档 |
| `worker_settle_duration_seconds` | `outcome` | 一次尝试（发现＋提交）耗时直方图，0.5s…128s |
| `worker_batch_duration_seconds` | `fill` | 每个非空批次记录一次，从 Step 入口至收尾，含错误路径，不含轮间等待。满批为 `full`，其余为 `partial`。桶边界 0.5–128 秒 |
| `egress_rate_rejections_total` | `egress` | 出口令牌桶拒绝次数（执行面与交互面同闸同源） |
| `notify_delivery_total` | `channel`,`result` | 投递账本结论：sent/failed/skipped |
| `notify_delivery_duration_seconds` | `channel` | 一次发送端口调用耗时；skipped 不产样本 |
| `queue_inflight` / `queue_due` / `queue_today_final` / `queue_retrying` | — | 队列积压水位，scrape 时现查一条只读 SQL，无缓存 |

当 `yiban_queue_due` 持续上升时，比较满批耗时与单次尝试耗时。单次均值平稳时，
少数慢任务或结算延迟仍可能拖慢整批。以下查询按批次数加权，返回过去 15 分钟
的满批平均耗时（秒）。没有满批时不返回数值。

```promql
sum(increase(yiban_worker_batch_duration_seconds_sum{fill="full"}[15m]))
/
(sum(increase(yiban_worker_batch_duration_seconds_count{fill="full"}[15m])) > 0)
```

**投递并发口径。** 账本重试循环 30 秒一轮，单轮最多认领 50 行；轮内按
收件人分组并发，在途组上限 8、组内串行——同一收件人的多条通知在轮内
保持先后，不同收件人互不等待。单轮墙钟取决于收件人分布：均衡分布约 70s
（ceil(50/8)×10s），单收件人偏斜（50 行同一人）或全 webhook 轮最坏 500s
（50×10s，组内串行或额度串行）。webhook 行的整条通道当日额度判定与发送整段串行，
额度仍是精确上限；邮件行不受该锁影响。吞吐上界按均衡分布约 100 行/分钟
（每轮 50 行、每 30 秒一轮），万级积压靠多轮消化。

**同机 cron 抓取（不装 Prometheus server 也可用）。** 分钟级足够——队列族
每次抓取只跑一条只读计数 SQL，库面压力可忽略。检查脚本放 `/usr/local/bin/`
（root 0755），告警打 stdout 由 cron MAILTO 投递，或自行转发到已有的
webhook/邮件渠道：

```cron
*/5 * * * * root /usr/local/bin/yiban-metrics-check >> /var/log/yiban/metrics-check.log 2>&1
```

```sh
#!/bin/sh
# yiban-metrics-check —— 同机抓取＋阈值告警。
# ADDR 取本机的 YIBAN_HTTP_ADDR（容器形态为 http://127.0.0.1:8080）。
ADDR="${YIBAN_HTTP_ADDR:-127.0.0.1:47183}"
M=$(curl -fsS --max-time 10 "http://$ADDR/metrics") || { echo "ALERT metrics scrape failed"; exit 1; }
sum() { printf '%s\n' "$M" | awk -v pat="$1" '$0 ~ pat {s+=$NF} END{printf "%d", s+0}'; }
# 阈值是示例值，按自己规模调；计数器是进程累计值，长期部署请改窗口差分
# 或换真 Prometheus 抓取。
due=$(sum '^yiban_queue_due ')
retrying=$(sum '^yiban_queue_retrying ')
fails=$(sum '^yiban_notify_delivery_total\{.*result="failed"')
sent=$(sum '^yiban_notify_delivery_total\{.*result="sent"')
rejects=$(sum '^yiban_egress_rate_rejections_total')
[ "$due" -gt 20 ] && echo "ALERT queue_due=$due（执行面积压）"
[ "$retrying" -gt 50 ] && echo "ALERT queue_retrying=$retrying（大面积退避重试）"
[ "$fails" -ge 10 ] && [ "$fails" -gt "$sent" ] && echo "ALERT notify failed=$fails sent=$sent（失败率过半）"
[ "$rejects" -gt 1000 ] && echo "ALERT egress_rejections=$rejects（考虑调大 YIBAN_EGRESS_RATE）"
exit 0
```

队列水位是 gauge（即时值），直接比阈值即可；计数器族（settle/delivery/
rejections）是累计值，cron 里做窗口差分才精确——简单场景可以先只对
「持续增长」的 `queue_due`/`queue_retrying` 告警，其余留给人工看板。

### 6.4 多出口（手工配置，默认单出口）

本栈的「多出口」是**逻辑分桶**：`egresses` 每行一个逻辑出口，账号首次执行时
粘性绑定到其中一行（`account_egress`），此后不迁移；限速器按出口 ID 各建一个
GCRA 桶，`YIBAN_EGRESS_RATE` 是**每个出口**的速率。默认部署为零行或一行，
行为与单出口完全相同。

**边界（启用前必读）。**

- 本仓库的 Go 栈**不实现代理/网络出口接线**：`egresses.identity` 只是标签
  （`core/egress.Identity` 定义了归一规则 `scheme://host[:port]`、去掉 userinfo，
  但当前没有生产调用点），签到请求仍从进程所在主机的同一条网络路径发出。
  插多行只做限速/健康的分桶，**不会**产生多个出口 IP。
- 要让多出口有物理意义，必须由部署侧另行接线真实出口（后续 adapter 或人工
  方案）。**未接线时不要插入多行**：容量会随绑定完成逐步放大，而真实出口仍是
  一条。
- 合规前置：启用前必须完成人工合规评估（平台条款、风控、法务）。本功能是静态
  人工配置：无轮换、无自适应线程/速率，不属裁决 2026-11-07 §6.4 的对抗侧形态。
  账号粘性绑定是故障隔离边界，不是「故障即换 IP」。

**录入出口（无 CRUD API）。** 本版没有出口管理端点，直接 SQL：

```sh
psql "$YIBAN_DATABASE_URL" -c \
  "INSERT INTO egresses (identity) VALUES ('eg-a'), ('eg-b');"
psql "$YIBAN_DATABASE_URL" -c \
  "SELECT id, identity, enabled FROM egresses ORDER BY id;"
```

- `identity` 唯一；同一出口的多种写法先归一，避免同一出口占两行。
- 新账号在首次执行时按账号 ID 确定性取模落到**启用且健康**的行；已有绑定不迁移。
- 停用：`UPDATE egresses SET enabled=false WHERE identity='eg-a';`
  只影响新分配；已绑定账号仍走该行（粘性优先）。要彻底停用该出口，需另行决定
  是否解绑（解绑即迁移，属风控信号，必须人工评估）。

**容量口径。**

- 计划期容量/缺口/建议：`window × min(workers/avg, rate × N) × util`；
  `N` = **已绑定且启用**的 `egresses` 行数（`account_egress` 里至少一条绑定）。
  每次预览/建计划现读，增删行或绑定无需重启。
- 新行插行后**不立即计容**：粘性绑定下它还不承载任何账号。要让它贡献容量，
  必须先有账号被分配到该行（首次执行自动绑定）。这是保守方向：防止计划提前
  放大、存量账号仍挤在原行，窗口尾静默 `window_closed`。
- 执行面限速：每行一个桶，各自 `YIBAN_EGRESS_RATE`。
- 停用行不计数；已绑定停用行的账号仍在该桶内执行，此边界下容量偏保守。
  零行或零绑定按 1 计（与单出口一致；零行时执行面本就无出口可分配）。
- 残余乐观偏差（已知口径边界）：轻绑定出口（如仅 2 个账号）仍按整条 `rate`
  计。挂起态接受；精确口径 `Σ min(rate×窗口, 绑定数)` 留待真实启用日再定。
- 启动日志的容量报告在连库前打印，仍按单出口速率，仅作静态参考。
- 容量不足时：重建/已有 pending 行超出部分落 `skipped(capacity_released)`；
  首建时超容账号**不落行**（pending 只铺容量内部分），绑定形成后的下一次构建
  自动补插（三态 e2e 第 1 态：`released=0`、`pending=120`）。
  计划几何（每 5 分钟片槽数）随 `N` 同步放大，避免窗口尾堆叠。
- `/metrics`：`yiban_egress_rate_rejections_total{egress="<行 ID>"}` 按行分标签。

**绑定分布核查。**

```sql
SELECT e.id, e.identity, e.enabled, count(ae.account_id) AS bound
FROM egresses e
LEFT JOIN account_egress ae ON ae.egress_id = e.id
GROUP BY e.id, e.identity, e.enabled
ORDER BY bound DESC, e.id;
```

`bound = 0` 的启用行不贡献容量；`bound` 很小的行仍按整条 rate 计（见上）。

**启用后核查。**

- `yiban-cli doctor` 的 `db.egress` 项：表非空。
- 预览一次计划，按完整公式核对：
  `capacity = window_s × min(workers/avg_s, N×rate) × util`。
  例：默认 4 通道、3s、rate=1.0、util=0.8、N=2 →
  `4680 × min(1.333, 2) × 0.8 = 4,992`；`shortfall` 应为 0。
- 观察 `egress_rate_rejections_total` 与签到结论；拒绝持续偏高时先降
  `YIBAN_EGRESS_RATE`，不要靠继续加行。

### 6.5 公开声明面（官方域名 / 举报 / 免费声明）

三键都在运行配置里（裸机 `/etc/yiban/server.env`，容器 `compose.env`），
改后重启生效——声明是启动期定型的，不做运行期热改。

- `YIBAN_OFFICIAL_DOMAINS`：官方站点域名表，逗号分隔，可空。
  用途有两个：`GET /site-meta` 原样回显；重置/通知邮件页脚追加
  「官方站点：…」行。**留空合法**：端点回空列表、页脚省略该行，
  启动日志留一条 WARN——但空表意味着用户没有任何可信渠道核对域名，
  正式部署应填写实际对外的域名。展示值：不做 DNS 校验，也不参与鉴权。
- `YIBAN_REPORT_CONTACT`：举报联系方式文本，可空。`GET /site-meta`
  原样回显；只放对外联系渠道（邮箱、表单地址等），不放凭据。
- `YIBAN_SERVICE_FREE`：免费声明开关，缺省 `true`，只决定
  `/site-meta` 的 `free` 字段。邮件页脚与 `notice` 的防诈文案
  （永久免费、收费即诈骗、不会索要密码）是**固定文本**，不随本值改写：
  关掉它不等于允许收费，只是否掉对外承诺字段。

`GET /site-meta` 是**无需登录的公开路由**（同 `/terms`、`/robots.txt`，
不进 OpenAPI 契约）。为什么必须公开：读者正是没登录的人——钓鱼短信
到达时受害者手里没有会话，「哪个域名是官方的、收费均为诈骗、去哪举报」
必须在站外可查。响应形状 `{official_domains: [], free: true,
report_contact: "", notice: "…"}`；`official_domains` 空时回 `[]` 不回
`null`，页面与脚本无需为缺配置写分支。

### 6.6 注册管控：一次性域名拦截与邮箱域限流

公开注册默认拦截一次性/临时邮箱域名，并对同一邮箱域名的成功注册做窗口限流。
两件事都在**建号之前**发生：被拦或被限的请求不付口令哈希成本，也不产生会话。

1. **一次性域名黑名单**：内置表 = 内嵌的上游清单快照（约 8367 条，源为
   github.com/disposable-email-domains/disposable-email-domains，CC0，
   经 `server/scripts/gen_email_blocklist.sh` 从旧线提交 4baef5fd 的底本
   剔除误收项生成）∪ 精选知名服务核心表（67 条），编译期进二进制，
   运行期不读磁盘，按祖先域匹配。命中回 400，文案只说该域名不可用、
   请改用常用邮箱——**不回显命中了哪张表**，不给探测面。
   策略字符门要求域名纯 ASCII（字母数字点连字符）：全角字母、表意句点
   等同形异码域回同样的 400 域文案，不给绕表机会。形状关（`ValidEmail`）
   不收本条是有意为之——它同时是登录与旧数据导入口径，收紧会锁死旧线
   合法用户；IDN 域等发信侧支持 punycode 后再议。
   **表只能随版本升级更新**：EXTRA 只追加、无解封项；若确有正当域被
   上游清单误收，应急是短期转 `YIBAN_EMAIL_DOMAIN_ALLOWLIST` 白名单制，
   同时把误收项报到上游清单与本仓。
2. **追加与白名单**：`YIBAN_EMAIL_DOMAIN_BLOCKLIST_EXTRA` 逗号分隔追加域名，
   与内置表合并不替换。`YIBAN_EMAIL_DOMAIN_ALLOWLIST` 非空即转白名单制：
   只有精确命中的域名可注册（子域不算），黑名单不再参与——适合
   「仅校内邮箱可注册」这类部署。两份表都留空 = 仅内置黑名单生效。
3. **邮箱域限流**：同一域名在 `YIBAN_EMAIL_DOMAIN_REGISTER_WINDOW_SEC`
   窗口内最多成功注册 `YIBAN_EMAIL_DOMAIN_REGISTER_LIMIT` 个账号，
   到顶该域回 429 带 `Retry-After`；失败注册自动释放占坑，窗口滑过自动重置。
   计数是单进程内存态：多副本各自封顶，重启清零——它是灌号保险丝，
   不是配额账本。上限设 0 关闭本维度。
4. **Phase 2（邮箱验证码）另行启用**：本期不发验证邮件。要上邮箱验证码，
   须自备**自有域名 SMTP**（对齐 §6.2 的密钥纪律：凭据只进运行配置），
   届时一次性域名天然失去收信意义，白名单可收紧到校内域。
5. 观察：域限流命中记一条 `auth.register_domain.throttled` Info 日志，
   邮箱字段只出掩码标签，不出原址。

## 7. 排障

| 现象 | 先查 |
|---|---|
| 首页 404，`/healthz` 正常 | `YIBAN_UI_DIR` 是否设置；目录里有没有 `index.html`；进程启动日志有没有 `router: YIBAN_UI_DIR` 报错 |
| 登录回 403 | 代理是否传 `X-Forwarded-Proto`；`YIBAN_TRUSTED_PROXIES` 是否包含代理地址 |
| 登录成功但立刻掉线 | 是否用 HTTP 访问；`production` 的 cookie 带 `Secure` |
| 注册页没有验证控件 | 是否两把密钥成对配置；`GET /api/auth/registration` 的 `turnstile_site_key` 是否为空（空＝按设计整块不渲染） |
| 注册回 `human verification failed` | 令牌是否 300 秒内、未重复使用；secret 与站点是否配对；`log` 档可先在日志看 outcome/codes |
| 注册回 `email domain is not accepted; please use a common email provider` | 该域是一次性服务、名单外域（白名单制优先）或含全角/表意句点等非法域字符——同一文案不区分原因。确有正当域被拦时看 §6.3——黑名单只能追加（EXTRA），内置表随版本升级更新，白名单清空即回黑名单制 |
| 进程启动即报 `email domain policy` | `YIBAN_EMAIL_DOMAIN_ALLOWLIST` 非空但解析不出有效域名（fail-closed，防「配了白名单没生效」）；改配置或清空该项 |
| 注册回 `too many registrations from this email domain` | 该邮箱域窗口内成功注册已到顶（默认 20/10 分钟）；按 `Retry-After` 稍后重试，或按 §6.3 调高/关闭上限 |
| 注册回 `too many requests` | 同一来源 IP 的公开注册每 IP 桶到顶（默认 5 次/10 分钟）；按 `Retry-After` 稍后重试；确认 `YIBAN_TRUSTED_PROXIES` 配对了反代地址，避免所有用户被算成同一对端 |
| 进程起不来 | `YIBAN_UI_DIR` 指向的目录缺 `index.html` 时服务端**拒绝启动**。这是有意行为 |
| 启动即退出，日志 `assembly.startup_lock_held` | 同库已有实例持启动锁。先确认是否真有一份在跑（`systemctl status yiban` 或 `docker ps`）；确认无实例后查持锁会话：`psql "$YIBAN_DATABASE_URL" -c "SELECT pid, application_name, state FROM pg_locks JOIN pg_stat_activity USING (pid) WHERE locktype = 'advisory' AND classid = 0 AND objid = 71010005 AND objsubid = 1"`；不要 terminate 正在服务的实例 |
| 日志 `assembly.startup_lock_lost` 后进程退出 | 持锁连接断了（数据库重启、网络分区、被 terminate）。fail-stop 是防双实例的设计：直接重启服务；未结算任务在租约到期后由下次启动回收 |
| 进程起不来，日志点名 `YIBAN_EDGE_MODE` | 监听非回环但形态是 `auto`：改回 `127.0.0.1`，或显式声明 `proxy-tls`/`tunnel`/`vpn`（见 §5.1） |
| 上传/读取照片失败（裸机） | `server.env` 的 `YIBAN_PHOTO_DIR` 是否等于单元里 `ReadWritePaths` 的路径；改目录后重跑 `install.sh` 再 `systemctl restart` |

### 7.1 00032/00033 索引失败处理

`00032` 与 `00033` 都用 `CREATE INDEX CONCURRENTLY` 建索引；`00032` 给
`sign_tasks` 建两个按日索引，`00033` 给全局账号列表建
`idx_accounts_created_live`。
并发建索引不在事务里：连接中断或进程被杀会留下 `INVALID` 索引——
索引定义还在，查询不选它。

时机要分清：`00032` 是 NO TRANSACTION 分支，CIC 当场失败时 goose 不会
写入版本行，重跑会再次执行 `00032`；危险在重跑时 `IF NOT EXISTS` 看到
同名 INVALID 直接跳过，随后版本落库为 32。版本一旦记录，`Migrate` 只会
看到 32，不再执行本迁移，重跑也修不好这个索引。

迁移窗口（大表尤其）不要同时跑 `pg_dump`、长事务或另一份备份：旧快照
会让 CIC 的等待阶段卡住。`update.sh` 的备份在停服前做完，迁移阶段不要
再手工备份。

**第一步：逐条查有效性**（连部署库执行）

```sql
SELECT c.relname, i.indisvalid
  FROM pg_index i
  JOIN pg_class c ON c.oid = i.indexrelid
 WHERE c.relname IN ('idx_sign_tasks_day_run_at_id', 'idx_sign_tasks_day_state',
                     'idx_accounts_created_live');
```

只处理 `indisvalid = false` 的那一条。**禁止无条件同时 DROP 两条**：
健康索引被误删后不会自动补，只能按恢复 A 重建。

**恢复 A（推荐，手工重建）**

只删 INVALID 那条，按 `00032` 原样重建对应索引，再 `ANALYZE sign_tasks;`：

```sql
-- 以 idx_sign_tasks_day_state 为例；若是 run_at 那条，换成
-- ON sign_tasks (day, run_at DESC, id DESC)
DROP INDEX CONCURRENTLY IF EXISTS idx_sign_tasks_day_state;
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_sign_tasks_day_state
    ON sign_tasks (day, state);
ANALYZE sign_tasks;
```

**恢复 B（让 00032 重跑）**

先只删 INVALID 那条，再把版本行退回到 31，然后跑 CLI 迁移（5 分钟预算）。
下面的 SQL 以 `idx_sign_tasks_day_state` 为示意，按实际 INVALID 的那条替换
索引名：

```sql
DROP INDEX CONCURRENTLY IF EXISTS idx_sign_tasks_day_state;
DELETE FROM goose_db_version WHERE version_id = 32;
```

```bash
set -a; . /etc/yiban/server.env; set +a
yiban-cli migrate
```

`00032` 会重跑：`ALTER TABLE` 幂等，两索引 `IF NOT EXISTS` 只补缺的那条，
`ANALYZE` 与两个 autovacuum 设置也会重新执行。若 CIC 又失败，重复本节。
恢复 A 有 e2e 覆盖（模拟 INVALID 后手工重建）；恢复 B 仅文档核对，未做自动化。

`00033` 的恢复同理：只删 INVALID 的 `idx_accounts_created_live`，按原定义重建并
`ANALYZE accounts;`；版本行若要退回，是 `DELETE FROM goose_db_version WHERE version_id = 33;`。

```sql
DROP INDEX CONCURRENTLY IF EXISTS idx_accounts_created_live;
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_accounts_created_live
    ON accounts (created_at DESC, id DESC) WHERE deleted_at IS NULL;
ANALYZE accounts;
```

**升级大表时**

优先在停服窗口跑 `yiban-cli migrate`（5 分钟预算）或 `update.sh`，不要靠
重启服务触发启动迁移：启动预算 10 分钟，被 systemd 取消的 CIC 仍可能留
INVALID，失败日志会指向本节。

- `ALTER TABLE sign_tasks SET (...)` 已成功时无需回滚：两个值只影响统计刷新
  频率，不损坏数据，保留即可。
- 若整体回滚该迁移：先删两条索引（无论健康与否），再
  `ALTER TABLE sign_tasks RESET (autovacuum_analyze_scale_factor, autovacuum_analyze_threshold);`。
- 清理 INVALID 索引必须用 `DROP INDEX CONCURRENTLY`：普通 DROP 会长时间持写锁。
- 迁移里两条 CIC 处在 `lock_timeout=0` 窗口：旧快照长期存在时 CIC 会
  等待锁而不是失败，等待结束即完成。手工重建若直接在 psql 里跑，默认也是
  `lock_timeout=0`，同样等待；会话若设了更短的超时，失败后按本节重试。

## 8. 部署判据

可发布＝全新干净环境按本文从零装成，一次完成。
自动检查：

```bash
bash scripts/e2e/deploy-container-e2e.sh   # 容器路径，CI 自动轨
bash scripts/e2e/deploy-baremetal-e2e.sh   # 裸机路径，发布前手跑
```
