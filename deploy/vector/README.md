# Vector → OpenObserve 业务事件管道

对应 issue #104。「使用明细」和「错误请求」原先只落 Postgres，OO 侧完全查不到（例如按
`user_agent` 检索），因为 Vector 只采集容器 stdout。本目录把配置纳入仓库，并新增两条独立
stream。

`vector.yaml` 是三台生产机 `/opt/vector/vector.yaml` 的实际内容（2026-07-29 抄录时三台
byte 级一致，sha256 `fd6093ad5bd521c85683298aa5e7a3df3a79665040a1d16c7389fe429002448d`）
加上 #104 的改动，新增部分用 `#104` 注释标出。OO 地址、凭据与主机标签都在各机
`/opt/vector/.env`（`OO_ENDPOINT` / `OO_USER` / `OO_TOKEN` / `OO_HOST_LABEL`），不入仓库。

> 仓库里的 sink `uri` 由 `${OO_ENDPOINT}` 拼出，与各机现行文件里写死的地址不同。下次部署前先在每台机的
> `/opt/vector/.env` 补上 `OO_ENDPOINT=https://<oo-host>`（与现行 `uri` 的主机一致，不带末尾 `/`）。
> 变量缺失时 Vector 会把它替换成空串，`vector validate` 发现不了（0.57 实测），所以部署前要显式检查，见「部署顺序」。

## 数据流

```
app (stdout：普通日志是 zap console 格式，业务事件是整行 JSON)
  → Docker json-file driver
    → Vector docker_logs source（include_containers 白名单 + multiline）
      → remap parse（JSON 分支 / console 分支）
        → route（按 event_kind）
          ├─ usage_log   → default/usage_logs
          ├─ error_log   → default/error_logs
          └─ _unmatched  → default/sub2api（原有应用日志流）
```

应用本身不与 OO 通信，只多打一行 stdout 日志。

## 为什么必须同时改 multiline 和 remap

生产的 `log.format` 是 **console**，不是 json。原配置里：

- `multiline.start_pattern` 只匹配 `^\d{4}-\d{2}-\d{2}T...`，配合 `mode: halt_before`，
  **不匹配的行会被当作续行追加到上一条消息**（这是 Go stack trace 能被聚合的原因）。业务事件
  以 `{"level":...` 开头，若不放宽这个正则，每条事件都会被静默粘到前一条日志尾部，两条一起坏掉。
- `remap parse` 按 `split(head, "\t")` 解析 `ts \t LEVEL \t [logger \t] caller \t msg \t {json}`，
  只 merge **行尾那段** JSON。整行纯 JSON 切出来 `n == 1`，进不了 `if n >= 4`，结果
  `.level="unknown"`、整行落进 `.message`，**`event_kind` 不会成为顶层字段**，route 永远匹配不到。

所以 #104 的 Vector 改动是三处，缺一不可：放宽 `start_pattern`/`condition_pattern`、给 remap
加 JSON 分支、加 `business_route` 并把原 `oo` sink 的 inputs 改成 `_unmatched`。

另外 `del(.stream)` 删的是 docker_logs 的 stdout/stderr 元字段，而业务事件里的 `stream`
（bool，是否流式请求）在其后的 merge 才写入 —— 这两步顺序不能调换。

## 语义边界

Postgres 是唯一主存储。这两条 stream 是 **best-effort 可观测投影，不是事务一致副本**：

- 事件在记录交给写入路径时同步打印，不进数据库事务，也不等落库确认；
- 因此 OO 中可能存在最终未落库的事件（唯一键冲突、队列满被丢弃、批量写失败）；
- 反之，`observability.business_events.enabled` 关闭期间落库的记录在 OO 里没有对应事件。

**不要用这两条 stream 做对账或计费聚合。** 计数时按 id 字段去重，权威数据查 Postgres。

## 事件 envelope

