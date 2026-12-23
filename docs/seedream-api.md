# Seedream 原生生图 API

以火山方舟（Ark）原生同步生图协议对外提供 Seedream 系列模型：客户端按 Ark 的 `POST /api/v3/images/generations` 调用，网关原样透传到 `volcengine` 平台账号，只改写 `model`。

> 一期范围：只支持 `volcengine` 账号直连 Ark 协议上游；以 OpenAI 生图协议提供 Seedream 的上游（`openai` 账号）与组合分组跨平台混池在二期接入。`data[].url` 当前原样透传上游签名链接（有效期以上游为准），建议客户端使用 `response_format: "b64_json"`。

## 配置

1. **账号**：账号管理 → 新建 → 选择 **Volcengine** 平台，只有 API Key 一种类型。
   - Base URL 必填，可填源站（`https://upstream.example.com`）、代理前缀，或完整的 `.../api/v3`，网关统一拼接为 `{base}/api/v3/images/generations`。
   - 按需配置模型映射：公开模型名 → 上游模型名 / 推理接入点。
   - 白名单模式下可点「同步上游模型」：网关用账号 API Key 先请求 `GET {base}/api/v3/models`；该路径返回 404/405 或响应不是 JSON（常见于只转发方舟媒体接口的第三方中转）时，改请求 OpenAI 兼容的 `GET {去掉 /api/v3 或 /v3 后的 base}/v1/models`。返回的模型全部合并，不按用途过滤；账号仍只承接下文所述的方舟原生入口，白名单中的文本模型不会经该账号调度。两个接口都不可用时直接报错，不会用已配置的白名单冒充上游结果。鉴权失败、限流或上游 5xx 不会再尝试第二个接口。新建账号时需先填好 Base URL 与 API Key。
   - `volcengine` 账号只服务方舟原生入口（本入口与 [Seedance 视频任务](seedance-api.md)），不会被 Chat / Responses / Messages 等文本入口选中。两类请求共用同一账号时共享并发与冷却，需要隔离时可分别建账号与分组。
2. **分组**：新建 `volcengine` 平台分组（或在组合分组中加入 `volcengine` 账号），新建 `volcengine` 分组默认已开启「允许当前分组生图」，可在分组表单的「图片生成计费」中关闭；组合分组需手动开启。
3. **定价**：在渠道定价（或分组模型定价）中为模型新增一条「图片」模式条目，并填写下方「按像素分档计价」。**未配置像素档位的模型，入口直接返回 403**，避免按 0 元或按尺寸档旧口径计费。

## 计费

```
费用 = max(0, 参考图张数 − 免费张数) × 参考图单价
     + Σ 每张普通输出 档位单价(该图像素总数)
     + Σ 每张拆层产物 拆层档位单价(该图像素总数)
实扣 = 费用 × 分组倍率（图片倍率）
```

| 配置项 | 说明 |
|---|---|
| 像素档位 `pixel_tiers` | `[{max_pixels, price, label}]`，按 `max_pixels` 严格递增；单张图片落入第一个 `max_pixels ≥ 宽×高` 的档。超过最后一档按最后一档计价并记告警。 |
| 拆层档位 `layer_pixel_tiers` | 拆层请求（`layer_decomposition: true`）的底图与每个图层按此表逐张落档；留空沿用像素档位。 |
| 参考图单价 `reference_price` | USD/张，按客户请求体 `image` 字段计数（字符串 = 1 张，数组 = 非空项数）。 |
| 免费张数 `reference_free_count` | 每次请求免费的参考图张数。 |

- **档位边界要按上游实际产出设置，不要按预设名的正方形边长设置。** 上游的 `1K`/`2K` 预设会按提示词选宽高比，产出像素数可能大于对应正方形：例如请求 `size: "2K"` 可能产出 `2816x1584`（约 446 万像素，超过 2048×2048 = 419 万）。若 2K 档 `max_pixels` 填 4194304，这类图会落入下一档多收钱。建议把每档上限设在该预设各宽高比产出的最大像素数之上（以上游文档为准）。余额预占按预设的正方形像素估算，可能略低于实扣。
- 单位均为 **USD/张**。人民币报价请按约定的固定汇率换算后填写；系统不做汇率换算，也不复用订阅支付的汇率配置。
- 约定：渠道价填公开原价换算后的美元价；**账号倍率**填上游折扣（决定进价）；**分组倍率**填对客折扣（决定售价）。
- 输出尺寸取上游响应 `data[].size`；缺失时依次退回请求 `size`（`1K`/`1.5K`/`2K`/`3K`/`4K` 预设或 `宽x高`）、默认 2048×2048，并在使用记录 `image_size_source` 标为 `input` / `default`。
- 只对带 `url` 或 `b64_json` 的 `data[]` 项计费；上游返回 200 但没有任何图片时整单不计费（含参考图费），部分成功按实际返回张数计。
- 使用记录：`image_count` 为实际张数，`image_size` 按实际像素粗分为 `1K`（≤ 1.5×1024²）/ `2K`（≤ 1.5×2048²）/ `4K`，多张取最高档（受库约束，不写自定义档位名称），`image_size_breakdown` 为各档张数（拆层产物的键带 `layer:` 前缀），`image_reference_count` 为参考图张数，`image_mode = layer` 标记拆层请求；参考图费与输出费分别写入 `image_input_cost` / `image_output_cost`。
- 余额预检：按「参考图费 + 1 张请求尺寸档输出费」预占（拆层也只按 1 张估算），不足时拒绝。

## 调用

```bash
curl "$SUB2API_BASE_URL/api/v3/images/generations" \
  -H "Authorization: Bearer $SUB2API_KEY" \
  -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: 3f1c2a9e-0000-4000-8000-000000000001' \
  --max-time 600 \
  -d '{
    "model": "seedream-public",
    "prompt": "一只在窗边晒太阳的橘猫",
    "image": ["https://example.com/ref-1.png"],
    "size": "2K",
    "response_format": "b64_json"
  }'
```

- 亦支持 `/v3/images/generations` 别名；**不挂** `/v1` 与无前缀路径，`/v1/images/generations` 仍是 OpenAI 生图入口。
- 请求体除 `model` 外原样转发（包括 `layer_decomposition`、`layer_decomposition_options`、`watermark` 等上游新增字段）；响应保持上游原生格式，`model` 改回客户请求的模型名。
- `Idempotency-Key` 原样透传上游。
- 一期只支持同步出图：请求体带 `"stream": true` 时直接返回 400（流式响应无法按 `data[]` 计张）。

## 超时与换号

- 上游同步出图耗时十几秒到数分钟。等待上游响应头的超时由 `gateway.seedream_response_header_timeout` 控制（默认 600 秒，取值 0 或 360–3600）。客户端超时同样需 ≥ 360 秒。
- **两跳部署**（前一跳的 `volcengine` 账号指向后一跳网关）时，前一跳的该超时必须大于后一跳。
- 只在请求尚未写出（连接失败等）或上游明确拒绝（401 / 403 / 429）时换号。请求写出后的超时、读响应失败与 5xx 原样返回、不换号，避免上游已出图却重复扣费；400 / 413 等参数错误原样透传。
