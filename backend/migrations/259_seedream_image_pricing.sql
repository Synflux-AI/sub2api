-- 259_seedream_image_pricing.sql
-- Seedream 生图按张计价（Issue #410）。
-- channel_model_pricing.image_pricing：「图片」模式下的像素档位表、拆层档位表、参考图单价与免费张数；
-- 为空表示未配置，图片计费沿用按尺寸档 × 张数的旧口径。
-- usage_logs.image_reference_count / image_mode：生图请求的参考图张数与拆层标记，历史数据为空。

ALTER TABLE channel_model_pricing
    ADD COLUMN IF NOT EXISTS image_pricing JSONB NULL;

COMMENT ON COLUMN channel_model_pricing.image_pricing IS
    'Optional per-image pixel tiers, layer pixel tiers and reference-image price (USD per image)';

ALTER TABLE usage_logs
    ADD COLUMN IF NOT EXISTS image_reference_count INTEGER NULL;

ALTER TABLE usage_logs
    ADD COLUMN IF NOT EXISTS image_mode VARCHAR(16) NULL;
