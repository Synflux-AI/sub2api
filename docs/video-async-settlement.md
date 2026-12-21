# 视频异步任务服务端结算设计（#435）

> 状态：已实现（第 13 节为实现说明，与前文不一致处以第 13 节为准）。关联 #399、#431、#435。
> 覆盖 Grok 视频、Muse 视频接入、Seedance 三类异步视频任务。本仓库公开，文中不出现上游供应商、账号、域名、价格与客户数据。

## 1. 背景

三类视频任务目前共用一套**由客户端请求触发**的延迟计费：

- 创建成功后，在 Redis 写计费快照 `grok_video_pending:*`（TTL 24h）与任务账号绑定 `openai:grok-video:*`（TTL ≥24h）。
- 客户端查询状态或下载成片时，若观测到成功终态，用 `grok_video_billed:*`（SETNX，TTL 48h）抢占一次性计费权，再经 usage 队列调用 `RecordUsage` 扣费。
- 在途余额预留只在创建请求期间持有，请求返回即释放。

由此产生的问题（详见 #435 及评论）：

1. 客户端从不查询 / 下载，任务永不结算；快照与绑定过期后永久无法结算。
2. 成片下载在流式转发完成后才结算，传输中断即不结算，可分段下载绕过。
3. 结算使用客户端请求上下文，客户端断开可导致结算失败。
4. Seedance 按 token 口径的账单（`VideoCount == 0`）进入可丢弃队列，丢弃后抢占不释放，永不补扣。
5. 生成期间不占额度，余额不足的用户可并发提交多个任务。
6. 计费快照写入失败或缺失时放行不计费；三家对失败、取消、过期终态均无处理。
7. 结算按结算时刻的价格与倍率计算；`RecordUsage` 重放时若价格变化，指纹冲突（`ErrUsageBillingRequestConflict`）且不可重试。

## 2. 目标与非目标

目标：

- 生成费由服务端独立跟踪并结算，每个任务**恰好一笔**，与客户端是否查询、下载、断开无关。
- 计价方式与单价在创建时冻结，结算可重放且结果确定。
- 创建时冻结额度，结算时多退少补，失败 / 取消释放。
- 暂时无法判定或暂时无法结算的任务保持待结算并重试；到时限仍无法判定时按「未生成」自动释放冻结、不扣费，并记录日志与汇总指标；成规模异常时复用现有告警通道通知。全流程不依赖人工操作。

非目标：

- 不改变三类任务对客户端的协议（请求、响应、错误码保持现状，#431 的 Seedance 改动除外）。
- 不回填历史，不兼容上线时的存量在途任务（见第 9 节）。
- 不提供人工处置入口（无 `stuck` 状态、无管理 API、无运维子命令）；第一期的可观测手段为任务心跳、汇总指标与日志（见第 8 节）。

## 3. 总体方案

```
create 请求 ──► 冻结额度 ──► 写 video_tasks(creating) ──► 上游创建
                                   │                         │
                                   │          成功 ──► video_tasks(pending, upstream_task_id)
                                   │          失败 ──► video_tasks(create_failed) + 释放冻结
                                   ▼
后台结算 worker（多副本，SKIP LOCKED + 租约）
   定时领取到期任务 ──► 用绑定账号查询上游状态（无 gin.Context）
        running        ──► 退避后再查
        succeeded      ──► 计算并固化费用 ──► RecordUsage ──► 释放冻结 ──► settled
        failed/cancel  ──► 释放冻结 ──► failed / cancelled
        暂时错误 / 未知 ──► 退避重试；到跟踪时限 ──► 按未生成释放冻结，记日志与指标

客户端 status / content 请求：照常代理上游；观测到终态时
   用与请求解耦的上下文「提示」worker 立即处理该任务（可选加速，非结算前提）
```

关键点：

- **待结算记录持久化在 PostgreSQL**，任务 ID 唯一，取代 Redis pending / claim / 绑定三类键。
- **结算只有一条代码路径**（worker 的 `settleTask`），客户端请求最多触发它提前执行，不再自行计费。
- **费用在首次计算时写回任务行**，之后所有重放使用同一费用，`RecordUsage` 指纹稳定。

## 4. 数据模型

新增迁移 `backend/migrations/260_video_tasks.sql` 与 Ent schema `backend/ent/schema/video_task.go`。

### 4.1 表 `video_tasks`

