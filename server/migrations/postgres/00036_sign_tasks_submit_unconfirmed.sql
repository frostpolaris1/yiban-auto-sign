-- 00036_sign_tasks_submit_unconfirmed: sign_tasks 记录未确认提交时刻。
--
-- 病根：提交请求发出前没有任何持久化，结果未确认只能停留在内存并依赖
-- 事后一次带 claim_seq 栅栏的结算写入。进程崩溃、结算失败或租约过期回收
-- 都会让标记消失，下一次认领照常重新提交。
--
-- 做法：sign_tasks 增加可空列 submit_unconfirmed_at timestamptz。
-- 提交类请求发出前先以 claim_seq 栅栏写入当前时刻；提供方确认成功或给出
-- 明确"未受理/已签到"结论后清除；其余结算（含回收、重置、手动重开）保留。
-- 多目标任务只记一个时刻：语义是"至少一次提交结果未知"。
-- 存量行保持 NULL，行为与引入前一致（没有未确认提交）。
--
-- Governance: migrations are forward-only, but this change is a plain
-- column drop, so a Down section keeps Up -> Down -> Up exercisable
-- like 00028/00035. Down 丢未确认时刻：生产回滚仍按备份恢复，
-- 测试环境的 Down 只用于验证前滚可重复。

-- +goose Up
ALTER TABLE sign_tasks ADD COLUMN submit_unconfirmed_at timestamptz;

-- +goose Down
ALTER TABLE sign_tasks DROP COLUMN submit_unconfirmed_at;
