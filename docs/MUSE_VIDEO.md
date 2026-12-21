# Muse 视频接入设计（方案稿）

> 状态：第一期已实现（见第 9 节「实现说明与配置」）。第 1～8 节保留为设计记录，与实现不一致处以第 9 节为准。
> 实现与设计稿的主要差异：不再按账号配置协议方言。客户端统一使用标准字段，各上游字段名的差异通过账号级字段映射配置（见 9.4，#356）；素材格式不做转换。
> 本仓库公开，文中上游一律以「上游 A / 上游 B」指代；上游名称、域名、账号与价格只放在私有运维仓库或各主机 `.env` 中。模型名 `muse-video` 在代码中不写死，只出现在分组白名单、账号模型映射、视频价格等配置里。

## 1. 背景与目标

现有视频能力只有两条特化路径：

- Grok Imagine Video：`/videos` 路由，`handler/grok_media.go` → `ForwardGrokMedia`，按秒 × 分辨率计费。
- Seedance（Ark 原生协议）：`/contents/generations/tasks` 路由，`ForwardSeedance`，按 `completion_tokens` 走 token 计费。

两者的转发、状态归一、计费判断都按模型名或端点特判（如 `isGrokVideoUsageResult`、`prepareSeedanceCompletionBilling`）。新接入的视频上游虽然都提供 OpenAI Videos 风格接口，但字段与语义细节各不相同。

目标：

1. 对客户端只暴露一套 OpenAI Videos 风格的 `/v1/videos` 协议（提交 → 轮询 → 下载），换上游不改客户端代码。
2. 每个上游协议差异收敛在一个适配器（或同一适配器的方言配置）里。
3. 任务绑定、延迟计费、一次性扣费等机制复用现有实现，不再按模型名特判。

第一期只接入 `muse-video` 一个模型，经上游 A、上游 B 两个渠道供货；Grok 与 Seedance 现有路径保持不动。

## 2. 上游协议差异

两个上游都是 `POST /v1/videos` 提交、`GET /v1/videos/{id}` 查询、`GET /v1/videos/{id}/content` 下载，差异如下：

| 项目 | 上游 A | 上游 B |
| --- | --- | --- |
| 幂等 | 要求 `Idempotency-Key` 请求头，重试沿用原值与原参数 | 未声明 |
| 提交成功状态码 | 202 | 200 |
| 时长 | 1～60 整数或 `"auto"`；不填 / 0 按 6 秒 | 整数，`muse-video` 为 1～60，默认 6 |
| 比例字段 | `aspect_ratio` | `ratio` 或 `aspect_ratio` |
| 分辨率 | `720p` / `1080p` | `muse-video` 固定约 720p，传入不生效 |
| 参考素材 | `image` / `images` / `videos` / `audios` / `files`，data URL | `reference_images` / `reference_videos` / `reference_audios`，`https://` URL（另接受若干别名） |
| 首尾帧 | 未声明 | `input_reference` + `last_frame`；`muse-video` 不支持 |
| 批量 | `n=1..100`，每条独立建任务与计费 | 不支持 |
| 状态 | `completed` / `failed` 等 | `queued` / `in_progress` / `completed` / `failed` |
| 成片时长字段 | 未声明 | `seconds`（字符串）、`video.duration` |
| 失败原因 | `text`、`error.message`、`failure_reason`；特殊码 `video_not_generated`（退预留）、`task_outcome_unknown`（需人工核查，不可自动重提） | `error.message` |
| 文件保留 | 约 24 小时，过期下载返回 410 | 要求及时下载 |
| 上游计费口径 | 数字时长按请求时长；`auto` 预留 60 秒，成片后按核验时长向上取整结算 | 按成功生成秒数，失败不扣费 |
| 繁忙 | — | 429 / 503，建议退避重试 |

结论：两者可由**同一个 `openai_videos` 适配器 + 账号级方言配置**覆盖，无需两套转发。

## 3. 现有代码中必须处理的问题

