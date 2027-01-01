# ui — 易班自动签到前端

React 19 + Vite 8 + TypeScript 7。视觉语言复用 Adminator 4.4.0。

门户提供登录与注册双签、忘记密码、重置密码及 404。管理端包括总览、待办、签到台账、账号、用户、学校、审计日志、账号设置、系统设置和受限的设计系统。
普通用户从 `/app` 进入今天、记录、我的、签到账号、添加签到账号、签到时间、修改密码。具体路由见 [设计系统 §5.2](DESIGN-SYSTEM.md)。
时间偏好由 `user-next/pages/TimePrefPage.tsx` 维护，接口沿用 `/api/me/time-pref`。
账号设置页的改密卡接登录态 `POST /api/auth/change-password`，成功即清待改密标记。
用户管理页只归 master：`/users` 走 `GET /api/users` 的服务端游标分页；建号走 `POST /api/users`（`UserCreateModal`）。

## 命令

| 命令 | 作用 |
|---|---|
| `npm ci` | 按锁文件安装依赖。需要 Node `^22.18` 或 `>=24.11`（Babel 8 的下限）。同时安装 API 生成工具链 |
| `npm run dev` | 本地开发，端口 5173 |
| `npm run build` | 类型检查 + 生产构建到 `dist/` |
| `npm run lint` | TypeScript 类型检查＋ESLint（react-hooks＋4 条 a11y schema 规则） |
| `npm run generate:api` | 由契约重写 `src/lib/api/schema.d.ts` |
| `npm run check:api` | 契约漂移门。生成物与契约不一致即红 |
| `npm run gate:tokens` | 设计令牌门 |
| `npm run gate:structure` | 导入方向门 |
| `npm run gate:docs` | 入库文档门。禁止指向未入库目录 |
| `npm run gate:license` | 依赖许可证门。禁用许可证或清单漂移即红 |
| `npm run test:unit` | fetch、查询默认值、游标、账号页、学校页、时间片页、账号设置页、用户管理页、看板与认证纯逻辑单测，加上图标来源门（`icon-source`：lucide 唯一、TS 字符串载荷无内联 svg、CSS data URI 登记、品牌标记 JSX 全量哈希、导入白名单），运行器为 `node:test` |
| `npm run build:showcase` | 构建 `VITE_SHOWCASE=1` 的展示产物到 `dist-showcase/` |
| `npm run test:e2e` | 全量 Playwright，串行。先跑 `npm run build` |
| `npm run test:e2e:fast` | 收口快路：行为 4 并发 + 视觉 1 并发。先跑 `npm run build` |
| `npm run test:behavior` | 只跑行为用例，4 并发（`e2e/` 下除视觉外的全部 spec） |
| `npm run test:shots` | 只跑视觉用例，1 并发 |
| `npm run test:shots:update` | 重写视觉基线。先跑 `npm run build` |
| `npm run test:visual` | 旧名，等价于 `playwright test`（参数可透传） |
| `npm run test:visual:update` | 旧名，重写全部基线 |
| `npm run verify` | 类型检查 + 契约漂移 + 单测 + 各门自测 + 四门 + 构建 |

请从完整仓库检出，单独复制 ui 会缺少后端契约和业务词表。首次在 ui 目录运行 `npm ci` 和 `npx playwright install chromium`。只做本机界面检查不需要数据库。依赖与浏览器齐备后，日常选择一个入口即可。

- 改一页时先构建，成功后只跑对应 spec。Bash 示例为 `npm run build && CI=1 npx playwright test e2e/audit.spec.ts`。PowerShell 可先设置 `$env:CI = "1"`，在构建成功后执行 `npx playwright test e2e/audit.spec.ts`。先停掉 4173、4174 上自己启动的旧预览。Windows 与 WSL 共用端口时依次运行。
- 改公共组件、路由或需要验收整套前端时运行 `npm run accept`。它先执行 verify。失败则两个浏览器步骤均显示 BLOCKED。成功则分别运行行为和截图，即使一组失败也保留另一组结果。
- 综合验收不复用已有预览，不更新基线。跟踪文件分放在 `test-results/behavior` 和 `test-results/shots`。末行 JSON 给出实际平台、各步骤退出码与阻断数。任一步失败或阻断，整条命令返回非零。浏览器使用静态预览，无法代替真实保存和重新登录验证。

### 浏览器运行说明

