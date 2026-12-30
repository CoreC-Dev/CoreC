---
title: 统计监控
description: CoreC 统计监控 API，GET /stats 返回引擎运行统计 EngineStats，GET /metrics 提供 Prometheus 指标，包含状态、运行时长、读写计数、丢弃数、每秒点数及各驱动/传输明细。
---

# 统计监控

`GET /stats` 返回核心引擎的完整运行时统计，包括连接状态、累计计数、吞吐速率及各驱动/传输的明细统计。吞吐计数器（读取/发布/错误）使用原子操作（`atomic`）维护，并发读取不阻塞采集。

## 获取引擎统计

### 请求

```http
GET /stats
```

### 响应

`200 OK`

```json
{
  "status": "running",
  "offline_buffer": {
    "requested": true,
    "required": false,
    "state": "active",
    "write_errors": 0
  },
  "uptime": 3600000000000,
  "drivers": 2,
  "transports": 1,
  "rules": 5,
  "total_read": 45000,
  "total_publish": 44997,
  "total_errors": 3,
  "total_dropped": 0,
  "points_per_sec": 150.5,
  "driver_stats": {
    "plc1": {
      "name": "plc1",
      "type": "modbus-tcp",
      "state": 2,
      "last_read": "2024-09-08T10:30:00.123456789Z",
      "last_error": "",
      "tag_count": 120,
      "read_count": 45000,
      "error_count": 3,
      "reconnect_count": 1
    },
    "plc2": {
      "name": "plc2",
      "type": "s7",
      "state": 2,
      "last_read": "2024-09-08T10:30:00.5Z",
      "last_error": "",
      "tag_count": 64,
      "read_count": 32000,
      "error_count": 0,
      "reconnect_count": 0
    }
  },
  "transport_stats": {
    "mqtt-out": {
      "name": "mqtt-out",
      "type": "mqtt",
      "state": 2,
      "published": 44997,
      "failed": 0,
      "received": 0,
      "last_publish": "2024-09-08T10:30:00.1Z",
      "queue_size": 3,
      "dropped_commands": 0
    }
  }
}
```

## EngineStats 字段说明

| 字段 | 类型 | 说明 |
|:---|:---|:---|
| `status` | string | 引擎运行状态，见下表 |
| `offline_buffer` | object | 离线缓冲的启动配置、实际状态及累计写入错误，见下文 |
| `uptime` | int64 | 运行时长（纳秒，Go `time.Duration` 的 JSON 序列化形式） |
| `drivers` | int | 已注册驱动数量 |
| `transports` | int | 已注册传输数量 |
| `rules` | int | 已注册规则数量 |
| `total_read` | uint64 | 全局累计读取次数 |
| `total_publish` | uint64 | 传输返回成功的累计点数，包括主传输、备用传输和离线回放；入队不计入 |
| `total_errors` | uint64 | 全局累计错误次数 |
| `total_dropped` | uint64 | 全局累计丢弃数（数据总线驱逐 + 慢订阅者 + 日志事件的合计，见下文详解） |
| `points_per_sec` | float64 | 近 60 秒滑动窗口的每秒数据点吞吐速率；采集停止超过 1 分钟后归零 |
| `driver_stats` | object | 各驱动状态明细，键为驱动名 |
| `transport_stats` | object | 各传输状态明细，键为传输名 |

### 引擎状态（status）

| 值 | 说明 |
|:---|:---|
| `running` | 正常运行中 |
| `suspended` | 已挂起（采集暂停，API 仍可用） |
| `stopped` | 已停止 |

### 离线缓冲状态

| 字段 | 类型 | 说明 |
|:---|:---|:---|
| `requested` | bool | 启动时是否配置 `global.buffer.enabled: true`，不代表初始化成功 |
| `required` | bool | 启动时是否要求缓冲初始化成功（`global.buffer.required`，默认 `false`） |
| `state` | string | `disabled` 未启用；`active` 已初始化且最近一次写入未失败；`degraded` 最近一次批次写入失败；`unavailable` 已启用但未能初始化 |
| `write_errors` | uint64 | 当前缓冲实例累计写入失败次数，包括部分回放后重写未送达子集，不含初始化错误或下游发送失败；重新初始化后归零 |

`running` 只表示引擎已启动。`unavailable` 和 `degraded` 均使 `/healthz/ready` 返回 `503`，不影响 `/healthz/live`。`unavailable` 需修复后重新启动；`degraded` 在下一次成功写入批次时恢复为 `active`，不会清零 `write_errors`。状态来自初始化和实际写入结果，查询不会试写磁盘。