1. **时长上限写死 15 秒**：`service/video_billing_resolution.go` 中 `VideoBillingMaxDurationSeconds = 15`，`NormalizeVideoBillingDurationSecondsOrDefault` 会把更长的视频截到 15 秒计费，造成少收。需改为按模型配置上下限（`muse-video` 为 1～60，Grok 维持现值）。
2. **`/videos` 路由只服务 Grok / Composite 分组**：`server/routes/gateway.go` 中的 `videoGenerationHandler` 等对其他平台返回 404，需要增加分流。
3. **Composite 分组查询无法判断上游**：状态 / 下载请求不带 `model`，目前一律交给 Grok handler。需对外返回带统一前缀（如 `vid_`）的任务 ID，查询与下载按前缀分流。
4. **视频计费按模型名特判**：`isGrokVideoUsageResult` 只认 `grok-imagine-video*`，新模型会落入 token 计费并算出 0 元。需改为依据结果标记（`VideoCount > 0` 且 `BillingMode=video`）判断。
5. **可直接复用的部分**：
   - `StoreGrokVideoPendingBilling` / `LoadGrokVideoPendingBilling`：创建时保存计费快照（TTL 24h，与上游 A 文件保留期一致）。
   - `ClaimGrokVideoBilling` / `ReleaseGrokVideoBilling`：一次性计费抢占与失败释放。
   - `BindGrokMediaVideoRequestAccount`：任务绑定创建账号。
   - `calculateOpenAIVideoCost` 的价格优先级。
   - 分组 `VideoModelPrices`：`NormalizeVideoModelPrices` 对未知模型名保留原始小写 key，可直接配置 `muse-video`。

## 4. 总体设计

```
客户端 ──/v1/videos（OpenAI Videos 协议）──► 视频入口分流
                                   │ 按 model（创建）/ 任务 ID 前缀（查询、下载）
                ┌──────────────────┼────────────────────┐
         Grok（现状不变）     MuseVideo（新增）     Seedance（现状不变）
                                   │
                         VideoProviderAdapter 接口
                                   │
                 openai_videos 适配器（上游 A / B 共用，方言按账号配置）
```

### 4.1 账号与调度

- 沿用 Seedance 的模式：**OpenAI 平台 API Key 账号 + 自定义 `base_url`**，新增端点能力 `muse_video`（默认不启用，避免误调度）。
- 账号 extra 中配置方言：
  - `video_dialect`：`openai_videos_a` / `openai_videos_b`（命名为协议方言，不含上游名称）
  - 是否发送 `Idempotency-Key`
  - 参考素材格式：`url` / `data_url`
  - 比例字段名：`aspect_ratio` / `ratio`
- 用账号模型映射把公开模型名映射到上游实际模型名；调度器按模型 + 能力过滤账号。
- 不新增分组平台（新平台牵涉前端、调度、配额等大量改动）。

### 4.2 适配器接口

新增 `service/video_provider.go`，参照 `service/batch_image_provider.go` 的接口 + 多实现结构：

```go
type VideoProviderAdapter interface {
    BuildCreate(ctx context.Context, account *Account, req *MuseVideoRequest) (*http.Request, error)
    ParseCreate(resp *http.Response, body []byte) (upstreamTaskID string, err error)
    BuildStatus(ctx context.Context, account *Account, upstreamTaskID string) (*http.Request, error)
    ParseStatus(resp *http.Response, body []byte) (*MuseVideoStatus, error)
    BuildContent(ctx context.Context, account *Account, upstreamTaskID string) (*http.Request, error)
    ClassifyError(status int, body []byte) VideoErrorClass
}
```

- `MuseVideoRequest`：`model`、`prompt`、`duration`、`resolution`、`aspect_ratio`、`reference_images` / `reference_videos` / `reference_audios`、`input_reference`、`last_frame`；入口兼容常见别名（`ratio`、驼峰写法、`images`、`first_image_url` / `last_image_url` 等），统一后再交给适配器。
- `MuseVideoStatus`：`queued` / `in_progress` / `completed` / `failed`，附实际秒数、失败原因与失败类别（`not_generated` / `outcome_unknown` / `other`）。
- `VideoErrorClass`：`retryable_on_other_account`（明确未受理：401/403/429/503 等）、`client_error`（400/404 原样返回）、`outcome_unknown`（超时、连接中断，不可换号）。

### 4.3 请求流程

**创建**

1. 本地校验 `model`、时长范围（按模型能力表）、`n`（第一期仅允许 `n=1`）。
2. 生成对外任务 ID `vid_<random>`；透传客户端 `Idempotency-Key`，缺省时由网关生成并与任务 ID 绑定。
3. 调用适配器提交，取得上游任务 ID 后保存：
   - 映射：`vid_` → 账号 ID + 上游任务 ID；
   - 计费快照：模型、请求时长、分辨率档、创建时间；
   - 账号绑定。
4. **仅在上游明确未受理时换号重试**；超时 / 连接中断等结果不确定时不换号，直接向客户端返回“结果未知”错误，避免在另一上游重复创建任务、重复计费。

