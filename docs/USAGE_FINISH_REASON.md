# 用量结束原因（finish_reason）

用量明细记录每次上游响应"怎么结束的"，用于排查 HTTP 200 但内容异常的请求（拒答、内容过滤、截断等）。观测结果主要用于展示与筛选，不参与换号、SLA 或账号健康度判断，也不保存任何响应正文；唯一参与计费的是下文「报错免收」一节的判定。

## 存储

| 列 | 说明 |
| --- | --- |
| `usage_logs.finish_reason` | 按固定优先级汇总的标准化原因，用于列表展示与筛选（迁移 246） |
| `usage_logs.billing_waived_reason` | 非空表示该请求免收客户费用（`actual_cost=0`），见下文「报错免收」（迁移 263） |
| `usage_logs.response_outcome` | JSONB，保留上游原始事实：协议、Responses `status`、原始 `stop_reason` / `finish_reason`、多 choice 原因、`incomplete_details.reason`、Anthropic `stop_details`、错误类型，以及 `refusal` / `tool_call` / `content_block` / `has_output` / `terminal` / `missing_finish_reason` / `client_disconnected` 标记 |

- `finish_reason` 为 `NULL` 表示历史行或未采集路径，**不能**视为 `stop`。
- `response_outcome` 只在非正常结束时写入：`stop` / `tool_use` 的事实几乎都能由 `finish_reason` 推出，为控制热表体积不写；但客户端中途断开的行仍会写入。
- `response_outcome` 仅管理端可见，用户侧只返回 `finish_reason`。
- 迁移 247 的部分索引只覆盖异常结束集合与 `unknown`（字面量谓词，需与代码中的 `AbnormalReasons` 保持一致，有集成测试守护）；按 `stop` 等正常原因筛选不走该索引。

## 报错免收（billing_waived_reason）

Anthropic 上游先回 HTTP 200 并下发 `message_start`（其中已带 `input_tokens`），随后在流里补一帧 `event: error` 或直接断流时，客户端看到的是一次失败。这类请求不再按 `message_start` 的 input 向客户收费（#409）。

判定条件（全部满足才免收，`streamErrorBillingWaivedReason`）：

- 协议为 Anthropic Messages，且是流式请求；
- 流以错误结束，且有正面证据：观察到流内 `error` 事件；或既没有终态（`message_stop` 或 `data: [DONE]`，与网关判定流正常结束的口径一致），也没有在 `message_delta` 里拿到 `stop_reason`（上游已回报 `stop_reason`、只是缺 `message_stop` 时照常计费）；
- 没有交付任何 content block（`response_outcome.content_block=false`，thinking 块也算已交付）；
- 不是客户端先行断开（`client_disconnected=false`）。

免收时：

- `actual_cost` 置 0，不扣余额 / 订阅用量 / API Key 配额与限速；
- token、各分项成本与 `total_cost` 照常落库，账号成本统计（`account_stats_cost`）与账号配额照常计算——上游是否向我们收费与是否向客户收费是两回事；
- `billing_waived_reason` 写 `stream_error_before_content`，管理端用量明细在费用旁显示「报错未计费」标记；同时打一条 `billing.stream_error_waived` 结构化日志，便于按账号统计免收量。

`billing_waived_reason` 只是免收原因枚举，管理端与用户侧用量接口都会返回，用于解释 `actual_cost=0`；`response_outcome` 仍仅管理端可见。池委派到 OpenAI 网关计费链（如 Anthropic 原生上游）的请求同样适用本判定。

已交付任何 content block 后再报错的请求仍按已观测的 usage 计费；观测缺失（`response_outcome` 为空）的路径保持原有计费口径。

## 标准化取值

