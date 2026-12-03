-- 00035_terms_versions: users 的协议版本列（Phase 1，只落库）。
--
-- 病根：注册同意只写进 auth.register 审计的 detail
-- （app/auth/register.go），users 行没有任何协议版本载体。
-- Phase 2 要按用户判断「接受的版本是否落后当前常量」，
-- 只查审计既贵又无法建索引；master/admin 建号不经协议门，
-- 同样需要一个明确的「未接受」形状。
--
-- 做法：users 加三列。
--   terms_version / privacy_version：smallint NOT NULL DEFAULT 0，
--     0 是唯一的「未接受」表示。公开注册写当前常量（见 register.go
--     的 TermsVersion/PrivacyVersion）；master/admin 建号与旧线导入
--     保持 0/0/NULL。
--   terms_accepted_at：可空 timestamptz，只在注册同意的事务里写入；
--     未接受的行为 NULL，与版本列的 0 同一语义。
-- 不加 CHECK：0/当前常量由用例层与常量把关，
-- 同一不变式只留一道守卫（见 00021、00023 的取舍）。
--
-- Phase 2（单独批次，需要契约改动）：登录检测版本落后即要求重接受，
-- 并暴露版本供界面提示。本批不加契约字段——管理端用户列表响应
-- 不因此变化；版本查询走审计 detail 与本表。
--
-- Governance: migrations are forward-only, but this change is a plain
-- column drop, so a Down section keeps Up -> Down -> Up exercisable
-- like 00028. Down 丢协议数据：生产回滚仍按备份恢复，
-- 测试环境的 Down 只用于验证前滚可重复。

-- +goose Up
ALTER TABLE users
    ADD COLUMN terms_version smallint NOT NULL DEFAULT 0,
    ADD COLUMN privacy_version smallint NOT NULL DEFAULT 0,
    ADD COLUMN terms_accepted_at timestamptz;

-- +goose Down
ALTER TABLE users
    DROP COLUMN terms_version,
    DROP COLUMN privacy_version,
    DROP COLUMN terms_accepted_at;
