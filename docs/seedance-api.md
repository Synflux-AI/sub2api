# Seedance 原生 API

支持火山方舟 Ark 的异步视频任务协议，无需把 `content[]` 转换成 OpenAI `messages` 或 Grok `prompt`。

## 配置

1. 创建 **Volcengine Ark**（`volcengine`）平台的 **API Key** 账号，填写 Ark API Key，Base URL 使用 `https://ark.cn-beijing.volces.com/api/v3`。兼容服务可填写自己的 `/api/v3` 或 `/v3` Base URL。`volcengine` 平台即表示方舟上游，无需勾选端点能力；同一账号也可承接 Seedream 生图（见 [Seedream 原生生图 API](seedream-api.md)），但不会被文本入口选中。
2. OpenAI 平台账号不再承接 Seedance：即使历史凭证里带有 `seedance` 端点能力，也不会被选中。
3. 将账号加入 `volcengine` 分组，在分组新建 / 编辑表单的「视频生成计费」中勾选「允许当前分组生视频」（`allow_video_generation`，默认关闭，未开启时创建任务返回 403）；组合分组也可路由到这些账号，同样在该处开启。Seedance 入口拒绝其他平台的分组（403）。
4. 配置模型映射，例如将公开模型名 `seedance-video` 映射到实际 `doubao-seedance-*` 模型、`ep-*` 推理接入点或兼容上游的模型名。`volcengine` 账号的默认可用模型列表（账号可用模型、分组模型列表候选）只含 Seedream，建议通过映射显式声明 Seedance 的公开模型名，便于在模型列表中展示。
5. 配置价格，二选一（见下文「计费口径」）：按秒在分组 `video_model_prices` 中为公开模型名配置分辨率单价；按 token 配置该模型的输出 token 价格。

## 调用

```bash
curl "$SUB2API_BASE_URL/api/v3/contents/generations/tasks" \
  -H "Authorization: Bearer $SUB2API_KEY" \
  -H 'Content-Type: application/json' \
  -d '{
    "model": "seedance-video",
    "content": [{"type": "text", "text": "海浪轻轻拍打沙滩"}],
    "duration": 5,
    "resolution": "720p",
    "ratio": "16:9",
    "generate_audio": true
  }'

# 使用创建响应中的原生 id 查询，直至 succeeded / failed / cancelled 等终态。
curl "$SUB2API_BASE_URL/api/v3/contents/generations/tasks/$TASK_ID" \
  -H "Authorization: Bearer $SUB2API_KEY"

curl -X DELETE "$SUB2API_BASE_URL/api/v3/contents/generations/tasks/$TASK_ID" \
  -H "Authorization: Bearer $SUB2API_KEY"
```

# 任务成功后下载成片（需要 API Key；支持 Range）。
curl -L "$SUB2API_BASE_URL/api/v3/contents/generations/tasks/$TASK_ID/content" \
  -H "Authorization: Bearer $SUB2API_KEY" -o output.mp4