| 字段 | 说明 |
|---|---|
| `event_kind` | `usage_log` / `error_log`，Vector 按此精确路由 |
| `event_schema_version` | 当前为 `1` |
| `event_emitted_at` | emitter 产生事件的 UTC 时间（RFC3339Nano） |
| `db_created_at` | 对应 DB 记录的 `created_at` |
| `trace_id` | 入站链路 trace id（`X-Trace-Id`，缺失时以 request_id 兜底） |
| `request_id` | 本地 request-scoped request id |
| `client_request_id` | 客户端请求关联 id |
| `ops_system_log_skip` | 固定 `true`，防止事件回流进 `ops_system_logs` |

后台写入路径（live settlement、batch image）没有入站链路，`trace_id` 等字段会缺失而不是
输出空串 —— 每个字段在整条 stream 里保持单一类型。这类记录仍保留自身稳定的业务关联 ID
（`usage_request_id`，如 live 会话的 call hash）。

事件不含重复 JSON key：payload 中与 envelope 同名的字段会被丢弃，envelope 优先。

### usage 事件的 `usage_request_id`

`usage_logs.request_id` 实际是**计费/幂等键**（常见值 `client:...` / `local:...`），与链路语义的
`request_id` 不是一回事。因此它在事件里叫 `usage_request_id`，envelope 的 `request_id` 保持
链路语义。error 事件的 `ops_error_logs.request_id` 则与 envelope 同源（handler 直接从请求
上下文取），不再重复输出。

`db_id` 只在记录已有 ID 时出现。usage 的 best-effort 路径在写库前就投影，所以通常没有
`db_id` —— 不伪造。

## 不会出现在 OO 中的字段

error 事件默认 **不输出** 任何响应/请求正文：

- `error_body`
- `upstream_error_message` / `upstream_error_detail`
- `upstream_errors[]`（含 `upstream_response_body`）
- 任何 request / prompt / body / header 原文

应用侧的 sanitizer 只去除凭据，不去除 prompt、用户输入或 PII，所以「已经 sanitize」不等于
可以跨存储复制正文。若以后确需正文，另开 issue：独立高权限 stream + 更短留存 + 单独开关。

API Key 只输出 `api_key_id` 与已有的 8 位脱敏前缀，不输出明文。UA 沿用入口的合法 UTF-8
归一化与 512 bytes 上限。

usage 事件以 `usage_logs` 的 57 个持久化列为基线，两个字段刻意不投影：

- `image_size_breakdown`：per-size 计数的 map，是明细 blob 不是检索维度，投影成嵌套对象会
  让该字段的形状逐条不同；
- `UsageLog` 上的 `MediaType`：根本不是 `usage_logs` 的列。

`UsageLog` 的关联对象（User / APIKey / Account / Group / Subscription）一律不展开，否则会把
邮箱和 key material 带进 stream。两侧的字段集合都有 schema 测试锁定，新增 DB 列不会自动
泄露到 OO。

## OO stream 设置

两条新 stream 各自独立设置 retention。建议索引字段（`user_agent` **不**建索引，它基数高且
只用于点查）：

- `usage_logs`：`model`、`requested_model`、`upstream_model`、`account_id`、`user_id`、
  `api_key_id`、`group_id`
- `error_logs`：`model`、`status_code`、`account_id`、`user_id`、`api_key_id`、`error_type`、
  `error_phase`

## 部署顺序

必须先改 Vector，再发应用 —— 反过来会让业务事件在新 sink 存在之前落进 `default/sub2api`。
本仓库的 `vector.yaml` 已经是改好的完整版本，部署时先与目标机现状 diff 再覆盖：

```bash
# 前置检查：OO_ENDPOINT 必须是 https://<host>，不能为空、不能带末尾 /；不满足时以非零退出码终止，后面的命令不要再执行。
ssh root@<HOST> 'grep -Eq "^OO_ENDPOINT=https://[^/[:space:]]+$" /opt/vector/.env' \
  || { echo "<HOST>: OO_ENDPOINT 缺失或格式不对，先修好 /opt/vector/.env" >&2; exit 1; }
scp deploy/vector/vector.yaml root@<HOST>:/tmp/vector-new.yaml
ssh root@<HOST> 'diff -u /opt/vector/vector.yaml /tmp/vector-new.yaml'
```

