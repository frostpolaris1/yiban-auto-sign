# 设计契约 · Design Contract（单源，长期开发便利的核心）

> 共享流程与风险分级见 [工程指南](../CONTRIBUTING.md)。这里记录现有界面约束和验证方法。

## 1. 颜色来源与校验

- 管理端与门户用 `src/styles/tokens.css`。36 × 2 个令牌与 vendor 对齐，`src/styles/adminator.css` 与原件逐字节一致。
- 登录后的用户端用 `src/styles/user-next/tokens.css`。仅在独立的 `:root[data-theme="light"]` 和 `:root[data-theme="dark"]` 块声明 `--un-*`，两套名称必须一致。原型同步前核对两个主题。
- 除这三份文件外，禁止在受检源码内写颜色字面量，注释也会扫描。需要语义变体时优先复用现有令牌或用 `color-mix()` 派生，检查两套主题与焦点状态。
- 用户端七页从 `src/user-next/` 进入。页面骨架、反馈与布局见 [设计系统第 5 节](DESIGN-SYSTEM.md)。颜色门实现见 `scripts/token-gate.mjs`。

## 2. 框架与组件（大框架不动）

- 管理端框架＝Adminator：PageHeader / Card / data-table / data-foot / d-sidebar。只改细节，不换框架。
- 共用件优先复用 `components/ui/*`（AsyncState/BusyButton/FilterField/DataTable/Drawer/Tabs/ConfirmModal/…）。
- 新交互件先查共用件与素材库（只借结构，不整件引入）；确需新件放 `components/ui` 或隔离 `next/` 层。
- 功能目录不得互相 import（structure 门）；跨域复用走 pages 装配或 components/ui。
- 触达≥44px（只加命中区不改视觉尺寸）；双载体状态（点＋文字）；mono tabular 数字；reduced-motion 兜底。

## 3. 依赖纪律

- 默认**零新依赖**。引入前说明复用现有方案的困难、维护成本和许可证，征得维护者同意。
- Tailwind/shadcn 仅允许在全新隔离面（next/ 层），不得 retrofit 现有 vendor 页（preflight 冲突＋基线 churn）。

## 4. 验收

- 本地先验证受影响的页面和交互，包括窄屏、键盘和失败反馈。公共组件或整批交付用 `npm run accept`，具体条件见 [前端说明](README.md)。
- 视觉变化检查受影响主题和平台，确认差异符合设计后才更新对应截图。未跑的平台明确标记。无障碍探针不能代替键盘操作。
- 业务行为变化保留正常和失败场景。仅依赖模拟数据的用例不证明真实保存成功。

## 5. 多人或多模型协作

- 共享基准版本、文件范围和验收条件。按仓库风险分级决定复核，不固定模型或轮次。
- 设计规则、测试判据和依赖改动单独说明原因。未经授权不推送。

## 6. 基线与债务

- 基线是动画落定口径；重拍用固定钟＋reduced-motion；先 build 再拍（防端口复用伪基线）。
- 债务（红门/缺口）登记交接＋另批清；功能批不背继承债。

## 7. 浏览器基线（2026-11-17 起）

- 用户端样式使用现代 CSS：`color-mix()`（Chrome 111+ / Safari 16.2+）、`:has()`（Chrome 105+ / Safari 15.4+）、`backdrop-filter`、`scroll-snap`、`mask-image`。
- 最低支持：Chrome/Edge 111+、Safari 16.2+、Firefox 113+；不为旧引擎写降级。
- 新增此类特性时在本节登记特性与最低版本；不得引入需要 polyfill 的语法。