- 视觉用例不再统一等 `networkidle` 与固定 200ms；每个用例先断言数据锚点再拍。
  菜单入场动画会改变整页合成层，菜单态用例自带 200ms 落定等待。
- 行为用例全局带 `reducedMotion: 'reduce'`：auto-animate 不启用，退场节点不进 DOM，
  同名行按钮不会在过渡窗口里重复。视觉用例显式改回 `no-preference`，基线口径不变。
- `test:behavior` 的覆盖由 `scripts/tests/test-plan.test.mjs` 守卫：
  递归发现 `e2e/` 下全部 spec，新增行为 spec 忘了登记即红；扫空也红。
- CI 由 GitHub Actions 的 `ui-e2e` 作业跑同一套件（`.github/workflows/ci.yml`）：
  `behavior`／`shots` 两分片并行，先 `npm run build` 再装浏览器。触发面＝`ui/`
  或 `server/contracts/` 有改动，取不到 base 默认跑。非 ui 改动时作业照常调度、
  早退并打印显性 `ui-e2e SKIP (scope=…)` 行（stdout 与 step summary 各一行），
  跳过不是静默的。接线由 `tests/test_ui_e2e_ci_wiring.py` 钉住。

## 目录

```
ui/src/
├── app/            启动、Provider、路由
├── pages/          门户和管理端路由页
├── user-next/      用户端外壳、七个页面、回执和用户端专用组件
├── features/       按域组织：auth / dashboard / design / accounts / schools / user / me / notify / photos / queue / search / logs / audit / settings / system
├── components/
│   ├── shell/      Sidebar / Topbar / Footer / AppShell / nav 配置
│   └── ui/         Button / Input / Card / Table / Modal / Drawer / Tabs / Switch / Badge / Menu / Icon / BrandMark / Toaster
├── lib/            api 按域拆分 / query / theme / format / cursor / roles / cx
└── styles/         tokens.css / adminator.css / app.css / user-app.css / user-next/
```

用户端维护从 [设计系统 §5.2](DESIGN-SYSTEM.md) 和 `src/app/main.tsx` 开始。当前入口加载 `user-app.css` 中的共享规则，旧视图专用的 `user-app-legacy.css` 只由回滚壳 `UserAppShell` 引入。

修改 `lab/product/product.css` 或增删用户端 `.d-` 组件时，在 `ui/` 运行 `python lab/gen-ledger-css.py`，提交生成物前用 `python lab/gen-ledger-css.py --check` 核对。该命令只读，不会刷新验收截图。

依赖方向单向：`pages → features → components/ui → lib`。

`components` 不导入 `features` 或 `pages`。`features` 不互相导入。`lib` 不导入上层。

`scripts/structure-gate.mjs` 解析每个文件的 import、export 与 `import()`，把 `@/` 与相对路径解析成 `ui/src` 下的真实文件，再按 `structure.rules.tsv` 判方向。它检查全部说明符，不只第一条。无法解析的库内路径即红。规则为空或扫描集为空时退出码 2。

路径别名 `@/` 指向 `ui/src`。配置见 `tsconfig.json` 与 `vite.config.ts`。

## 契约类型

`server/contracts/openapi.yaml` 是前端类型的唯一来源。`src/lib/api/schema.d.ts` 由 `openapi-typescript` 生成，已入库。手写桩只做别名，不重写字段。

- 生成：`npm run generate:api`。
- 漂移门：`npm run check:api`。它把契约重新生成到临时目录，与入库文件逐字节比较。
- 生成器装在 `scripts/api-codegen/`，固定 `openapi-typescript 7.13.0` 与 `typescript 5.9.3`。原因：UI 编译器是 TypeScript 7，生成器需要 TypeScript 5 的编译器 API。两套编译器互不影响。
- `npm ci` 的 `postinstall` 自动安装该工具链。缺少工具链时门报配置错误，退出码 2。

## 设计令牌

- `styles/tokens.css` 是管理端与门户的颜色来源。36 个浅色 token 加 36 个深色 token。取值与 Adminator `_tokens.scss` 一致。
- `styles/adminator.css` 是 `ui/vendor/adminator/adminator.css` 的逐字节副本。源文件 68,956 B，sha256 `c94aa111a7a769f273e03e8a90bb266811965b305ce340a451e4e7268d52acbe`。
- `styles/app.css` 只放项目覆盖层。颜色、圆角、阴影只允许引用 token。
- 用户端从 `styles/user-next/tokens.css` 读取 `--un-*` 令牌。
- 管理端组件复用 Adminator 类名。`app-*` 是项目扩展层：样式规则集中在 `styles/app.css`，少数类只作行为或测试钩子（如 `.app-account-row`），没有样式规则。