| 列 | 类型 | 说明 |
| --- | --- | --- |
| `id` | bigserial PK | |
| `provider` | text | `grok` / `muse_video` / `seedance` |
| `task_key` | text NULL | 对外任务 ID：Grok 为上游 `request_id`，Muse 为 `vid_…`，Seedance 为 `seedance:<id>`；上游确认创建后才写入 |
| `upstream_task_id` | text NULL | 上游任务 ID；`creating` 阶段为空 |
| `local_id` | uuid | 创建前生成，用于冻结额度的幂等键，不对外 |
| `user_id` / `api_key_id` / `group_id` / `account_id` | bigint | 归属与绑定账号；`group_id`、`account_id` 可空（创建失败时） |
| `subscription_id` | bigint NULL | 创建时生效的订阅 |
| `status` | text | 见 4.2 |
| `upstream_status` | text NULL | 最近一次观测到的上游原始状态 |
| `model` / `billing_model` / `upstream_model` / `original_model` | text | 与现有 `GrokVideoPendingBilling` 对应 |
| `billing_mode` | text | `per_second` / `token` |
| `requested_resolution` / `requested_duration_seconds` / `duration_max_seconds` | | 创建时计划值 |
| `price_snapshot` | jsonb | 创建时冻结的单价表与倍率，见第 5 节 |
| `request_snapshot` | jsonb | 记账所需的请求期字段：`user_agent`、`ip`、`session_id`、`inbound_endpoint`、`upstream_endpoint`、`quota_platform`、`request_payload_hash`、`trace_id` |
| `hold_amount` | numeric(20,10) | 冻结金额，0 表示未冻结 |
| `hold_state` | text | `none` / `held` / `captured` / `released` |
| `observed_units` | jsonb NULL | 成功终态解析出的计费单位（秒数、分辨率、tokens） |
| `settled_cost` | jsonb NULL | 首次计算出的 `CostBreakdown`，重放复用 |
| `attempts` | int | 查询 / 结算尝试次数 |
| `next_attempt_at` | timestamptz | 下次处理时间（也作租约） |
| `last_error` | text NULL | 最近一次错误（已脱敏） |
| `created_at` / `upstream_created_at` / `terminal_at` / `settled_at` / `updated_at` | timestamptz | |

索引与约束：

- `UNIQUE (provider, task_key) WHERE task_key IS NOT NULL`：任务唯一；创建失败的行不占用任务 ID，Muse 带同一 `Idempotency-Key` 重试不会冲突。
- `UNIQUE (local_id)`。
- 部分索引 `(next_attempt_at) WHERE status IN ('creating','pending','settling')`：worker 领取。
- `(user_id, api_key_id, provider)`：按用户查询；客户端查询走 `(provider, task_key)` 唯一索引后在应用层校验归属（替代 Redis 绑定）。

### 4.2 状态机

```
creating ──上游创建成功──► pending ──观测到 succeeded──► settling ──记账+释放完成──► settled
   │                          │
   │                          ├──观测到 failed / cancelled / expired──► failed / cancelled（释放冻结）
   │                          └──超过最大跟踪时长仍无终态──► failed（释放冻结，不扣费，记日志与指标）
   └──上游创建失败──► create_failed（释放冻结）
   └──超时仍为 creating（进程崩溃等）──► create_failed（释放冻结；上游可能已受理，记日志与指标）
settling ──记账失败──► 保持 settling 退避重试（金额已固化，重放确定性）；持续失败触发告警，恢复后自动完成
```

- `settling` 表示已拿到成功终态和计费单位，只剩记账；此后不再查询上游。
- 所有状态迁移由 worker 自动完成，没有需要人工介入的终态。到跟踪时限仍无法判定结果的任务统一按「未生成」处理：不扣费、释放冻结、记录释放原因（见第 7 节）。
- `settling` 的记账失败不设「释放」出口（生成已确认成功，费用已固化，必须扣到）；记账属于数据库写入，重试持续失败通常意味着数据库故障，此时告警，恢复后自动补完成。

## 5. 计价冻结

创建时按现有逻辑确定计价方式（Seedance 沿用 #431 的 `PlanSeedanceBilling`；Grok、Muse 为按秒），并把**单价表**解析后写入 `price_snapshot`：