1. 三台机各自 diff 确认只有 `#104` 标注的改动，然后校验语法与 VRL —— 用一次性容器，不影响
   运行中的实例：

   ```bash
   ssh root@<HOST> 'docker run --rm \
     -v /tmp/vector-new.yaml:/etc/vector/candidate.yaml:ro \
     --env-file /opt/vector/.env \
     timberio/vector:0.57.0-alpine validate --no-environment /etc/vector/candidate.yaml'
   ```

   替换后重载 Vector，确认 `default/sub2api` 仍在正常 ingest、`level` 不是 `unknown`、
   stack trace 仍能聚合进 `stack_trace` 字段。
2. 在 OO 侧创建两条 stream 的 retention 与 index_fields。
3. 发布应用。`observability.business_events.enabled` 默认 `false`，此时行为与发布前一致。
4. 逐节点开启开关（配置或 `OBSERVABILITY_BUSINESS_EVENTS_ENABLED=true`），每台观察：
   - Docker 日志文件增长与轮转是否仍在预期内；
   - OO 两条新 stream 的 ingest 是否出现；
   - `default/sub2api` 是否**没有**混入 `event_kind` 事件；
   - 业务请求延迟、usage/error DB 写入吞吐无回归。
5. 三节点稳定后再调大 retention。

### 已完成的离线验证（2026-07-29）

用 `timberio/vector:0.57.0-alpine` 一次性容器，对**生产那份 remap** 做过：

- `vector validate --no-environment`：配置与 VRL 编译通过；
- `vector vrl` 灌入一条真实 emitter 输出的事件行：`event_kind` 成为顶层字段，
  `user_agent` / `model` / `status_code` / `trace_id` 均提升，`stream=true` 在 `del(.stream)`
  之后存活，`_timestamp` 取自事件自带时间，共 44 字段；
- 同一次灌入一条 zap console 行：`component=http.access`、`message`、`_timestamp` 与改动前
  一致，console 分支无回归；
- multiline 正则：JSON 行与 console 行都开启新消息，stack trace 续行不开启。

## 验收查询

开启后在 OO 上确认：

- `error_logs` 可按 `user_agent`、`model`、`account_id`、`status_code`、`error_type`、
  `trace_id` 查询；
- 选一组固定测试请求，用 `trace_id` 关联 OO 事件与 Postgres 行，核对字段值与 null/类型语义；
- `default/sub2api` 中 `event_kind` 存在的文档数为 0。

## 一致性检查

三台机器的配置必须一致（改动前后都应三台同值）：

```bash
for h in <HOST_A> <HOST_B> <HOST_C>; do
  ssh root@$h 'sha256sum /opt/vector/vector.yaml'
done
```

`/opt/vector/.env` 的 `OO_HOST_LABEL` 三台**不同**，每台一个主机标签；三台都往同一个 OO 实例（`OO_ENDPOINT`，形如
`https://<oo-host>`，不带末尾 `/`）打，靠 `.host` 区分。本仓库是公开仓库，主机 IP、主机标签与 OO 地址都只写在各机 `.env` 和内部运维文档里。

## 容量

error 事件量级与 `ops_error_logs` 写入量一致；usage 事件（PR2）预计使 OO 的文档数增加约 15%。上线后除文档数外还要测量单条事件 bytes 的
P50/P95/P99、每日 ingest bytes、retention 后总存储，以及 256MB disk buffer 能承受的 OO
中断时长。

注意 Vector 的 buffer 与重试只保护**已经被 Vector 接收**的事件。应用侧的写入是同步的
stdout 写，与请求日志同一类，不设队列也不做关闭时 flush。

