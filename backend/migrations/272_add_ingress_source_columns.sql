-- 为 usage_logs 与 ops_error_logs 增加入站来源列（ingress_host / ingress_node），
-- 记录边缘反代或源站网关注入的业务入口域名与承接节点标识。
-- 与本仓库现有可选字符串列保持一致：允许 NULL、不带默认值（PG 11+ 元数据级瞬时加列，
-- 不触发大表重写），且不在热表上创建阻塞索引（主分析与筛选在下游分析库完成）。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '10min';

ALTER TABLE usage_logs
    ADD COLUMN IF NOT EXISTS ingress_host VARCHAR(128),
    ADD COLUMN IF NOT EXISTS ingress_node VARCHAR(128);

ALTER TABLE ops_error_logs
    ADD COLUMN IF NOT EXISTS ingress_host VARCHAR(128),
    ADD COLUMN IF NOT EXISTS ingress_node VARCHAR(128);