### uptime 单位说明

`uptime` 是 Go `time.Duration` 类型的 JSON 序列化结果，单位为**纳秒**。换算示例：

| uptime（纳秒） | 实际时长 |
|:---|:---|
| `1000000000` | 1 秒 |
| `60000000000` | 1 分钟 |
| `3600000000000` | 1 小时 |
| `86400000000000` | 1 天 |

::: tip 换算公式
`秒 = uptime / 1e9`，`分钟 = uptime / 6e10`，`小时 = uptime / 3.6e12`
:::

## total_dropped 详解

`total_dropped` 是**四类丢弃的合计**（引擎未启动时为 0）：

| 组成 | 来源 | 含义 |
|:---|:---|:---|
| 数据总线主通道驱逐 | `DataBus.PushDropped()` | 主通道缓冲满时按 drop-oldest 驱逐最旧数据点（采集 goroutine 永不阻塞） |
| 高优先级通道驱逐 | `DataBus.HighPriorityPushDropped()` | 高优先级（快间隔）通道缓冲满时同样 drop-oldest |
| 慢订阅者丢弃 | `DataBus.Dropped()` | `/tags/stream` 订阅者消费不及时，点被丢弃而非阻塞采集管线 |
| 日志事件丢弃 | `log.Dropped()` | 日志总线满或日志订阅者过慢而丢弃的**日志事件数**（非数据点） |

bad-quality 丢弃策略（`on-bad-quality: drop`）**不计入** `total_dropped`——配置策略不属于处理错误，单独经 `corec_bad_quality_dropped_total` 暴露。

::: warning 排查丢弃
`total_dropped` 持续增长时，先用 `/metrics` 的分组计数定位丢弃来源：

| 指标 | 含义 |
|:---|:---|
| `corec_databus_dropped_total{channel="main"}` / `{channel="priority"}` | 数据总线主/高优先级通道驱逐数 |
| `corec_slow_subscriber_dropped_total` | `/tags/stream` 慢订阅者丢弃数 |
| `corec_log_dropped_total` | 日志事件丢弃数（日志事件，非数据点） |
| `corec_bad_quality_dropped_total` | bad-quality 策略丢弃数（不在 total_dropped 内） |

数据总线驱逐增长通常意味着规则管线处理速度跟不上采集速率，可检查引擎 `data-bus-size` 缓冲是否足够（默认 8192，可通过 `global.engine.data-bus-size` 调整）；发布相关积压则检查传输可达性、`batch-size` 与 `flush-interval` 配置。
:::

## driver_stats 字段说明

`driver_stats` 是以驱动名为键的映射，值为 `DriverStatus` 结构：

| 字段 | 类型 | 说明 |
|:---|:---|:---|
| `name` | string | 驱动实例名称 |
| `type` | string | 驱动协议类型 |
| `state` | int | 连接状态枚举（`ConnState` 为 `int`）：`0=disconnected, 1=connecting, 2=connected, 3=error` |
| `last_read` | string (RFC 3339) | 最近一次成功读取时间 |
| `last_error` | string | 最近一次错误信息 |
| `tag_count` | int | 配置的标签总数 |
| `read_count` | uint64 | 累计成功读取次数 |
| `error_count` | uint64 | 累计错误次数 |
| `reconnect_count` | uint64 | 累计重连尝试次数 |

## transport_stats 字段说明

`transport_stats` 是以传输名为键的映射，值为 `TransportStatus` 结构：

| 字段 | 类型 | 说明 |
|:---|:---|:---|
| `name` | string | 传输实例名称 |
| `type` | string | 传输类型（`mqtt` / `http` / `notify`） |
| `state` | int | 连接状态枚举（`ConnState` 为 `int`）：`0=disconnected, 1=connecting, 2=connected, 3=error` |
| `published` | uint64 | 累计成功发布次数 |
| `failed` | uint64 | 累计失败次数 |
| `received` | uint64 | 入站数据点计数 |
| `last_publish` | string (RFC 3339) | 最近一次发布时间 |
| `queue_size` | int | 当前待发送队列长度 |
| `dropped_commands` | uint64 | 命令通道满时丢弃的写命令数（非零表示持续命令背压） |
| `delivery` | object，可选 | 以该传输为主路由的交付统计，非物理连接计数 |

### 路由交付统计

`GET /transports`、`GET /transports/{name}` 与 `/stats` 使用相同的 `delivery` 结构。`since` 为主路由注册时间，重新注册或重启后重新计数。`fallback` 为可选的备用传输名称。各阶段单位都是**点**，并非批次：