`scripts/token-gate.mjs` 包含以下检查。

1. 扫 `src/` 与 `index.html` 的颜色字面量。规则覆盖 `#hex`、`rgb()`、`hsl()`、`oklch()`、`lab()`、`lch()`、`color()`。仅豁免下列三份样式文件，每份另有校验。
2. `adminator.css` 必须与 vendor 源逐字节一致。
3. `styles/tokens.css` 的令牌名与值必须与 vendor 源完全一致，两套主题都比。
4. `styles/user-next/tokens.css` 只允许直接的 `:root[data-theme]` 主题块，令牌以 `--un-` 开头，明暗两套名称一致。

空扫描集、全豁免扫描集、空规则集都是配置错误，退出码 2。`--self-test` 对颜色规则、vendor 字节规则、token 对齐规则各跑正负样本。

```sh
node scripts/token-gate.mjs --self-test
node scripts/token-gate.mjs
```

## 主题

- 主题写在 `<html data-theme="light|dark">`。
- 唯一 localStorage 键是 `dash26-theme`。不存令牌。
- `index.html` 的内联脚本先于 CSS 执行。它写入 `data-theme`，避免闪烁。
- 切换按钮是 Topbar 的 `#themeToggle`。

## 微交互

- 成功反馈走 toast：右上角，落在顶栏下方。文案含操作结果与对象标识。
  `Toaster` 只映射常规与成功两组槽位（六键），成功配色对齐站内 `Alert.success`，
  颜色全部取自 `tokens.css`，不写颜色字面量。
- 错误反馈留在发起的模态或表单内，不改 toast。错误要可回看。
- 登录与登出靠整页跳转反馈，不发 toast。
- 看板 KPI、容量三格与预览三格的数字由 `@number-flow/react` 渲染，颜色继承外层。
  终值是可见文本：数据到位后可直接断言等于期望数字。
- 账号表、学校表与时间片窗口表的行增删与重排走 180ms 过渡，
  尊重系统「减少动态效果」偏好。行点击、菜单与焦点还原语义不变。

## 视觉回归

视觉场景以 `e2e/visual.spec.ts` 为准。用 `npx playwright test --list` 查看当前工作树的实际用例，数量不作为验收标准。

展示模式用例由 `npm run build:showcase` 构建的 `dist-showcase` 提供。
Playwright 的第二个 webServer 在 4174 端口预览它；`e2e/showcase.spec.ts` 用它钉零请求。

基线目录：`e2e/visual.spec.ts-snapshots/`。

基线按平台分套，Chromium 随项目锁定的 Playwright 安装。
WSL 读 `-chromium-linux.png`，Windows 读 `-chromium-win32.png`。
先对照预期图、实际图和差异图。仅当确认是有意变化时，按场景更新并复查受影响平台，不能用批量重拍消除失败。

## Adminator 源

- 仓库：<https://github.com/puikinsh/adminator-admin-dashboard>
- commit：`4c768545ad0c981c77669a7bf84de75b94d082e0`（2026-10-13）。
- 版本：4.4.0。
- 许可证：MIT，版权归 Aigars Silkalns。全文见 `THIRD_PARTY_NOTICES.md`。
- 其余依赖的清单见 `THIRD_PARTY_LICENSES.md`（由 `npm run gate:license -- --write` 生成）。

源文件与我们的组件对应关系：

