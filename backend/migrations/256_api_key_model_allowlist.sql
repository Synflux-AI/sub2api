-- 256: api_keys 增加 Key 级模型白名单。
--
-- 语义与分组级 groups.model_allowlist 一致（enabled + models），但作用域是单把 Key：
-- 网关准入在分组准入之后、模型映射与调度之前逐层校验，模型列表接口按两层白名单取交集。
-- 默认 '{}' 表示不限制，与既有 Key 行为完全一致。
ALTER TABLE api_keys ADD COLUMN IF NOT EXISTS model_allowlist JSONB NOT NULL DEFAULT '{}'::jsonb;

COMMENT ON COLUMN api_keys.model_allowlist IS
    'API key model allowlist: constrains models callable with this key (intersects with group allowlist)';