- 按秒：该模型 480p / 720p / 1080p 三档每秒单价（按现有 `getVideoUnitPrice` / 渠道定价的解析顺序取值），以及视频倍率。存三档是因为上游实际分辨率可能与请求不同（例如提示词指令改变分辨率）。
- 按 token：该模型输出 token 单价与倍率。
- **任一需要的单价解析不到时拒绝创建**（403），不再出现按 0 元或兜底价记账。Muse 已有此校验，Grok 有内置默认价，Seedance token 口径需补上（#435 补充第 7 条）。

结算时费用 = 观测到的计费单位 × 冻结单价 × 冻结倍率，是纯函数；结果写入 `settled_cost` 后再记账。

为此 `OpenAIRecordUsageInput` 增加可选字段 `FixedCost *CostBreakdown`（及对应的计费模式、倍率），存在时 `RecordUsage` 跳过价格解析，直接使用该费用。其余流程（usage_logs、去重、订阅 / API Key 额度、缓存同步、通知）不变。

## 6. 额度冻结

复用批量生图已有的数据库冻结机制（`users.frozen_balance`，`repository/usage_billing_repo.go` 的 Reserve / Capture / Release，经 `usage_billing_dedup` 幂等）：

| 时机 | 操作 | 幂等键 |
| --- | --- | --- |
| 创建前 | `Reserve(hold)`：`balance -= hold; frozen += hold`，余额不足拒绝创建 | `video_hold:<local_id>` |
| 结算 | 先 `RecordUsage`（实际扣费，含订阅 / API Key 额度），再 `Release(hold)` | `video:<task_key>` / `video_release:<local_id>` |
| 失败 / 取消 / 创建失败 | `Release(hold)` | `video_release:<local_id>` |

说明：

- 结算顺序是「先记账、后释放」。两步各自幂等，进程在两步之间崩溃时 worker 重放：记账去重返回已应用，继续释放。冻结与扣费短暂叠加只会让可用余额偏低，不会漏收或重复收。
- 不使用 Capture：实际费用可能大于冻结（上游实际时长长于请求），而 Capture 要求实际 ≤ 冻结；且 Capture 不更新订阅与 API Key 额度。
- 冻结金额 = 计划单位 × 冻结单价 × 倍率：
  - 按秒：请求时长（缺省按各 provider 默认时长）× 请求分辨率单价。Seedance 请求时长缺省或为 `-1`（自动）时按估算时长。
  - 按 token（Seedance）：按 Ark 公式估算 tokens 上界 `宽 × 高 × 帧率 × 秒数 / 1024`，宽高取请求分辨率对应的档位（480p / 720p / 1080p），帧率取上游默认值，秒数为请求时长；分辨率或时长无法确定时按默认档位（720p、默认 5 秒）并以 1.5 倍系数兜底。估算只影响冻结多少，实际扣费仍按上游返回的 `completion_tokens`。
- 冻结直接改 `users.balance`，需同步余额缓存（沿用批量生图的缓存失效方式）。
- 视频创建不再使用 Redis 在途预留（`ReserveInflight`），避免与数据库冻结重复占用。
- 订阅计费用户与批量生图一致：不冻结、也不在创建时校验订阅剩余额度，按结算时的实际费用计入订阅日 / 周 / 月用量。已知限制：订阅用户可在额度耗尽前并发提交多个任务，成功后才计入用量，可能超额。与现有批量生图行为保持一致，后续如需收敛再单独引入订阅维度的在途校验。

## 7. 结算 worker

`service/video_task_settlement.go` 中的 `VideoTaskSettlementService`，按 `UsageBillingRetryService` 的模式实现：

- **领取**：`UPDATE video_tasks SET next_attempt_at = NOW() + lease … FROM (SELECT id … WHERE status IN (…) AND next_attempt_at <= NOW() ORDER BY next_attempt_at LIMIT n FOR UPDATE SKIP LOCKED) RETURNING …`，多副本安全，无需 leader 锁。
- **查询上游**：按 `account_id` 直接读取账号（`accountRepo.GetByID`，含凭据与代理），不经调度器、不占并发槽、不触发账号限流或状态变更（只记日志与告警）。账号被删除、停用或缺凭据时按「无法查询」处理：重试到跟踪时限后释放冻结。
- **Provider 适配**：抽出无 `gin.Context` 的接口

  ```go
  type VideoTaskProvider interface {
      QueryStatus(ctx context.Context, account *Account, task *VideoTask) (VideoTaskObservation, error)
  }
  // VideoTaskObservation: State(running/succeeded/failed/cancelled/expired/unknown)、
  // UpstreamStatus、计费单位（秒数、分辨率、tokens）、原始状态体（供客户端路径复用）
  ```

  三家实现复用现有纯函数：Grok 用 `buildGrokMediaURL` + `ExtractGrokVideoBillingFromStatusBody`；Muse 用 `openAIVideosAdapter.BuildStatus/ParseStatus` + `museVideoResultFromStatus`；Seedance 用 `buildSeedanceURL` + `seedanceCompletionResult`。现有 `Forward*` 的状态查询改为调用同一适配，避免两套解析。需修正 `MarkResponseCommitted`、`ReadUpstreamResponseBody` 超限分支在 `c == nil` 时会 panic 的问题。
