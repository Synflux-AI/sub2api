-- 258_image_quality_matrix.sql
-- 分组图片单价改为「尺寸档位 × 质量」矩阵（Issue #382）。
-- groups.image_quality_prices 形如 {"1K":{"auto":0.04,"low":0.04,...}}，缺少的格子表示未配置（回落到渠道/默认价）。
-- 存量分组按原 image_price_1k/2k/4k 把对应尺寸的 6 个质量格子全部填为原单价；原单价为空的尺寸不写入。
-- image_price_1k/2k/4k 保留以便回滚，应用不再读写。
-- usage_logs.image_quality 记录生图请求的质量档位，历史数据为空。

ALTER TABLE groups
    ADD COLUMN IF NOT EXISTS image_quality_prices JSONB;

COMMENT ON COLUMN groups.image_quality_prices IS '图片单价矩阵：尺寸档位(1K/2K/4K) -> 质量(auto/low/medium/high/xhigh/max) -> USD/张；取代 image_price_1k/2k/4k';

UPDATE groups
SET image_quality_prices = prices.matrix
FROM (
    SELECT
        g.id,
        jsonb_strip_nulls(jsonb_build_object(
            '1K', CASE WHEN g.image_price_1k IS NULL THEN NULL ELSE jsonb_build_object(
                'auto', g.image_price_1k, 'low', g.image_price_1k, 'medium', g.image_price_1k,
                'high', g.image_price_1k, 'xhigh', g.image_price_1k, 'max', g.image_price_1k) END,
            '2K', CASE WHEN g.image_price_2k IS NULL THEN NULL ELSE jsonb_build_object(
                'auto', g.image_price_2k, 'low', g.image_price_2k, 'medium', g.image_price_2k,
                'high', g.image_price_2k, 'xhigh', g.image_price_2k, 'max', g.image_price_2k) END,
            '4K', CASE WHEN g.image_price_4k IS NULL THEN NULL ELSE jsonb_build_object(
                'auto', g.image_price_4k, 'low', g.image_price_4k, 'medium', g.image_price_4k,
                'high', g.image_price_4k, 'xhigh', g.image_price_4k, 'max', g.image_price_4k) END
        )) AS matrix
    FROM groups g
    WHERE g.image_quality_prices IS NULL
      AND (g.image_price_1k IS NOT NULL OR g.image_price_2k IS NOT NULL OR g.image_price_4k IS NOT NULL)
) AS prices
WHERE groups.id = prices.id;

ALTER TABLE usage_logs
    ADD COLUMN IF NOT EXISTS image_quality VARCHAR(16);
