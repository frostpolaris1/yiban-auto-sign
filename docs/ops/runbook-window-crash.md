# 窗口内崩溃恢复 Runbook

适用：业务日签到窗口（默认 06:30–07:50，学校可覆盖）内进程崩溃、重启或长时间停摆后的**机械恢复**路径与应急动作。本文只描述代码已实现的语义；演练记录见附录。

## 1. 恢复语义（代码事实）

| 层 | 行为 | 出处 |
|---|---|---|
| 启动回收 | 进程启动调 `Recover → ResetRunning`：把**无租约或租约已过期**的 `running` 行放回队列（`pending`） | `server/internal/app/worker/worker.go:130`、`server/internal/app/worker/repo.go:75` |
| 运行期回收 | 每 tick 先 `ReclaimExpired`：租约过期行回收，每 tick 上限 100 行；失败记 ERROR 并整轮不认领（fail-closed） | `server/internal/app/worker/worker.go:174`、`reclaimBatch=100` |
| 租约时长 | 每次认领写 `lease_expires_at = now + 2m`；过期判据是绝对时刻，暂停恢复后照常回收 | `server/internal/adapters/pg/schedule.go:43-58` |
| 已提交行 | 提交请求发出前已写 `sign_tasks.submit_unconfirmed_at`；「提交已发出、结算未落」的崩溃行停在 `running`，回收后标记保留。下一次认领先发现对账：已签成功并清除，未签按冷却（`YIBAN_TASK_SUBMIT_RECONCILE_COOLDOWN_SEC`，缺省 60s）只重发一次 | `server/internal/app/worker/worker.go` execute、`server/README.md` 环境变量与结果词说明 |
| 终态保护 | 业务日终态（`success/failed/skipped`）不被回收器复活 | `server/internal/adapters/pg/schedule.go` ReclaimExpired |
| 手动重开 | 管理端手动签到对 `failed/skipped/等待型`行立即 `Rearm`（审计 `task.rearm`）；带未确认标记的行保留标记，重新认领后先走对账而不是直接提交；窗口已关则 `ErrWindowClosed` 拒绝 | `server/internal/app/worker/worker.go` Request、`internal/adapters/pg/schedule.go` Rearm |
| 进程守护 | systemd `yiban.service`，`Restart=on-failure`、`RestartSec=5`；崩溃约 5 秒自动拉起 | `deploy/baremetal/install.sh:377-379` |

**关键日志**（journalctl -u yiban.service）：
- `worker: reclaimed expired task leases`（Warn，key=count）——回收发生，正常可见。
- `worker: reclaim expired leases failed`（Error）——DB 故障；回收不可达，**必须人工介入**（查数据库连通性）。
- `worker: submit reconciliation`（Info）：`event=worker.submit_reconcile.enter`（进入对账）、`worker.submit_reconcile.resend`（冷却后重发）、`worker.submit_reconcile.cleared`（确认后清除）。
- 终态带未确认标记时 `sign_tasks.result=submit_unconfirmed`：说明至少有一次提交结果未知且标记仍保留，核对平台后再决定是否手动重签。

**关键指标**（`/metrics`，仅本机回环）：
- `yiban_queue_inflight` / `yiban_queue_due` / `yiban_queue_today_final` / `yiban_queue_retrying`——积压水位。
- `yiban_worker_settle_total{outcome=...}`、`yiban_egress_rate_rejections_total`、`yiban_notify_delivery_total`——结算、限速拒绝、通知。

## 2. 窗口内崩溃应急清单

1. 确认进程状态：`systemctl status yiban.service`。若不处于 `active (running)` 且未自动拉起，`systemctl restart yiban.service`。
2. 看回收日志：`journalctl -u yiban.service --since today | grep -E "reclaimed expired|reclaim expired"`。
3. 看积压：`curl -sf localhost:47183/metrics | grep '^yiban_queue_'`（端口以实际配置为准）。
4. 反复崩溃或回收失败：查 `yiban_queue_inflight` 是否高涨且回收 ERROR 连发——优先数据库连通性，其次磁盘。
5. 窗口仍开但个别账号未签：管理端手动签到即 `Rearm` 重开；`skipped` 终态账号需人工点一次。
6. 窗口已关：当日自动路径终止；手动签到被 `ErrWindowClosed` 拒绝——按学校补签政策处理（不要改窗口配置来追补）。
7. 恢复后核对：当日 `yiban_queue_inflight` 归零、`today_final` 覆盖在册账号、无 `running` 滞留（`SELECT count(*) FROM sign_tasks WHERE state='running'` 应为 0 或仅当前在飞）。

## 3. 判据（验收谓词）

- 正向：崩溃遗留的 `running` 行在重启后 ≤1 个租约（2 分钟）+ 1 tick 内回到 `pending` 并被重新处理。
- 负向：业务日终态行不得被回收器改回 `pending`（由 e2e `TestBuildCapacityRecoveryRevivesReleasedRows` 与 lease e2e 钉住）。
- 不变量：任何时刻 `sign_tasks` 同账号至多一条 `running`（库级唯一索引 `uq_sign_tasks_one_running`）。