```

亦支持 `/v3`、`/v1` 和无版本前缀别名。Ark SDK 的 Base URL 可改为 `$SUB2API_BASE_URL/api/v3`。文本、图片、视频、音频内容、角色及扩展参数原样传递，仅按账号配置改写模型名。客户端请求头 `Idempotency-Key` 会在创建与删除时转发给上游。

## 响应改写与成片代理

查询响应保持 Ark 原生结构，但不暴露上游信息：

- `content.video_url` 改写为本站地址 `<本站>/<前缀>/contents/generations/tasks/{task_id}/content`，前缀沿用客户端请求时使用的 `/api/v3`、`/v3`、`/v1` 或无前缀；`content` 中其他上游链接（如尾帧图）被移除。
- `model` 回写为客户端请求时使用的模型名。
- 下载地址需要 API Key 鉴权，只有创建任务的同一用户、API Key、分组可以访问。网关先用绑定账号向上游确认任务已 `succeeded`（并据此结算），再用上游签名地址拉取成片流式转发，不携带账号凭据，不跟随第二次跳转。任务未成功返回 409 `video_not_ready`；上游链接失效或下载失败返回 502 `video_content_unavailable`，不透传上游错误内容，客户端可稍后重试。
- 成片流量经过网关，请按视频体量评估带宽；上游签名地址通常约 24 小时有效，过期后网关会在下次下载时重新查询获取新地址。

## 任务与计费

- 查询和删除只能访问同一用户、同一 API Key、同一分组创建的任务，并始终使用原提交账号；不会转到其他账号查询。
### 计费口径

计费口径按模型价格配置自动选择，并在创建任务时写入任务快照；之后修改价格配置不会改变已提交任务的口径。

| 条件 | 口径 | 计费 |
| --- | --- | --- |
| 渠道定价为 `video` 模式，或分组 `video_model_prices` 为该模型配置了任一分辨率单价 | 按秒 | 秒数 × 分辨率单价 × 倍率 |
| 其他（含渠道定价为 `token` 模式；仅配置了分组通用视频价 `video_price_*` 不切换口径） | 按 token | `usage.completion_tokens` × 输出 token 单价 |

按秒计费时，创建请求在本地额外校验：

- `duration` 必须是 1～3600 的整数秒；不传按 5 秒。不支持 `-1`（自动时长），返回 400。
- `resolution` 只支持 `480p` / `720p` / `1080p`（大小写不限）；不传时普通任务按 720p、`draft: true` 样片按 480p、`draft_task` 成片按 1080p。
- 对应分辨率在分组模型价、分组通用视频价、渠道价中都查不到时返回 403，不会提交到上游。
- `draft_task` 成片继承样片时长：读取同一 API Key 下样片任务的记录，找不到时返回 400，需重新生成样片。样片与成片分别计费。
- 创建时按「请求时长 × 单价」冻结余额（订阅计费分组不冻结），余额不足返回 403，不提交到上游。
- 结算时秒数与分辨率优先取上游查询响应中的 `duration` / `resolution`，缺失时用创建快照。

按 token 计费时，该模型必须有可用的输出 token 单价，否则创建返回 403。创建时按 `宽 × 高 × 24 帧 × 秒数 / 1024 × 1.5` 估算 tokens 上界冻结余额（分辨率与时长取请求值，缺省 720p、5 秒，自动时长按 12 秒），结算按上游返回的 `usage.completion_tokens`。成功但一直未返回 `usage` 的任务在跟踪时限内重查，到期按未生成释放冻结、不计费；这种上游请改用按秒计费。

### 结算与去重

- 计费由服务端后台结算任务完成，与客户端是否查询、下载或中途断开无关，详见 [视频异步任务服务端结算](video-async-settlement.md)。
- 创建时冻结单价与余额；后台定时查询上游，确认 `succeeded` 后按冻结单价结算一次并释放冻结（多退少补），`failed` / `cancelled` / `expired` 直接释放冻结不扣费。查询与下载只代理上游，不参与计费。
- 任务记录持久化在数据库中，不依赖 Redis 有效期；查询与下载始终使用原提交账号，上游任务记录过期后上游查询会失败。
- 跟踪时限（默认 24 小时）内仍无法确认结果的任务，按未生成释放冻结、不扣费。
- `DELETE`：先查询一次上游状态，已成功的任务先进入结算再转发删除，避免删除后漏收；未结束的任务上游确认取消后释放冻结。
- 不开放上游的任务列表接口，防止共享账号的任务泄露给其他用户。
- 异步创建的上游错误不自动重试，以免重复创建付费任务。

协议依据：[火山官方 Go SDK](https://github.com/volcengine/volcengine-go-sdk/blob/master/service/arkruntime/model/content_generation.go)、[创建任务文档](https://www.volcengine.com/docs/82379/1520757)、[查询任务文档](https://www.volcengine.com/docs/82379/1521309)。
