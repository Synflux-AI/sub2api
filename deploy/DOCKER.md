# Sub2API Docker Image

Sub2API is an AI API Gateway Platform for distributing and managing AI product subscription API quotas.

## Quick Start

```bash
docker run -d \
  --name sub2api \
  -p 8080:8080 \
  -e DATABASE_URL="postgres://user:pass@host:5432/sub2api" \
  -e REDIS_URL="redis://host:6379" \
  weishaw/sub2api:latest
```

## Docker Compose

```yaml
version: '3.8'

services:
  sub2api:
    image: weishaw/sub2api:latest
    ports:
      - "8080:8080"
    environment:
      - DATABASE_URL=postgres://postgres:postgres@db:5432/sub2api?sslmode=disable
      - REDIS_URL=redis://redis:6379
    depends_on:
      - db
      - redis

  db:
    image: postgres:15-alpine
    environment:
      - POSTGRES_USER=postgres
      - POSTGRES_PASSWORD=postgres
      - POSTGRES_DB=sub2api
    volumes:
      - postgres_data:/var/lib/postgresql/data

  redis:
    image: redis:7-alpine
    volumes:
      - redis_data:/data

volumes:
  postgres_data:
  redis_data:
```

## Startup and Database Recovery

Sub2API runs database migrations while starting. PostgreSQL may still be
recovering briefly after a host or Docker daemon restart. The application
retries transient PostgreSQL startup and connection errors with bounded
exponential backoff, then continues startup when the database is ready.
Permanent errors such as invalid credentials, migration checksum mismatches,
SQL errors, and incompatible data fail immediately.

The Compose deployment also checks PostgreSQL readiness with both `pg_isready`
and a simple SQL query. `depends_on: condition: service_healthy` helps order a
fresh Compose start, but application-level retries are still required when
Docker restores existing containers after a host restart.

## 请求/响应体留存（payload capture）

管理台「系统设置 → 请求/响应体采集」开启后，网关请求/响应体由后台 writer 异步写入
`/app/payload-spool/*.ndjson`，再由独立的 Vector 采集进 ClickHouse（配置与建表见
`deploy/vector/payload-capture.yaml` 和 `deploy/vector/README.md`）。应用不连 ClickHouse。

- **Volume**：给 sub2api 挂一个独立 volume 到 `/app/payload-spool`（`docker-compose.yml` 里有注释示例
  `# - payload_spool:/app/payload-spool`）。应用**不会创建**该目录；没挂载时每条记录都计入
  `write_error`，不会写进容器可写层。`write_error` 可在两处看到：管理台「系统设置 →
  请求/响应体采集」卡片（spool 目录告警 + 按原因的丢弃计数，仅当前副本），以及每分钟一行的
  `payload_capture_stats` 结构化日志（计数有变化时输出，含 `write_error`、`spool_dir_ok`）。
  entrypoint 以 root 启动时会把已挂载的目录 chown 给 `sub2api`（uid 1000）。
- **Vector 读取**：spool 文件权限 `0600`、属主 uid 1000，Vector 必须以 uid 1000 或 root 运行，并以
  读写方式挂同一个 volume（默认 `remove_after_secs: 3600`，读完空闲 1h 后删除文件；删除不等
  ClickHouse 确认；删除后未确认的事件只在 Vector 的磁盘 buffer 里，约 512 MiB，需持久化的
  `data_dir`，风险见 Vector README）。
- **`max_line_bytes`**：Vector file source 必须 ≥ `25314304`（16 MiB 请求上限 + 8 MiB 响应上限 + 16 KiB 固定字段 + 129 KiB 请求头/响应头，#384），
  否则超长行被静默丢弃。
- **请求体上限按转义后字节计**：默认 10 MiB 指 JSON 转义后的字节数，含大量引号/换行的原始 prompt 略低于 10 MiB 也可能被截断；默认 128 MiB 内存预算下大约可同时容纳十几条 10 MiB 的采集，更大的突发会以 `memory_budget` 丢弃。
- **内存上界**：应用侧 ≈ `gateway.request_body_memory_budget_bytes + payload_capture_memory_max_bytes`
  （后者默认 128 MiB，16~512 MiB，覆盖在途缓冲 + 写盘队列）。
  该预算是近似值：只计存活字节，切片的额外容量与 writer 的单行编码缓冲（≤ 约 16 MiB）不计入。
- **优雅关闭**：HTTP 排空（`server.shutdown_timeout`）结束后，spool writer 还会最多再用 10 s
  把队列刷盘（超时的条目计入 `shutdown_timeout` 丢弃），容器 `stop_grace_period` 要按
  `shutdown_timeout + 10s` 再留余量来设置，否则队列里的记录会被 SIGKILL 丢掉。
- **ClickHouse 留存**：`payload_capture_retention_days`（默认 7，可配 1~90）作为每行的快照写入，
  按行级 TTL 删除；修改只影响之后写入的行，缩短不回溯。
- **本机 spool 留存**：已轮转文件超过 `payload_capture_spool_max_age_hours`（默认 24，1~72）即删除；
  目录总量超过 `payload_capture_spool_max_total_bytes`（默认 5 GiB）时删除最旧文件并计入
  `spool_evicted`。spool 中是明文 prompt，volume 所在磁盘按敏感数据对待。

## Environment Variables

| Variable | Description | Required | Default |
|----------|-------------|----------|---------|
| `DATABASE_URL` | PostgreSQL connection string | Yes | - |
| `REDIS_URL` | Redis connection string | Yes | - |
| `PORT` | Server port | No | `8080` |
| `GIN_MODE` | Gin framework mode (`debug`/`release`) | No | `release` |

## Supported Architectures

- `linux/amd64`
- `linux/arm64`

## Tags

- `latest` - Latest stable release
- `x.y.z` - Specific version
- `x.y` - Latest patch of minor version
- `x` - Latest minor of major version

## Links

- [GitHub Repository](https://github.com/weishaw/sub2api)
- [Documentation](https://github.com/weishaw/sub2api#readme)