- **终态映射**：
  - Grok：`done` 且有 `video.url` → succeeded；`failed` → failed；`expired` → expired。
  - Muse：`completed` → succeeded；`failed` 且 `FailureClass` 为 `not_generated` → failed；`outcome_unknown` → unknown（继续重试，到跟踪时限仍未知则释放冻结）。
  - Seedance：`succeeded` → succeeded；`failed` → failed；`cancelled` → cancelled；`expired` → expired。
  - 上游返回任务不存在（404）：此前未观测到终态时视为 unknown，继续重试到跟踪时限，仍查不到则按未生成释放冻结，记录原因 `upstream_not_found`。
- **成功但缺计费单位**（例如 token 口径无 `usage`）：保持 `pending` 退避重查，到跟踪时限仍缺则按未生成释放冻结，记录原因 `usage_missing`，不再静默免费。
- **退避**：首次查询在创建后 `initial_delay`，之后指数退避（下限 / 上限可配），`settling` 记账失败同样退避。
- **最大跟踪时长**：超过 `max_tracking_hours` 仍无终态，按未生成处理：`failed`，释放冻结，记录原因 `tracking_timeout`。
- **记账**：worker 直接同步调用 `RecordUsage`（带 `FixedCost`），不经 usage 队列，因此不存在丢弃问题。所需 `APIKey`（含 Group、User）、`Account`、`Subscription` 按 ID 重新加载；请求期字段来自 `request_snapshot`；`PricingAt` 取 `created_at`。
- **可观测性**（复用现有通道，不新增通知渠道）：
  - 逐任务：普通日志记录任务 ID、处理结果与释放原因（`upstream_not_found`、`usage_missing`、`tracking_timeout`、`account_unavailable`、`creating_timeout`、`outcome_unknown`），不发通知。
  - 每轮汇总：写任务心跳（`ops_job_heartbeats`），并记录本轮处理数、释放冻结笔数与金额、各释放原因计数。
  - 系统性异常告警：打 `ALERT:` 日志并发送飞书告警卡片（复用 `LarkService.SendAlertCard`，带限流）。只统计**异常释放**（`upstream_not_found`、`outcome_unknown`、`tracking_timeout`、`account_unavailable`、`creating_timeout`、`usage_missing`）；上游明确返回 `failed / cancelled / expired` 的正常失败不计入。触发条件（均可配置）：
    - 单轮内某类异常释放 ≥ `alert_min_count`（默认 10 笔）**且**占该轮处理任务数的比例 ≥ `alert_min_ratio`（默认 10%）；
    - 或同一异常释放原因连续 `alert_consecutive_rounds`（默认 3）轮出现；
    - 或 `settling` 记账持续失败（不再按数量，出现即告警，恢复后发一条恢复通知或等待下一次心跳恢复正常）。
    - 同一告警 `alert_cooldown_seconds`（默认 1800 秒）内只发一次。
    - 并发本身不会触发：每轮处理数受 `batch_size` 限制，正常失败不计数；上游整体变慢导致一批任务同时到跟踪时限时集中释放，属于需要关注的异常，会触发告警。

### 7.1 客户端请求路径

- **归属与绑定**：status / content / delete 用 `video_tasks` 按 `(provider, task_key, user_id, api_key_id)` 查行，取 `account_id`；不再依赖 Redis 绑定，也就没有 24h 后 404 的问题（查询上游是否仍保留任务是另一回事）。
- **status / content**：照常代理并返回上游结果。若观测到终态，写入观测结果并把 `next_attempt_at` 设为现在，再用 `context.WithoutCancel` + 超时尝试调用一次 `settleTask`；失败不影响响应。请求路径中删除 `prepare*CompletionBilling` 与 `ClaimGrokVideoBilling` 的调用。
- **content 下载**：只要求任务已 `succeeded / settling / settled`，与结算是否完成、传输是否完整无关。
- **Seedance DELETE**：Ark 对排队中任务为取消，对已结束任务为删除记录（运行中任务能否取消以上游为准）。转发 DELETE 前先查询一次状态：已成功则先写入观测结果并进入 `settling`，再转发删除；未结束则转发，上游确认取消后标记 `cancelled` 并释放冻结，上游拒绝则透传错误、状态不变。避免「先删除再也查不到」造成漏收。
- **Seedance draft_task**：成片继承样片时长改为从 `video_tasks` 读取样片行，不再读 Redis 快照。