**查询**

- 依据 `vid_` 查映射，向绑定账号查询，把响应改写为统一格式：`id` 改为 `vid_...`，`url` / `video.url` 改为本站 `/v1/videos/vid_.../content`，`model` 恢复为客户端请求名。

**下载**

- 用绑定账号向上游拉取并流式转发，不落盘；410 原样透传。

### 4.4 计费

- 创建时不扣费；查询或下载首次观测到 `completed` 时抢占一次性计费权，然后 `RecordUsage`（`BillingMode=video`），失败则释放计费权。
- 价格复用现有视频价格优先级；第一期在分组 `VideoModelPrices` 中为 `muse-video` 配置 720p 每秒单价（该模型分辨率固定，计费档固定 720p）。
- 计费时长（待确认，见第 7 节）：推荐取实际成片秒数向上取整，并以请求时长和模型上限封顶；拿不到实际秒数时按请求时长。
- `failed` / `not_generated`：不扣费。
- `outcome_unknown`：不扣费，记录 error 日志并上报 ops 告警，人工核查。
- 可选：创建时用 `ReserveInflight` 按“请求时长 × 单价”预留额度，完成或失败时释放，防止余额不足时并发大量提交。

## 5. 改动清单

| 位置 | 改动 |
| --- | --- |
| `service/video_provider*.go` | 新增：接口、 Muse 请求 / 状态、`openai_videos` 方言实现 |
| `service/muse_video.go` | 新增：创建 / 查询 / 下载编排，任务 ID 映射，计费快照 |
| `handler/muse_video.go` | 新增：入口，复用鉴权、并发槽位、换号循环 |
| `server/routes/gateway.go` | `/videos` 按 model 或 `vid_` 前缀分流；Grok、Seedance 行为不变 |
| `service/video_billing_resolution.go` | 时长上下限按模型配置 |
| `service/openai_gateway_usage.go` | 视频计费判断从模型名特判改为结果标记 |
| `service/account.go` | `muse_video` 能力判定 |
| 前端 | 账号表单增加能力勾选与方言配置；确认分组视频价格表可填写任意模型名 |
| 文档 | 实现后补充调用与配置说明 |

## 6. 测试计划

- 两种方言的 mock 上游（数据全部合成）：提交 202 / 200、四种状态、`seconds` 解析、各类失败原因。
- 换号重试边界：明确拒绝时换号；超时 / 断连时不换号。
- 一次性扣费：多次轮询 + 下载只计费一次；计费失败释放。
- 时长大于 15 秒的计费正确性。
- Composite 分组按 `vid_` 前缀分流。
- Grok Video、Seedance 回归。

## 7. 分期

- **第一期**：适配器接口 + `openai_videos` 方言；接入 `muse-video`（上游 A、B）；文生视频、首帧图生视频、参考素材；`n=1`；按秒计费。
- **第二期**：上游 B 的其他视频模型只需补模型能力表与价格；随后评估把 Grok、Seedance 迁到同一接口。

## 8. 待决问题

1. **对用户的计费时长**：实际秒数（按请求时长封顶，推荐，与上游 B 一致、对用户最公平），还是请求时长（与上游 A 一致，避免该渠道亏损）？
2. **`duration="auto"`**：第一期是否支持？建议暂不支持并返回 400。
3. **素材格式转换**：上游 A 要 data URL、上游 B 要 https URL。是否由网关代为下载转码（有 SSRF 与体积风险）？建议第一期不转换，按账号方言声明的格式校验，不匹配返回 400。另需确认上游 A 的 `image` / `images` 是否也接受 https URL。
4. **请求体上限**：上游 A 允许 256 MiB JSON，网关现有 body 限制远小于此，视频接口是否单独放宽、放宽到多少？
5. **创建时是否做余额预留**（`ReserveInflight`）？建议做。

## 9. 实现说明与配置

### 9.1 待决问题的处理

| 问题 | 第一期处理 |
| --- | --- |
| 计费时长 | 实际成片秒数向上取整，以请求时长与模型上限封顶；上游未报告秒数时按请求时长 |
| `duration="auto"` | 返回 400 |
| 素材格式转换 | 不转换、不校验。素材用 data URL 还是 https 链接由客户端决定；字段名差异通过账号字段映射处理（9.4）；上游不接受时，其 4xx 错误原样返回客户端 |
| 请求体上限 | 沿用网关现有 `bodyLimit`，未单独放宽 |
| 余额预留 | 创建时按「请求时长 × 单价」调用现有 `ReserveInflight` 预留 |