## 请求/响应体留存：`payload-capture.yaml`（Issue #352）

与上面的 OO 管道无关的第二条管道：应用把网关请求/响应体异步追加到 spool 目录
`/app/payload-spool/payloads-<identity>-<yyyymmddTHH>-<seq>.ndjson`（文件 `0600`，属主是镜像内
`sub2api` 用户 uid 1000），Vector 读取后写入 ClickHouse `request_payloads` 表。应用不持有
ClickHouse 凭据，也不连 ClickHouse。

```
app writer ──> /app/payload-spool/*.ndjson（独立 volume）
                 → Vector file source（max_line_bytes 25314304，首行 checksum 指纹）
                   → remap（校验 v == 1，只保留 17 列）
                     → clickhouse sink（gzip，ack 后才推进 checkpoint）
                       → <db>.request_payloads（行级 TTL）
```

`payload-capture.yaml` 是独立文件，组件名都带 `payload_` 前缀：

- **推荐**单独起一个 Vector 进程：`vector --config /etc/vector/payload-capture.yaml`。本文件依赖环境
  变量替换开关（见下），合并进同一进程时，开关漏配或任一变量出错会让整个进程起不来，现有 OO 管道
  也一起停掉；分开运行则两条管道互不影响，也可以各自重启、各自设置 `data_dir`。
- 技术上也能与 `vector.yaml` 合并进同一进程：`vector --config vector.yaml --config payload-capture.yaml`。

### 环境变量

不入仓库，写在各机 Vector 的 `.env`：

| 变量 | 说明 |
|---|---|
| `CH_ENDPOINT` | ClickHouse HTTP(S) 地址，形如 `https://clickhouse.example.com:8443`，不带末尾 `/` |
| `CH_PAYLOAD_DB` | `request_payloads` 所在库 |
| `CH_PAYLOAD_WRITER_USER` / `CH_PAYLOAD_WRITER_PASSWORD` | 只有该表 `INSERT` 权限的独立账号 |

**必须开启环境变量替换。** 自 Vector 0.57.0 起配置文件里的 `${VAR}` 默认**不替换**（上游文档
`docs/reference/environment_variables`：“the default changed in v0.57.0”），要设
`VECTOR_DANGEROUSLY_ALLOW_ENV_VAR_INTERPOLATION=true` 或加 `--dangerously-allow-env-var-interpolation`。
0.57.0 实测（变量本身都已在容器环境里）：

- 不开时，本文件在 `vector validate` 与启动阶段都失败：
  `Configuration error. error=invalid uri character in sinks.payload_clickhouse`；
- 开启后 validate 通过、可正常写入；
- 对照：`http` sink 的 `uri: "${X}/..."` 不开时 `vector validate` **照样通过**，启动后每个请求报
  `Failed to build request. error=invalid uri character` 并直接丢弃（不重试）。

> 上文 OO 管道一节写的「变量缺失时替换成空串、validate 发现不了」与此实测不符（不开替换时字面量
> `${OO_ENDPOINT}` 原样保留），运维请确认各机 Vector 的启动参数是否带了上述开关。

开启替换后，变量缺失会被替换成空串，部署前仍要显式检查。

### 运行要求

- **读权限**：spool 文件是 `0600`，Vector 必须以 uid 1000（`user: "1000:1000"`）或 root 运行。
- **写权限**：spool volume 必须**读写**挂给 Vector（`remove_after_secs` 要删文件），目录属主
  uid 1000（应用容器的 entrypoint 以 root 启动时会 chown 已挂载的 `/app/payload-spool`）。
- **checkpoint**：写在 Vector 全局 `data_dir`（默认 `/var/lib/vector`）的 `payload_spool/` 下。
  该目录必须持久化且对运行 uid 可写；以 uid 1000 运行时需要单独 volume 并 chown 给 1000，
  否则 `vector validate`（不带 `--no-environment`）也会因无法创建 `validate_tmp` 失败。
  checkpoint 丢失会把尚未删除的文件从头重读，产生重复行（按 `request_id` 去重即可）。