## 8. 运维与可观测性

- 无人工处置入口：没有 `stuck` 状态、管理 API 或运维子命令。
- 释放冻结的异常情况通过逐任务日志、每轮汇总指标和系统性异常告警发现（见第 7 节）。
- `docs/background-jobs-multi-replica.md` 增加该 worker 的一行（类别：DB 行级领取，无锁）。
- 若将来需要追溯单个任务，直接按 `(provider, task_key)` 查 `video_tasks`，所有状态迁移与原因都在行内。

## 9. 上线与迁移

- **不回填历史**：新表从空表开始；已结算的 usage_logs 与账本保持不动。
- **旧 Redis 键自然过期**：`grok_video_pending:*`（24h）、`grok_video_billed:*`（48h）、`openai:grok-video:*`（≥24h）不再读取，最长 48h 内过期，不写清理脚本。
- **不兼容存量在途任务**：上线前确认没有在途视频任务；上线时仍在生成的旧任务不结算。
- **测试环境配置**：
  - Muse / Grok：账号与分组无需变更。
  - Seedance（#431 恢复后）：分组为 volcengine 或组合分组；账号为配置 `base_url` 的 volcengine API Key 账号；分组 `video_model_prices` 配齐所测模型的 480p / 720p / 1080p 单价；开启分组「允许当前分组生视频」。
- **配置项**（`config.go`，`deploy/config.example.yaml` 同步）：`video_settlement.enabled`、`interval_seconds`、`batch_size`、`lease_seconds`、`initial_delay_seconds`、`backoff_min_seconds`、`backoff_max_seconds`、`max_tracking_hours`、`creating_timeout_seconds`、`alert_min_count`、`alert_min_ratio`、`alert_consecutive_rounds`、`alert_cooldown_seconds`。
- 迁移需在一次性数据库上做冒烟测试。

## 10. 交付切分（单 PR，按提交分段）

1. 恢复 #431（已完成：撤销回退提交）。
2. 迁移 + Ent schema + repository（领取、状态迁移、行查询）。
3. 计价冻结与 `RecordUsage` 的 `FixedCost` 支持。
4. 额度冻结（复用 frozen_balance）。
5. Provider 适配接口与三家实现，`Forward*` 改用适配；修复 nil `gin.Context` panic。
6. 结算 worker、配置、wire、心跳与告警。
7. 请求路径改造：创建写行、查询提示结算、Seedance DELETE、draft_task；删除 Redis pending / claim / 绑定读写。
8. 文档：本文、`docs/seedance-api.md`、`docs/MUSE_VIDEO.md`、`docs/background-jobs-multi-replica.md`。
9. 回归测试（见第 11 节）。

## 11. 测试计划

单元 / 集成测试，覆盖 Grok、Muse、Seedance（按秒与按 token）：

- 从不查询、从不下载：worker 自动结算，恰好一笔，金额正确，冻结释放。
- 下载中断、重复下载、分段 Range 下载：不影响结算，仍恰好一笔。
- 并发查询与 worker 同时观测到成功：恰好一笔。
- 客户端断开（请求上下文取消）：不影响结算。
- 记账失败（DB 暂时错误）：保持 `settling` 重试，恢复后按原费用记账；期间修改价格不改变金额、不触发指纹冲突。
- 实际时长大于 / 小于请求：多退少补，冻结完全释放。
- 失败 / 取消 / 过期终态：不扣费，冻结释放。
- Muse `outcome_unknown`、上游 404、账号被删除、超过跟踪时限：重试到时限后自动释放冻结，状态 `failed`，记录释放原因并计入汇总指标。
- 系统性异常（大量任务同一原因释放）：触发飞书告警；正常零星任务不告警。
- 余额不足：创建被拒，不调用上游。
- 进程在「记账后、释放前」崩溃：重放后状态正确。
- 多副本：两个 worker 并发领取，同一任务只处理一次。
- Seedance DELETE：已成功任务先结算后删除；排队任务取消并释放。
- 缺少单价：创建被拒（含 Seedance token 口径）。
- 迁移：一次性数据库上执行迁移与回滚校验。