| 字段 / `stage` | 含义 |
|:---|:---|
| `enqueued` | 主路由批量器已接收，逐点同步发布不计入 |
| `primary` | 主传输返回成功，不含离线回放 |
| `fallback_attempted` | 主传输失败后交给备用传输尝试的点数 |
| `fallback_delivered` | 备用传输返回成功，记在主路由名下 |
| `buffered` | 写入离线缓冲成功的累计点数，并非当前积压 |
| `replayed` | 从离线缓冲回放成功，可包含重启前写入的点 |
| `dropped` | 未获确认且未能保留的点，包括批量队列驱逐、未配置缓冲、写盘失败及可归属到当前路由的磁盘驱逐 |

`events` 是可选的近期事件序列，按发生顺序列出 `at`、`kind`、`points`。主路由失败或恢复时记录 `primary_failed` / `primary_recovered`，另有 `fallback_delivered`、`fallback_failed`、`buffered`、`replayed`、`dropped`。相邻同类事件可合并到最后一个时间戳。`GET /diagnostics/snapshot?include=transport_status` 的 `values.delivery` 按请求时间窗筛选事件，不裁剪累计计数。

阶段相互重叠，不能相加推算采集总量，也不能从 `buffered - replayed` 推算积压。`dropped` 不含 DataBus 丢弃或入站写命令，零值不证明端到端零丢失。成功以传输返回值为准，不保证下游业务入库，也不排除确认丢失造成的重复。

---

## Prometheus 指标 — `GET /metrics`

`GET /metrics` 以 Prometheus 文本格式（`text/plain; version=0.0.4`）输出指标，与 `/stats` 同源于引擎统计，供 Prometheus 抓取。输出全部由引擎现有统计与可选角色接口生成，无需额外依赖。

```bash
curl http://localhost:9090/metrics \
  -H "Authorization: Bearer corec-secret-token"
```

### 引擎总览

| 指标 | 类型 | 说明 |
|:---|:---|:---|
| `corec_reads_total` | counter | 累计读取数据点数（`EngineStats.TotalRead`） |
| `corec_publishes_total` | counter | 累计发布数据点数（`EngineStats.TotalPublish`） |
| `corec_errors_total` | counter | 累计处理错误数（`EngineStats.TotalErrors`） |
| `corec_dropped_total` | counter | 累计丢弃数（`EngineStats.TotalDropped`，四类丢弃的合计，见上） |
| `corec_log_dropped_total` | counter | 因慢消费者丢弃的日志事件数 |
| `corec_drivers` / `corec_transports` / `corec_rules` | gauge | 已配置驱动/传输/规则数量 |
| `corec_uptime_seconds` | gauge | 引擎运行秒数 |
| `corec_points_per_second` | gauge | 近 60 秒每秒数据点吞吐（采集停止约 1 分钟后归零，与 `/stats` 的 `points_per_sec` 同口径） |

### 按驱动

| 指标 | 类型 | 标签 | 说明 |
|:---|:---|:---|:---|
| `corec_driver_read_total` | counter | `driver`, `type` | 该驱动累计读取次数 |
| `corec_driver_errors_total` | counter | `driver` | 该驱动累计错误次数 |
| `corec_driver_reconnect_total` | counter | `driver` | 该驱动累计重连尝试次数 |
| `corec_driver_tags` | gauge | `driver` | 该驱动配置的标签数 |
| `corec_driver_connected` | gauge | `driver` | 1=已连接，0=其他状态 |
| `corec_driver_last_read_timestamp_seconds` | gauge | `driver` | 最近一次成功读取的 Unix 时间戳（首次读取前省略） |
| `corec_driver_last_read_seconds` | gauge | `driver` | 距最近一次成功读取的秒数（首次读取前省略） |
| `corec_scheduler_degraded` | gauge | `driver` | 1=该驱动存在被自动降频的采集任务 |
| `corec_scheduler_consecutive_errors` | gauge | `driver` | 采集任务连续读失败的最长连击（成功即清零） |
| `corec_scheduler_overruns_total` | counter | `driver` | 读取耗时超过采集间隔的累计次数 |

### 按传输