- **`max_line_bytes: 25314304`**：必须 ≥ `payloadspool.MaxLineBytes`（16 MiB 请求 + 8 MiB 响应 + 16 KiB
  固定字段 + 129 KiB 头部，见下文「请求头与响应头」）。
  Vector 默认 100 KiB，超长行会被直接丢弃；放宽应用侧上限时两边同步改。
- **指纹 `strategy: checksum`（`lines: 1`、`ignored_header_bytes: 0`）**，不用 `device_and_inode`。
  以 v0.57.0 源码为准：文件被删除后 checkpoint 只是标记删除时间，60 s 后才清理
  （`lib/file-source-common/src/checkpointer.rs` 的 `remove_expired`）；而开启 ack 时，删除后才到的
  ack 会调用 `update` 清掉这个删除标记，该 checkpoint 就永久留下。之后新建的 spool 文件若复用同一
  `(dev, inode)`，Vector 会从旧 offset 读起，开头的行被静默跳过。首行校验和不受 inode 复用影响：
  应用写的每行都以 `{"v":1,"trace_id":"…","request_id":"…","created_at":"…"` 开头，不同文件的首行
  实际上不会相同；应用从不重命名 spool 文件，checksum 也不需要跟踪改名。代价是每次扫描都要读首行
  （最多 `max_line_bytes`）计算校验和，文件少且首行在页缓存里，开销可忽略。
- **磁盘 buffer 单条记录上限**：0.57 固定为 128 MiB（`lib/vector-buffers/src/variants/disk_v2/common.rs`
  的 `DEFAULT_MAX_RECORD_SIZE`，配置里没有对应选项），单行上限约 16.8 MB，冒烟实测最大行与 8 条最大行
  连续写入（共 134 MB）都能在 ClickHouse 停机、Vector 重启后从磁盘 buffer 完整重放。
- **sink buffer**：`type: disk`、`max_size: 536870912`（约 512 MiB 磁盘，位于 `data_dir/buffer/`）、
  `when_full: block`；buffer 写满后才反压 file source。它不是 Vector 的整体内存上限：内存里仍有
  攒批中的 batch（最多 `batch.max_bytes` 32 MiB）以及解析时的副本（单条事件最大约 16 MiB，
  `.message` 原文与 parse_json 结果同时存在）。
- **行版本**：`v != 1` 的行被 remap 丢弃并打限频 warn 日志
  （`payload-capture: unsupported line version, dropped`）；行格式升级时先改 Vector 再发应用。

### 读完即删：`remove_after_secs: 3600`

默认开启。应用每逢 UTC 整点换新文件，同一小时内单文件超过轮转大小也换新文件；任何两次写入
间隔 ≥ 3600s 必然跨过整点，下一次写入一定落到新文件，所以空闲 ≥ 1h 的文件不会再被追加，
删除它不会丢写入。应用自身的 `payload_capture_spool_max_age_hours`（默认 24）与
`payload_capture_spool_max_total_bytes` 仍作为 Vector 从没读到的文件的兜底清理。

**删除不等 ClickHouse 确认。** 以 Vector v0.57.0 源码为准（`lib/file-source/src/file_server.rs`）：
读到 EOF 且 `last_read_success().elapsed() >= remove_after` 即 `remove_file`，与
`acknowledgements` 无关；ack 只决定 checkpoint 是否推进（`src/sources/file.rs`，
`BatchStatus::Delivered` 才 `checkpoints.update`）。因此：

**文件一旦被删除，从中读出但 ClickHouse 尚未确认的事件只存在于 Vector 的 sink buffer 里。**
流量低时这很常见：几条事件读完后文件空闲 1h 被删，事件可能仍在 buffer 中等待重试。因此 sink 用磁盘
buffer（见上），并要求 `data_dir` 持久化、对运行 uid 可写：

