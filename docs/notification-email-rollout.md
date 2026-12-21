# 通知邮箱分批上线

## 第一批，存储与旧接口

按序执行 `260_notification_emails.sql`、`261_backfill_notification_emails.sql` 和 `262_notification_email_cutover.sql`。三次迁移各自提交。回填按用户 ID 锁定有旧记录的用户，和同时发生的旧版写入串行。大批量存量数据可能延长这部分用户的写等待，升级前应在一次性数据库评估耗时。

本批仍以 `users.balance_notify_extra_emails` 为已保存地址的写入源。触发器在同一事务更新 `user_notification_emails`，后者只存额外地址。仅 `signup_source='email'` 的用户默认主送登录邮箱。其他来源的同址邮箱保留已有状态，新增须主动验证。待确认申请不能用于投递。总开关、原有收件人选择和缓存读取路径保持不变。

按去空白、小写后的地址去重。重复项中至少一条已验证且启用才可投递。未验证的重复项不能让停用的已验证项恢复投递。超额时保留全部地址，允许管理已有记录，减少到上限以下才能新增。旧列里的未验证记录保留占位，新申请到期后不占位。所有新写入先锁用户，再校验主邮箱与名额。验证码沿用原有效期，链接有效期为 24 小时。两种申请按地址共享 60 秒间隔和 UTC 自然日五封上限，删除不重置限额。邮件发送失败仍计入限额。

旧 `/user/notify-email` 路径保持不变。新版只在数据库记录绑定用户、地址和申请 ID 的凭证摘要，错误次数与申请一起加锁更新。重发替换申请，移除和验证成功撤销申请。Redis 只承担发信限流，新版不读写旧的 `notify_verify:` 地址码。旧码一律需要重新申请。验证、移除和停用成功后按用户清理鉴权缓存。

### 切换步骤

1. 迁移 262 默认关闭新写入。旧实例写入照常同步。新实例处理通知邮箱变更会返回服务暂不可用，投递和其他资料修改不受影响。滚动升级时将通知邮箱管理流量留在旧实例，或暂停该组路由。
2. 停止向旧实例发送通知邮箱请求，排空旧请求并确认旧实例已退出。旧码由新版直接拒绝，无需扫描 Redis。确认三次迁移完成后，由运维单独执行一次切换语句。

```sql
UPDATE notification_email_cutover SET enabled = true
WHERE singleton AND NOT enabled RETURNING enabled;
```

3. 确认返回一行 `true` 后恢复新版管理流量。切换更新等待持有共享行锁的旧写事务提交。旧实例即使提前读过资料，切换后再整列回写也会被数据库拒绝。新版仅在持锁事务中使用 `SET LOCAL` 标记写入，不会污染连接池。
4. 回退应用时保留开关和触发器，暂停通知邮箱管理。旧版仍可读取和投递。不要直接重开旧整列写入，否则旧凭证和快照可能重新生效。恢复管理需重新部署支持新写入协议的版本。

## 第二批，管理和确认接口

本批复用第一批切换保护和已有 `settings` 表。滚动升级时仍执行上面的切换步骤。若写入已经启用，先暂停两组管理入口，排空旧写入实例，全部升级后再启用动态设置和链接。上一版实例仍按固定两条校验。配置的 HTTPS 前端基址必须将 `/api/v1/notification-emails/confirm` 的 GET 和 POST 原样转发到后端，不应重定向到登录、前端路由或分析服务。

以下路径统一以 `/api/v1` 开头，成功响应读取 `data`。管理端和用户端各自沿用原有鉴权。所有写入请求使用 JSON。

### 管理端

`GET /admin/settings/notification-email-limit` 读取 `{"limit":2}`。`PUT` 同路径提交并返回同一结构，必填整数 0～10，越界、缺失或类型错误返回 400。使用独立设置键 `notification_email_limit`，不要随整页设置回写。未设置时为 2，保存后新事务直接读数据库，无需重启。0 禁止增加地址，保留主送和已保存地址的投递、验证、停用与移除。调低上限后，新地址确认时还要有可用名额，按确认先后生效。

### 用户端

`GET /user/notification-emails` 只读当前用户的收件人和名额。示例响应的 `data` 如下。

```json
{
  "primary_email": "alice@example.com",
  "write_enabled": true,
  "limit": 2,
  "used": 2,
  "remaining": 0,
  "items": [
    {"email":"alerts@example.com","verified":true,"disabled":false,"saved":true,"pending":false},
    {"email":"team@example.com","verified":false,"disabled":false,"saved":false,"pending":true,"expires_at":"2027-01-01T12:00:00Z"}
  ]
}
```

- `primary_email` 为空表示没有默认主送地址。主送不占名额。`used` 是已保存和未过期申请的去重数量，可能超过 `limit`。`remaining` 最小为 0。`write_enabled=false` 时只读。没有剩余名额时禁止新增，仍可管理已有地址。
- `POST /user/notification-emails` 提交 `{"email":"team@example.com"}` 新增或重发。沿用验证码的每用户 10 分钟 5 次限制。两种方式重发都会替换原申请，失败只撤销本次申请。达到名额返回 400 和 `TOO_MANY_NOTIFY_EMAILS`，限频返回 429。
- `PUT /user/notification-emails` 提交 `{"email":"alerts@example.com","disabled":true}`，仅对 `saved=true` 的地址展示开关。`false` 恢复该地址，不改变通知总开关或其他订阅。`DELETE` 同路径提交 `{"email":"team@example.com"}`，同时移除待确认申请。
- 以上写入成功均返回 `{"success":true}`，随后刷新列表。待确认时按 `expires_at` 展示到期时间，到期再刷新。不把收件地址或凭证发送给分析服务。

### 收件人确认

`GET /notification-emails/confirm` 仅返回无第三方脚本的确认页。邮件中的 `request_id` 和 `token` 位于链接片段，页面读取后立即清除。只有收件人点击按钮，页面才向同路径公开 POST 提交这两个字段。不需要注册、登录或 Cookie。成功后清理对应用户的鉴权缓存。无效、过期、重放统一返回 400，服务不可用时返回 503。每 IP 每分钟最多 20 次，限流组件故障时拒绝请求。

## 第三批，切换读取

先比对旧收件人集合和新表投影。按地址投递前重新读取有效状态，沿用主邮箱规则并去重。确认全部写入端与缓存切换完成，且不再需要回退旧版本后，再单独评估移除兼容列和触发器。各批次均不自动开启任何订阅。
