-- usage_logs.billing_waived_reason 非空表示这条用量照常记录了 token 与标准价
-- （total_cost 及各分项），但免收了客户费用（actual_cost = 0）。
-- 取值：
--   stream_error_before_content —— 上游已在 message_start 回报 input 计量，
--   但流在交付任何 content block 之前就以错误结束（#409）。
-- NULL 表示正常计费或历史行。只加可空列，零 DML。
ALTER TABLE usage_logs
    ADD COLUMN IF NOT EXISTS billing_waived_reason VARCHAR(32);