- ClickHouse 不可用期间文件被删、随后 Vector 重启：事件从磁盘 buffer 重放，恢复后照常写入
  （冒烟实测；改用内存 buffer 时同一场景的行会丢失，也实测过）；
- **仍会丢的情况**：ClickHouse 以不可重试的错误拒绝写入（库表/权限/schema 不对），或磁盘 buffer
  所在的 `data_dir` 丢失/未持久化。

要进一步用磁盘换可靠性，就调大 `remove_after_secs` 或删掉该项，完全交给应用侧按年龄/总量清理。

### ClickHouse 建表与授权

Schema 由分析服务仓库维护，下面仅供对齐（与 Issue #352 一致）：

```sql
CREATE TABLE IF NOT EXISTS <db>.request_payloads (
  trace_id            String,
  request_id          String,
  created_at          DateTime64(3, 'UTC') CODEC(Delta, ZSTD(1)),
  method              LowCardinality(String),
  path                LowCardinality(String),
  status              UInt16,
  stream              Bool,
  request_body        String CODEC(ZSTD(6)),
  request_body_bytes  UInt32,
  request_truncated   Bool,
  response_body       String CODEC(ZSTD(6)),
  response_body_bytes UInt32,
  response_truncated  Bool,
  retention_days      UInt16,
  request_headers           String DEFAULT '' CODEC(ZSTD(6)),
  response_headers          String DEFAULT '' CODEC(ZSTD(6)),
  upstream_response_headers String DEFAULT '' CODEC(ZSTD(6))
) ENGINE = MergeTree
PARTITION BY toDate(created_at)
ORDER BY (trace_id, created_at)
TTL toDateTime(created_at) + toIntervalDay(retention_days)
SETTINGS ttl_only_drop_parts = 1, index_granularity = 256;

CREATE USER IF NOT EXISTS <writer_user> IDENTIFIED BY '<password>';
GRANT INSERT ON <db>.request_payloads TO <writer_user>;

-- 已有的表补三列（#384）
ALTER TABLE <db>.request_payloads ADD COLUMN IF NOT EXISTS request_headers String DEFAULT '' CODEC(ZSTD(6));
ALTER TABLE <db>.request_payloads ADD COLUMN IF NOT EXISTS response_headers String DEFAULT '' CODEC(ZSTD(6));
ALTER TABLE <db>.request_payloads ADD COLUMN IF NOT EXISTS upstream_response_headers String DEFAULT '' CODEC(ZSTD(6));
```

- 留存是**行级** TTL：每行带写入时的 `payload_capture_retention_days` 快照（默认 7，可配 1~90）。
  修改配置只影响之后写入的行，缩短不回溯，旧行需在分析库手动清理。
- 只读查询账号单独授权；现有分析查询账号不授予该表读权限。
- sink 用 `date_time_best_effort: true` 写入 `created_at`（RFC3339 带毫秒与 `Z`）。

### 请求头与响应头（Issue #384）

`payload_capture_headers_enabled`（默认 `true`）开启时，命中采样的请求在同一行里多写三个**可选**
字段，值都是已脱敏的 JSON 文本，以字符串形式写入；未采集时字段整个省略，行版本仍是 `v: 1`：

| 字段 | 内容 | 上限（JSON 文本） |
|---|---|---|
| `request_headers` | 客户端原始入站请求头（进入 handler 前取，不是改写后的出站头） | 16 KiB |
| `response_headers` | 返回给客户端的响应头 | 16 KiB |
| `upstream_response_headers` | 每次上游尝试一条：`[{"attempt":1,"account_id":12,"status":429,"headers":{...}}]`，最多 8 条、丢最早的 | 32 KiB（单条 headers 8 KiB） |

- 头对象形如 `{"anthropic-beta":["a,b"],"x-api-key":["[REDACTED]"]}`：名字小写、按字母序、保留多值。
  单个值超过 1 KiB 截断并以 `...[truncated]` 结尾；超出上限时按字母序保留前面的头，并追加
  `"_dropped_headers":["N"]`。
