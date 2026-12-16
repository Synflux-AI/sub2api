# 通知邮箱确认网页模板

沿用管理端鉴权和标准响应封装。基础路径为 `/api/v1/admin/settings/confirmation-page/:locale`，语言支持 `zh` 和 `en`。公开页按浏览器 Accept-Language 选择中英文，缺少请求头时使用中文。每次打开都读取当前配置，缺失、损坏或读取失败时使用内置模板。

| 方法 | 相对路径 | 请求体 | 成功响应中的 data |
| --- | --- | --- | --- |
| GET | 基础路径 | 无 | 当前语言完整模板 |
| PUT | 基础路径 | 完整模板 | 已保存模板 |
| POST | /preview/:state | 完整模板 | 包含 html 字符串的对象 |
| POST | /restore-official | 无 | 当前语言默认模板 |

独立控制台可先 GET，将 data 作为草稿。修改状态后将整份草稿作为 JSON 发送给预览或保存接口。单次保存替换当前语言的四个状态，最后一次写入生效。恢复默认删除该语言的覆盖配置。现有系统设置和邀请邮件模板独立保存。

```json
{
  "confirm": {"title":"确认通知邮箱","body":"是否接收账户通知？","hint":"","button":"确认接收","layout":"left","style":"card"},
  "success": {"title":"已确认","body":"此邮箱将接收账户通知。","hint":"","button":"","layout":"center","style":"plain"},
  "expired": {"title":"邀请已失效","body":"请联系邀请人重新发送。","hint":"","button":"","layout":"left","style":"card"},
  "retry": {"title":"暂时无法确认","body":"请稍后重试。","hint":"","button":"重试","layout":"left","style":"card"}
}
```

state 取上述四个键之一。title 和 body 必填，上限分别为 100 和 600 个字符。hint 最多 300 个字符。confirm 和 retry 的 button 必填，最多 48 个字符，其余状态留空。layout 支持 left、center，style 支持 card、plain。请求体上限为 32 KiB，参数无效返回 HTTP 400。

文案按纯文本展示。预览复用实例站名、字标、Logo 和主色，返回静态 HTML。使用 `<iframe sandbox="" referrerpolicy="no-referrer">` 的 srcdoc 展示，站内相对图片路径基于控制台所在域名解析。预览无需邀请链接或收件人信息。