### 9.2 客户端协议

- `POST /v1/videos`（或 `/videos`）：客户端使用下列**标准字段**，不在表中的字段原样转发。

  | 标准字段 | 含义 | 兼容别名 |
  | --- | --- | --- |
  | `model` | 模型名，按模型映射改写 | — |
  | `prompt` | 提示词 | — |
  | `duration` | 时长，整数秒；缺省按 6 秒计费，不传给上游 | `seconds`、`duration_seconds`、`durationSeconds` |
  | `resolution` | 分辨率，决定计费档位；缺省按 720p | `size`（如 `1280x720`，只用于计费，不改写） |
  | `aspect_ratio` | 画面比例 | `ratio`、`aspectRatio` |
  | `reference_images` / `reference_videos` / `reference_audios` | 参考素材数组 | `images` / `videos` / `audios` 及驼峰写法 |
  | `input_reference` | 首帧 | `first_frame`、`first_image_url`、`image` 及驼峰写法 |
  | `last_frame` | 尾帧 | `last_image_url` 及驼峰写法 |

- 处理顺序：先把别名统一改为标准字段（标准字段与别名同时存在时以标准字段为准），再把 `model` 改写为上游模型名，最后按账号的请求字段映射改名，并附加 `Idempotency-Key`。同一请求无论分到哪个账号，进入映射前的内容都一致。
- 素材格式（data URL 还是 https 链接）不做转换、不校验，上游不接受时其 4xx 错误原样返回。
- 本地只拒绝无法计费的请求：`duration` 非正整数或为 `"auto"`、超过时长上限（默认 60 秒）、`n` 不为 1、分辨率无法识别。
- 返回对外任务 ID `vid_<32 位十六进制>`。客户端带 `Idempotency-Key` 时，同一 API Key 下同一键映射到同一任务 ID；任务已存在则直接返回当前状态，不再向上游提交。
- `GET /v1/videos/{vid_...}`：返回 `id`、`object=video`、`model`（客户端请求名）、`status`（`queued` / `in_progress` / `completed` / `failed`）、`progress`、`seconds`、`created_at`；完成时带 `url` 与 `video.url`（指向本站 `/v1/videos/{vid_...}/content`）和 `video.duration`；失败时带 `error.code`（`video_not_generated` / `task_outcome_unknown` / `video_generation_failed` 或上游错误码）。不透传上游原始响应。
- `GET /v1/videos/{vid_...}/content`：用绑定账号拉取并流式转发，先向上游确认任务已完成才拉取（不参与计费）：未完成或失败返回 409 `video_not_ready`，状态查询失败按上游错误返回，不放行成片；支持 `Range`；410 等上游错误原样返回状态码。

### 9.3 路由分流

- OpenAI 分组（含 composite 分组按 `model` 解析到 OpenAI 平台）的 `POST /videos` 进入 Muse 视频接入；`/videos/generations`、`/videos/edits`、`/videos/extensions` 仍只服务 Grok。
- 查询与下载：OpenAI 或 composite 分组且任务 ID 以 `vid_` 开头时进入 Muse 视频接入，其余仍走 Grok 处理器。

### 9.4 账号配置

1. 平台 OpenAI、类型 API Key，填写自定义 `base_url`（可写到源站，也可带 `/v1`）。
2. 端点能力勾选「Muse 视频」，即 `credentials.openai_capabilities` 包含 `muse_video`。未勾选不会被调度到视频请求。
3. 用模型映射把公开模型名映射为上游实际模型名。

上游字段与标准字段一致时，不需要其他配置。字段名不同时，在账号表单勾选「Muse 视频」后出现的「Muse 视频字段映射」中配置，三类映射都存放在账号 `extra` 中，全部可选：

| 映射 | `extra` 键 | 方向 | 示例 |
| --- | --- | --- | --- |
| 请求字段映射 | `video_request_field_map` | 标准请求字段 → 上游字段 | `{"aspect_ratio": "ratio", "reference_images": "images", "input_reference": "image"}` |
| 响应字段映射 | `video_response_field_map` | 标准响应字段 ← 上游响应字段路径 | `{"id": "data.task_id", "status": "data.state", "seconds": "data.output.duration"}` |
| 状态值映射 | `video_status_value_map` | 上游状态值 → 标准状态 | `{"SUCCESS": "completed", "2": "in_progress"}` |