| 取值 | 来源 | 是否计入 `abnormal` |
| --- | --- | --- |
| `stop` | Anthropic `end_turn` / `stop_sequence`；Chat `stop`；Responses `completed` | 否 |
| `tool_use` | 需要客户端执行的工具调用：Anthropic `tool_use`；Chat `tool_calls` / `function_call`；Responses `completed` 且含 `function_call` 等客户端工具项或 `mcp_approval_request`。服务端工具（Anthropic `server_tool_use` / `mcp_tool_use`，Responses `mcp_call` / `web_search_call` 等）不算 | 否 |
| `pause_turn` | Anthropic `pause_turn`（服务端工具循环暂停，需客户端续发） | 否 |
| `truncated` | Anthropic `max_tokens` / `model_context_window_exceeded`；Chat `length`；Responses `incomplete` + `max_output_tokens` | 是 |
| `refusal` | 供应商明示的结构化拒答：Anthropic `stop_reason=refusal`；Chat `message.refusal` / `delta.refusal`；Responses `refusal` 内容块或 `response.refusal.*` 事件 | 是 |
| `content_filter` | Chat `content_filter`；Responses `incomplete` + `content_filter` | 是 |
| `incomplete` | Responses `incomplete` 的其它原因（`max_messages`、`steered` 或未知） | 是 |
| `failed` | Responses `failed`，或流内 `error` 事件 | 是 |
| `cancelled` | Responses `cancelled` | 是 |
| `interrupted` | 未观察到完整终态（断流、网关停止读取上游等）。Chat 多 choice 时，只要有一个已出现的 choice 未结束且没收到 `[DONE]` 就算中断 | 是 |
| `empty` | 正常终态但没有任何可消费输出（文本、工具调用、拒答说明、图像/音频等；推理内容不算），包括非流式 Chat `choices: []` | 是 |
| `unknown` | 上游给出了未识别的原因值；或 Chat 响应已结束但有 choice 没有给出 `finish_reason`（只发 `[DONE]`、非流式 `finish_reason: null`） | 否，单独展示 |

## 汇总优先级

多项事实同时出现时按以下顺序取第一个，原始事实仍完整保留在 `response_outcome` 中：

`failed > cancelled > refusal > content_filter > interrupted > truncated > incomplete > pause_turn > tool_use > unknown > empty > stop`

例如拒答与截断同时出现时显示 `refusal`，`incomplete_reason=max_output_tokens` 仍可在原始事实中看到。Chat 多 choice 时逐 choice 记录原因，请求级取优先级最高者。

## 采集边界

- 只识别供应商明示的结构化信号。普通文本中的"无法协助"等表述不判定为拒答；若后续增加文本规则，需另设 `suspected_refusal` 与检测来源，不与明示拒答混用。
- 观测在兼容转换之前进行（例如 Anthropic `max_tokens` 不会因为转换成 Chat `length` 而丢失原始值）。
- 每次 Forward 尝试新建观测器，换号重试只保留最终账号的结果；WebSocket 同一连接上的多个响应按 `response_id` 分别记录。
- 客户端中途断开而网关继续读完上游时，结束原因仍取上游终态（例如 `stop`），并在原始事实中标记 `client_disconnected`。

## 采集范围

`abnormal` 筛选只覆盖下表中会采集的路径；未采集路径的行 `finish_reason` 为 `NULL`，不会出现在任何按原因筛选的结果里。

| 路径 | 是否采集 |
| --- | --- |
| Anthropic Messages：直连、API Key 透传、AWS Bedrock（流式与非流式） | 是 |
| Anthropic 上游的 Chat Completions / Responses 兼容转换、OpenAI 侧原生 Anthropic 账号 | 是 |
| Antigravity 的 Claude 路径（复用同一 Anthropic 观测点） | 是 |
| OpenAI Chat Completions：raw 直通、CC 管道（含 Responses / Messages 的 Chat 回退） | 是 |
| OpenAI Responses：HTTP/SSE、透传、Chat / Messages 兼容转换 | 是 |
| OpenAI Responses WebSocket：ingress、HTTP 桥接、v2 透传（按 `response_id` 分别记录） | 是 |
| Gemini 原生协议、Antigravity 的 Gemini 路径 | 否 |
| 图片、视频、音频、Embeddings、搜索等非对话接口 | 否 |