| 指标 | 类型 | 标签 | 说明 |
|:---|:---|:---|:---|
| `corec_transport_published_total` | counter | `transport`, `type` | 该传输累计发布消息数 |
| `corec_transport_failed_total` | counter | `transport` | 该传输累计发布失败数 |
| `corec_transport_delivery_points_total` | counter | `transport`, `stage` | 主路由注册以来各交付阶段累计点数，`stage` 同上表 |
| `corec_transport_received_total` | counter | `transport` | 该传输累计入站数据点数 |
| `corec_transport_queue_size` | gauge | `transport` | 当前待发送队列长度 |
| `corec_transport_connected` | gauge | `transport` | 1=已连接，0=其他状态 |
| `corec_transport_dropped_commands_total` | counter | `transport` | 命令通道满时在入站丢弃的写命令数（仅非零时输出） |

### 丢弃分组、离线缓冲与死信

| 指标 | 类型 | 说明 |
|:---|:---|:---|
| `corec_databus_dropped_total{channel="main"\|"priority"}` | counter | 数据总线主/高优先级通道驱逐数 |
| `corec_slow_subscriber_dropped_total` | counter | `/tags/stream` 慢订阅者丢弃数 |
| `corec_bad_quality_dropped_total` | counter | `on-bad-quality: drop` 策略丢弃数 |
| `corec_offline_buffer_state{state="…"}` | gauge | 与 `offline_buffer.state` 一致，四种状态各一条序列，当前状态为 `1`，其余为 `0` |
| `corec_offline_buffer_write_errors_total` | counter | 与 `offline_buffer.write_errors` 一致，本次初始化以来的写入失败次数 |
| `corec_offline_buffer_pending` | gauge | 离线缓冲中等待回放的批次数 |
| `corec_offline_buffer_drained_total` | counter | 离线缓冲累计成功回放批次数 |
| `corec_offline_buffer_pushed_total` | counter | 累计成功写入离线缓冲的批次数 |
| `corec_offline_buffer_bytes` | gauge | 离线缓冲占用磁盘字节数 |
| `corec_offline_buffer_evicted_total` | counter | 缓冲满时被驱逐的最旧批次数 |
| `corec_flush_batches_dropped_total` | counter | 异步批冲刷队列因持续背压丢弃的满批数 |
| `corec_dead_letter_queue_size` | gauge | 写死信队列当前深度 |
| `corec_dead_letter_pushed_total` | counter | 累计进入写死信队列的指令数 |

### 告警、HTTP 与延迟

| 指标 | 类型 | 说明 |
|:---|:---|:---|
| `corec_alerts_total{rule}` | counter | 每条规则累计触发次数（原始计数，未去重） |
| `corec_alerts_active` | gauge | 当前活动告警数（含已确认） |
| `corec_http_requests_total{method,status}` | counter | API 网关累计 HTTP 请求数 |
| `corec_http_request_duration_seconds` | histogram | HTTP 请求耗时（秒） |
| `corec_read_latency_seconds{driver}` | histogram | 驱动读取延迟（秒） |
| `corec_publish_latency_seconds{transport}` | histogram | 传输发布延迟（秒） |
| `corec_data_age_seconds{transport}` | histogram | 数据年龄（发布时刻 − 采集时间戳，秒） |

### Go 运行时与驱动自上报

| 指标 | 类型 | 说明 |
|:---|:---|:---|
| `corec_goroutines` | gauge | 运行中的 goroutine 数 |
| `corec_mem_heap_alloc_bytes` / `corec_mem_heap_sys_bytes` / `corec_mem_stack_inuse_bytes` | gauge | 堆使用/堆获取/栈使用字节数 |
| `corec_mem_total_alloc_bytes` | counter | 累计分配字节数 |
| `corec_gc_count` | counter | GC 完成次数 |
| `corec_gc_pause_total_seconds` | counter | GC 停顿累计秒数 |
| `corec_cpu_count` | gauge | 可用逻辑 CPU 数 |
| 驱动自上报系列 | — | 驱动协议级指标按驱动自有名称原样输出（当前仅 Modbus：`modbus_exception_total`） |

## /stats 使用示例

```bash
curl http://localhost:9090/stats \
  -H "Authorization: Bearer corec-secret-token"
```

### 使用 jq 提取关键字段

```bash
# 查看引擎状态和运行时长（秒）
curl -s http://localhost:9090/stats \
  -H "Authorization: Bearer corec-secret-token" \
  | jq '{status, uptime_sec: (.uptime / 1e9)}'

# 查看各驱动连接状态
curl -s http://localhost:9090/stats \
  -H "Authorization: Bearer corec-secret-token" \
  | jq '.driver_stats | to_entries[] | {driver: .key, state: .value.state}'

# 监控丢弃速率
watch -n 1 'curl -s http://localhost:9090/stats \
  -H "Authorization: Bearer corec-secret-token" \
  | jq ".total_dropped"'
```