- 请求字段映射：把值移到上游字段并删除标准字段；客户端同时传了上游字段时以标准字段的值为准；上游字段可写点号多级路径（如 `input.ratio`）；请求里没有的字段不会被新增。不能映射 `model`。
- 响应字段映射：可配置的标准字段为 `id`、`status`、`progress`、`seconds`、`error.code`、`error.message`。先读映射路径，读不到再按默认路径（`id`/`task_id`、`status`/`state`、`seconds`/`video.duration`/`duration` 等）。上游错误响应的错误码与错误信息也按此读取后返回客户端。
- 状态值映射：标准状态为 `queued`、`in_progress`、`completed`、`failed`，匹配不区分大小写；未配置的值按内置规则识别（`completed`、`succeeded`、`processing`、`pending` 等），都识别不了时查询返回 502，不会按完成计费。
- 路径只允许字母、数字、`_`、`-` 和点号，保存时校验，非法配置会被拒绝。

可选：如某个上游的时长上限或默认时长不同，可通过 API 在账号 `extra` 中设置 `video_max_duration_seconds`（默认 60）与 `video_default_duration_seconds`（默认 6）。这两项只影响本地时长校验与计费，不改变发往上游的请求。

分组要求：
- 平台为 OpenAI（或 composite 分组把该模型路由到 OpenAI 平台），并加入上述账号。
- 分组须允许图片生成：视频创建与图片生成共用这个权限开关，关闭时创建请求返回 403。
- 分组设置了模型白名单时，需把该模型加入白名单。

### 9.5 计费配置

计费由后台结算任务完成：创建时冻结单价与余额，确认 `completed` 后按成片秒数（以请求时长封顶）结算，与查询、下载无关（#435，见 [视频异步任务服务端结算](video-async-settlement.md)）。

在分组 `video_model_prices` 中为公开模型名配置每秒单价，例如 `{"<model>": {"720p": 0.1}}`，或使用渠道 `video` 计费模式。计费档位取客户端请求的分辨率，未指定按 720p。

注意：同一模型可能被调度到不同上游，有的上游不支持 1080p、实际只出 720p。客户端请求 1080p 时，仍按 1080p 档计费。如果有这样的上游，建议给该模型的 720p 与 1080p 配同一单价，或只配置 720p 一档。某档位在模型价、分组通用视频价（`video_price_720p` 等）和渠道价里都查不到时，该分辨率的创建请求会被拒绝（403）。分组和渠道都没有该模型价格时，创建请求返回 403，避免按 0 元或其他模型的默认价计费。

### 9.6 错误与换号

| 情形 | 处理 |
| --- | --- |
| 401 / 402 / 403 / 429 / 503，或连接被拒绝、域名不存在 | 视为上游未受理，换号重试 |
| 其他 4xx | 原样返回客户端，不换号 |
| 5xx、超时、连接中断、2xx 但缺任务 ID | 结果未知：返回 502 `video_task_outcome_unknown`，不换号；客户端应带同一 `Idempotency-Key` 查询或重试 |
| 上游已建任务但网关无法写入任务映射 | 返回 502 `video_task_tracking_failed`，error 日志记录上游任务 ID 供人工核查 |
| 状态为 `task_outcome_unknown` | 后台结算持续重查，到跟踪时限仍未知则按未生成释放冻结、不计费 |

创建时客户端断开不会中断对上游的提交与任务映射写入，客户端可用同一 `Idempotency-Key` 取回任务。

### 9.7 代码位置

- `backend/internal/service/video_provider.go`：适配器接口与请求 / 状态类型。
- `backend/internal/service/video_provider_openai_videos.go`：`openai_videos` 适配器（请求构造、状态归一、错误分类）。
- `backend/internal/service/video_field_mapping.go`：别名归一、账号级请求 / 响应 / 状态值映射及其保存时校验。
- `backend/internal/service/muse_video.go`：请求解析、任务 ID、创建 / 查询 / 下载编排、统一响应。
- `backend/internal/handler/muse_video.go`：入口；复用 `handler/grok_media.go` 的鉴权、并发槽位、换号循环。计费由后台结算完成，见 [视频异步任务服务端结算](video-async-settlement.md)（#435）。
- `backend/internal/server/routes/gateway.go`：`/videos` 分流。
- `backend/internal/service/video_billing_resolution.go`：`NormalizeVideoBillingDurationSecondsWithMax`，按模型上限收敛时长，Grok 维持 15 秒。
- `backend/internal/service/openai_gateway_usage.go`：视频计费改为按 `VideoCount > 0` 判断。