- **脱敏在应用内、写 spool 之前完成**，spool 文件、Vector、ClickHouse 里都没有明文。命中规则的值替换为
  `[REDACTED]`，不保留任何前缀：精确名 `authorization`、`proxy-authorization`、`cookie`、`set-cookie`、
  `x-api-key`、`api-key`、`x-goog-api-key`、`anthropic-api-key`、`openai-api-key`；以及按 `-`/`_` 切分后
  任一段是 `key`、`apikey`、`token`、`secret`、`password`、`passwd`、`credential(s)`、`session`、`auth`、
  `authorization`、`cookie`，或某段以 `key`/`token` 结尾（如 `x-accesstoken`）。只按整段匹配，
  `x-ratelimit-remaining-tokens` 这类限流头保留。管理员可在 `payload_capture_redact_headers` 补充精确头名。
- 上游响应头在转发层的上游收口记录（`timedGatewayUpstreamDoWithTLS`、`timedUpstreamDo`、
  `timedDoOpenAIUpstream`，以及 OpenAI 主转发 / 透传 / images / Grok 等内联计时的出口）。没拿到响应的尝试
  （网络错误、超时）不记录。count_tokens、模型列表、用量查询等不经过这些出口的路径不采集上游头。
- 单行上限因此增加 `MaxHeaderFieldsBytes` = 2 ×（16 + 16 + 32）KiB + 1 KiB = 129 KiB：JSON 文本作为字符串
  再转义一次，引号与反斜杠翻倍，最多 2 倍。

**上线顺序**：先给表加列（上文 `ALTER`），再发新的 Vector 配置（新 `max_line_bytes` 与三列映射；
下游若配置了 `skip_unknown_fields: false`，没加列就发会整批被拒），最后升级应用。旧版 Vector 只输出
白名单列，遇到新字段会直接忽略，所以应用先升级不会出错，但最长的行会超过旧的 `max_line_bytes` 被丢弃。

### 请求体里的 base64 图片（Issue #405）

`request_body` 存的是客户端原始请求体（已解压），上限为 `payload_capture_max_request_body_bytes`
（默认 10 MiB，按 JSON 转义后长度计）。`multipart/*`、`image/*` 等二进制请求体始终只写
`…<omitted binary N bytes: <type>>…` 占位。JSON 请求体里内嵌的 base64 字符串（≥1 KiB 的 data URL 或
纯 base64）按 `payload_capture_preserve_inline_base64` 处理：

| 开关 | 请求体 ≤ 上限 | 请求体 > 上限 |
|---|---|---|
| `false`（默认） | 省略 base64，`request_truncated=false` | 先截断首尾（头 3/4、尾 1/4），再省略两段里的 base64 |
| `true` | **原样完整保存**，`request_truncated=false` | 先省略 base64，仍超限再截断首尾；一律 `request_truncated=true` |

base64 被替换为 `"…<omitted base64 N bytes>…"`；`request_body_bytes` 始终是原始字节数。开启后图片类请求
每行会变为 MB 级，单行仍不超过 `MaxLineBytes`，现有 `max_line_bytes` 足够；需要关注的是
`memory_budget` 丢弃计数、spool 总量与 ClickHouse 存储增量，且表里会留存用户上传的原始图片。

### 校验

```bash
docker run --rm -v "$PWD/deploy/vector/payload-capture.yaml:/etc/vector/p.yaml:ro" \
  --env-file /opt/vector/.env -e VECTOR_DANGEROUSLY_ALLOW_ENV_VAR_INTERPOLATION=true \
  timberio/vector:0.57.0-alpine validate --no-environment /etc/vector/p.yaml
```

验收：`SELECT count() FROM <db>.request_payloads WHERE trace_id = '<trace>'` 能按 trace 点查；
同一 `trace_id` 的重试各自成行，用 `request_id` 区分。