## 诊断快照 — `GET /diagnostics/snapshot`

把引擎已有的只读状态聚合成**一个有界、可引用**的证据包：驱动/传输状态、规则计数、调度健康、点位最新值、告警、死信、写入历史、聚合延迟与数据年龄直方图。每条证据带 `id`，调用方引用该 `id` 即可回溯到具体来源。日志类别会明确报告不可用，因为日志接口只提供实时订阅，不保留可供快照读取的历史。

### 请求

```http
GET /diagnostics/snapshot?driver=plc2&since=2026-11-29T04:00:00Z&include=driver_status,alerts,write_history&limit=20
```

| 参数 | 说明 |
|:---|:---|
| `driver` / `transport` / `tag` | 收窄到单个实体；`tag` 精确匹配 |
| `since` / `until` | RFC 3339 观察窗口，只影响带时间戳的证据（告警历史、死信、写入历史） |
| `include` | 逗号分隔的证据类型，默认全部：`engine_stats`、`driver_status`、`transport_status`、`scheduler_health`、`tag_value`、`alerts`、`rules`、`dead_letters`、`write_history`、`logs`、`latency`、`data_age`；`stats` 是 `engine_stats` 的别名，`dlq` 是 `dead_letters` 的别名 |
| `limit` | 每类证据的条数上限，默认 50，超过 200 按 200 处理 |

### 响应

`200 OK`

```json
{
  "schema_version": "1",
  "captured_at": "2026-11-29T05:00:00Z",
  "window": { "since": "2026-11-29T04:00:00Z" },
  "subjects": [{ "kind": "driver", "name": "plc2", "state": "error" }],
  "evidence": [
    {
      "id": "ev-1",
      "kind": "driver_status",
      "subject": "plc2",
      "scope": "target",
      "captured_at": "2026-11-29T05:00:00Z",
      "values": { "state": "error", "paused": false, "has_error": true, "error_count": 12 }
    }
  ],
  "unavailable": [{ "kind": "alerts", "reason": "engine does not implement AlertProvider" }],
  "truncated": false
}
```

| 字段 | 说明 |
|:---|:---|
| `captured_at` | 快照生成时刻（UTC）；同一快照内所有 `evidence[].captured_at` 相同 |
| `window` | 请求给出的观察窗口，未给则省略 |
| `subjects` | 本次涉及的实体（驱动/传输/点位），供 UI 与模型对齐主体 |
| `evidence[]` | 证据条目：`id`、`kind`、`subject`、`values`；`scope` 区分请求对象 `target`、有明确关系的对象 `related`（另见 `relation`）及全实例 `instance`。引用 ID 不证明解读正确 |
| `tag_values_complete` | 收集点位时返回，指所选范围内的缓存枚举是否完整。按名称索引的旧缓存、截断的点位记录不能证明设备唯一；完整不表示实时、质量良好或设备在线 |
| `unavailable[]` | **未能收集**的证据及原因。缺失是显式事实，不是空数组 |
| `truncated` / `truncated_note` | 触达条数上限时为 `true`，并说明裁掉了什么 |

### 边界行为

- 证据总数上限 400 条、单条证据与完整响应均有字节上限；字段形状、条数或字节触限时设置 `truncated=true` 并给出原因。
- 引擎未实现的可选角色（如告警、写入审计、调度健康、延迟直方图）写入 `unavailable`，请求仍返回 `200`；`logs` 始终报告无保留历史快照。
- 快照固定同一个引擎实例，不保证各次读取原子一致。连接状态与调度状态独立；`paused` 缺失时暂停状态未知，不能推断暂停开始时间。
- 标签值保留 `driver`、`device`、`tag`、类型、质量与采样时间；超出 JavaScript 安全整数范围的 64 位整数使用十进制字符串及对应的 `字段名_encoding: decimal` 标记。
- 告警历史的 `active_now` 按告警键判定；写入历史中 `outcome_unknown` 优先于 `success`，可用 `request_id` 关联记录，不能据此保证幂等。
- 规则证据只包含规则索引、优先级、启用状态与计数，不导出名称、表达式或目标等自由文本。按传输查询时，`rule_target` 只说明规则指向该传输，不证明数据已送达。
- 时间格式非法、`until` 早于 `since`、`limit` 非正整数、`include` 含未知类型 → `400`。
- 快照不返回任何配置凭据；需要配置结构请用 `GET /configs/projection`。