## 12. 已确认决策

1. **单价冻结时点**：创建时冻结单价表（三档分辨率每秒单价 + 倍率，或 token 单价 + 倍率），结算时按冻结值计算。
2. **订阅计费用户的预留**：与批量生图一致，不冻结、不校验订阅剩余额度，结算时按实际费用计入订阅用量（已知限制见第 6 节）。
3. **Seedance token 口径的冻结估算**：按 Ark 公式 `宽 × 高 × 帧率 × 秒数 / 1024` 估算 tokens 上界（见第 6 节），不要求分组额外配每秒估算价。
4. **无法判定结果的任务**：全自动处理，不设人工入口。到跟踪时限仍无终态、上游 404、账号不可用、结果未知、缺少计费单位等统一按「未生成」处理：不扣费、释放冻结、记录原因与指标（见第 7 节）。原则：能确定成功就扣费，能确定失败或到时限仍确定不了就释放。
5. **系统性异常告警**：复用现有任务心跳、`ALERT:` 日志与飞书卡片通道。只统计异常释放（不含上游明确返回的失败 / 取消 / 过期）；某类异常释放单轮 ≥ 10 笔且占本轮处理数 ≥ 10%，或同一原因连续 3 轮出现，或 `settling` 记账持续失败时告警，同一告警 30 分钟内只发一次。阈值均可配置（见第 7 节）。
6. **worker 查询失败不回写账号状态**：后台任务只读账号，不改账号调度或限流状态，避免后台流量误伤账号。

## 13. 实现说明

- **配置**：`billing.video_settlement.*`（`enabled`、`interval_seconds`、`batch_size`、`lease_seconds`、`initial_delay_seconds`、`backoff_min_seconds`、`backoff_max_seconds`、`max_tracking_hours`、`creating_timeout_seconds`、`alert_min_count`、`alert_min_ratio`、`alert_consecutive_rounds`、`alert_cooldown_seconds`），默认值见第 7 节；环境变量按 `BILLING_VIDEO_SETTLEMENT_*`。
- **创建确认**：handler 在 `requestCtx` 上挂 `VideoTaskCreatedHook`，三家转发层拿到上游任务 ID 后、写响应前调用，写入 `task_key` / `upstream_task_id` / `account_id` 并转入 `pending`；写库失败返回 502 `video_task_tracking_failed`。创建失败或未确认时 handler 退出前释放冻结、标记 `create_failed`；进程崩溃遗留的 `creating` 行由 worker 按 `creating_timeout` 处理。
- **查询路径**：按 `(provider, task_key)` 取行并校验 `user_id` / `api_key_id`，以 `account_id` 为绑定账号（调度器显式 `StickyAccountID`，不依赖 Redis 绑定）；观测到成功时把 `next_attempt_at` 提前，不参与计费。
- **计价快照**：逐分辨率档位冻结。渠道 `per_request` / `image` 定价档位按次计价（不乘秒数），与原 `calculateOpenAIVideoCost` 一致；非 Grok 模型不使用兜底价。实际分辨率没有冻结价时按已冻结档位中的最高价计。
- **记账**：worker 直接同步调用 `RecordUsage`（新增 `FixedCost` / `FixedMultiplier`，跳过价格解析），不经 usage 队列；`PricingAt` 取任务创建时间。
- **冻结**：复用 `ReserveBatchImageBalance` / `ReleaseBatchImageBalance`，幂等键 `video_hold:<local_id>` / `video_release:<local_id>`；释放失败的失败类终态行每轮补释放。
- **代码位置**：`service/video_task.go`（类型、计价、费用、冻结）、`service/video_task_provider.go`（三家无 `gin.Context` 状态查询与观测映射）、`service/video_task_lifecycle.go`（创建 / 确认 / 中止 / 查询辅助、上下文钩子）、`service/video_task_settlement.go`（worker、告警、心跳）、`repository/video_task_repo.go`、`migrations/260_video_tasks.sql`。
- **已移除**：handler 中的 `prepare*CompletionBilling` 与 Redis pending / claim / 绑定读写；`MarkResponseCommitted` / `IsResponseCommitted` / `openAITooLargeError` 对 `nil` 的 `gin.Context` 不再 panic。