| Adminator 源（commit 4c76854） | 提取内容 | 我们的落点 |
|---|---|---|
| `src/index.html` | `shell` 占位、`hero`、`kpi-grid`、`monthly-footer`、`.table` + `tag` | `AppShell`、`PageHeader`、`KpiGrid`、`DashboardView` 各卡（含 `CapacityCard`） |
| `src/signin.html` | `auth-shell`、`auth-aside`、`auth-card`、`auth-form`、`field-row` | `LoginPage`、`AuthAside`、`LoginForm`、`PublicAuthPage`、`ForgotPasswordPage`、`ResetPasswordPage` |
| `src/ui.html` | `alert`、`badge`、`tag`、`progress`、`spinner`、`tabs`、`modal-demo`、`popover-demo`、`avatar-group` | `FeedbackSection`、`IndicatorsSection`、`OverlaysSection`、`NavigationSection`、`Alert`、`Badge`、`Modal`、`Tabs`、`Hint` |
| `src/forms.html` | `form-grid`、`field`、`input`、`select`、`textarea`、`check`、`switch`、`form-actions` | `FormsSection`、`Input`、`SwitchControl` |
| `src/basic-table.html` | `.table`、`.cell-name`、`.cell-date`、`.tag` | 列表视图（Accounts/Users/Audit 等）的表格 |
| `src/datatable.html` | `data-toolbar`、`data-table`、`data-cell-user`、`data-cell-mono`、`data-cell-actions`、`pager` | `TableSection`、`DataTable` |
| `src/charts.html` | `chart-canvas-wrap`、`chart-meta-row`、`btn-group` | 未移植。类名已记录 |
| `src/calendar.html` | `cal-shell`、`cal-rail`、`mini-cal-grid`、`upc-list` | 未移植。类名已记录 |
| `src/assets/scripts/2026/Shell.js` | `NAV`、侧栏、顶栏、页脚 DOM、抽屉钩子 | `shell/nav.ts`、`Sidebar`、`Topbar`、`Footer`、`AppShell` |
| `src/assets/scripts/2026/init.js` | 主题切换、移动抽屉、下拉关闭 | `lib/theme.tsx`、`Topbar`、`AppShell` |
| `_tokens.scss` | 36 × 2 令牌 | `styles/tokens.css` |
| `_shell.scss` | shell、sidebar、topbar、footer、drawer | 壳组件消费 vendor 类 |
| `_components.scss` | hero、card、btn、table、tag、grid | `PageHeader`、`Card`、`Button`、仪表盘 |
| `_forms.scss` | field、input、check、switch | `Input`、`SwitchControl`、`app.css` 状态映射 |
| `_ui.scss` | alert、badge、progress、spinner、tabs、modal、popover、avatar、`demo-row`、`section-h` | `Alert`、`Badge`、`Tabs`、`Modal`、`Hint`、各画廊卡片 |
| `_data.scss` | data table、cell、pager | `DataTable`、`TableSection` |

## 边界与现状

- 用户管理页归 master：`GET /api/users` 服务端游标分页，筛选走 `role`／`status`／`q`；
  建号走 `POST /api/users`（`UserCreateModal`）。
- 账号列表展示有效备注名（未命名时为「账号+手机尾号」）与归属邮箱掩码
  （不再直接展示 UUID）。搜索：完整手机号/邮箱精确直达并高亮命中行；
  其余输入按备注名子串（「账号」可找到全部默认名）、可见邮箱掩码、
  手机号前 1–3 位或后 4 位发现。编辑模态回填备注名、只在变更时提交；
  只改备注名不会把被拒账号送回待审。
- 看板：user 读 `/api/me/sign-status`（30 秒轮询）与 `/api/me/diagnostics`；
  master/admin 读 `/api/schedule/windows`、`/api/capacity`、`/api/sign-stats`
  与 `/api/time-prefs/stats`。master/admin 看板画三张图：30 天签到趋势、
  状态分布、自选时间片拥挤度；颜色只取主题令牌，换肤重建实例，动画关闭。
- 表单库（S2，2026-10-29 天花板裁决）：账号与学校四张表单用
  `react-hook-form` 7＋`zod` 4＋`@hookform/resolvers` 5；校验判据集中在
  `features/<域>/schema.ts`，请求体构造仍在各域 `drafts.ts`。
  TanStack Table（S3）与 react-day-picker（S1）由后续批次接入，当前未接；
  图表用 Chart.js 4.5.1（与旧线 vendor 同版本）。
  实时流用原生 `EventSource`（运行页）。
- 忘记密码与重置密码两页已接公开的令牌流。服务端按 `YIBAN_RESET_MAIL_ENABLE`
  投递重置邮件；关闭时只生成令牌并留显性日志。
  登录态改密已接 `POST /api/auth/change-password`：409 是新旧相同。
  401 有两种来源：当前口令错、会话失效。界面收到 401 后探一次 `GET /api/auth/me`：
  me 200 显示「当前密码不正确」；me 401 走会话过期处置并落登录页。
  成功撤销本人其余会话并清 `must_change_password`；本页不显示上次改密时间，
  因为 `GET /api/auth/me` 不返回该字段。
- 不引 Tailwind、shadcn、Element Plus、Bootstrap、Recharts。图标统一取 `lucide-react`，
  由 `src/components/ui/Icon.tsx` 收口；`scripts/tests/icon-source.test.mjs` 钉住来源面。
