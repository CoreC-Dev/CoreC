---
title: 全局配置
description: CoreC 全局配置项参考，包含日志级别、API 服务、引擎调优等设置。
---

# 全局配置

`global` 段是 CoreC 核心的顶层配置，控制日志输出、管理 API 服务以及引擎运行参数。该段为**可选**配置，未提供时核心将使用内置默认值运行。

```yaml
global:
  log-level: info
  api:
    listen: 0.0.0.0:9090
    secret: "corec-secret-token"
  engine:
    data-bus-size: 8192
    # workers: 0                 # 0 = runtime.NumCPU()（默认）
    shutdown-timeout: 30s
```

## 配置项总览

| 字段 | 类型 | 必填 | 默认值 | 说明 |
| --- | --- | --- | --- | --- |
| `log-level` | string | 否 | `info` | 日志输出级别 |
| `log-format` | string | 否 | `text` | 日志输出格式（`text` / `json`；可经 `PATCH /configs` 运行时切换） |
| `api` | object | 否 | — | 管理 API（RESTful + WebSocket）服务配置 |
| `engine` | object | 否 | — | 引擎运行参数（数据总线、worker、超时等） |
| `buffer` | object | 否 | — | 离线持久化缓冲配置，传输失败时将数据落盘以防丢失，详见下文 |

---

## log-level

日志输出级别，控制核心及各驱动、传输组件的日志详细程度。

| 字段 | 类型 | 必填 | 默认值 | 说明 |
| --- | --- | --- | --- | --- |
| `log-level` | string | 否 | `info` | 取值见下表 |

可选取值（从最详细到最简略）：

| 取值 | 说明 |
| --- | --- |
| `debug` | 调试信息，如逐次发布的点位值、HTTP 请求访问日志，仅用于开发排障 |
| `info` | 常规运行信息，包含连接建立、规则命中、传输统计等 |
| `warn` | 警告信息，如发布重试、连接断开重连、批量队列驱逐 |
| `warning` | `warn` 的别名，等价于 `warn` |
| `error` | 错误信息，如单次采集失败、驱动断连、传输不可达、写指令进入死信队列 |
| `silent` | 静默级别，抑制所有日志输出 |

```yaml
global:
  log-level: debug   # 生产环境建议 info，排障时临时切换为 debug
```

::: tip
生产环境请保持 `info`。长时间开启 `debug` 会产生大量日志，影响磁盘 I/O 与采集吞吐量。
:::

---

## api

CoreC 内置管理 API，提供驱动管理、数据读写、规则热更新、统计监控及 WebSocket 实时推送能力。该服务同时被 [API 参考](/api/overview) 中的所有接口使用。仅当 `listen` 设置时 API 服务才会启用。

| 字段 | 类型 | 必填 | 默认值 | 说明 |
| --- | --- | --- | --- | --- |
| `api.listen` | string | 否 | — | 监听地址，格式 `host:port`；未设置则不启用管理 API |
| `api.secret` | string | **是**† | — | 鉴权令牌，客户端需以 `Authorization: Bearer <secret>` 携带 |
| `api.metrics-addr` | string | 否 | `""`（禁用） | 专用免密 metrics 端口：设置后 `/metrics` 从主 API 撤下，仅在此回环地址上无认证提供（Prometheus 不再需要主 API secret）；**只允许回环地址**，非回环绑定拒绝启动该端口且指标无处暴露（fail-closed）。详见[可观测性指南](../guide/observability.md) |
| `api.tls-cert` | string | 否 | — | TLS 证书文件路径，启用 HTTPS 时需与 `tls-key` 同时设置 |
| `api.tls-key` | string | 否 | — | TLS 私钥文件路径 |
| `api.allowed-origins` | string[] | 否 | — | CORS 允许的来源列表；留空则默认放行所有来源（`*`），生产公网直连建议显式配置（见下方 allowed-origins 节） |
| `api.rate-limit-per-sec` | int | 否 | `0`（不限速） | 每秒每 IP 最大请求数，用于限流防护 |
| `api.read-header-timeout` | duration | 否 | `10s` | 读取请求头的最大时长 |
| `api.read-timeout` | duration | 否 | `0`（禁用） | 读取整个请求的最大时长 |
| `api.write-timeout` | duration | 否 | `0`（禁用） | 写响应的最大时长 |
| `api.idle-timeout` | duration | 否 | `120s` | keep-alive 下等待下一请求的最大时长 |
| `api.pprof-disabled` | bool | 否 | `false` | 设为 `true` 完全禁用 pprof 端点 |
| `api.pprof-addr` | string | 否 | — | pprof 独立端口地址（如 `127.0.0.1:6060`），无需认证；仅允许回环地址（`127.0.0.1`、`::1`、`localhost`），非回环绑定会被拒绝启动（fail-closed） |

> † `secret` 在 `listen` 设置时为必填，且长度至少 8 个字符。

```yaml
global:
  api:
    listen: 0.0.0.0:9090
    secret: "corec-secret-token"
    # tls-cert: /path/to/cert.pem
    # tls-key: /path/to/key.pem
    # allowed-origins:
    #   - http://localhost:3000
    # rate-limit-per-sec: 100
    # read-header-timeout: 10s
    # read-timeout: 0        # 0 = disabled
    # write-timeout: 0       # 0 = disabled
    # idle-timeout: 120s
```

### listen

监听地址，采用 `host:port` 形式。**未设置时管理 API 不启用**，核心仅保留数据采集与传输能力。

| 取值示例 | 含义 |
| --- | --- |
| `0.0.0.0:9090` | 监听所有网卡的 9090 端口 |
| `127.0.0.1:9090` | 仅监听本机回环地址，外部不可访问 |
| `:9090` | 等价于 `0.0.0.0:9090` |

::: warning
当 `api.listen` 设置时，`api.secret` 为**必填项**且长度至少 8 个字符。若未设置或过短，核心启动时将拒绝加载配置。请使用高熵随机字符串，避免硬编码到版本库。
:::

### tls-cert / tls-key

提供 TLS 证书与私钥文件路径即可启用 HTTPS。两者需同时设置。

```yaml
api:
  listen: 0.0.0.0:9090
  secret: "corec-secret-token"
  tls-cert: /etc/corec/certs/server.crt
  tls-key: /etc/corec/certs/server.key
```

### allowed-origins（CORS）

配置 CORS 允许的来源列表，用于浏览器端仪表板跨域访问。**留空时默认放行所有来源**（`Access-Control-Allow-Origin: *`）；认证不受 CORS 影响，业务端点仍需 Bearer token。如需限制跨域访问，显式列出允许的来源：

```yaml
api:
  allowed-origins:
    - http://localhost:3000
    - https://dashboard.example.com
```

配置后仅对列表内来源返回 CORS 头（限制模式）；WebSocket upgrade 的 Origin 校验共用同一 allowlist，同步收紧。

::: warning 生产建议
默认 `*` 下，API secret 一旦泄露，任意网页都可跨域**读写**该 API（带 `Authorization` 头的请求在 CORS 语义里不算 credentialed request，响应可被读取）。生产环境公网直连部署务必配置本项为 Dashboard 域名 allowlist；同源反向代理部署（Dashboard 将 `/corec-api/*` 反代到 CoreC）无需 CORS，为生产首选形态。部署姿势见[安装指南](/guide/installation)。
:::

### rate-limit-per-sec

每秒每 IP 最大请求数，用于防止管理 API 被滥用。设为 `0` 或不设置则不限速。

```yaml
api:
  rate-limit-per-sec: 100
```

### HTTP 超时

底层 HTTP Server 超时字段（`read-header-timeout` / `read-timeout` / `write-timeout` / `idle-timeout`）见上方 `api` 设置总表。

### 鉴权示例

所有管理 API 请求需在请求头携带令牌：

```bash
curl -H "Authorization: Bearer corec-secret-token" \
     http://localhost:9090/drivers
```

WebSocket 连接以查询参数传递：

```bash
wscat -c "ws://localhost:9090/tags/stream?token=corec-secret-token"
```

---

## engine

引擎运行参数，控制内部数据通道容量、处理协程数及关停超时等。所有字段均为可选，未设置时使用默认值。

| 字段 | 类型 | 必填 | 默认值 | 说明 |
| --- | --- | --- | --- | --- |
| `engine.data-bus-size` | int | 否 | `8192` | 普通通道的初始容量（点数） |
| `engine.priority-reserve` | int | 否 | `0` | 从普通通道转给快通道的点数，不增加总容量，不得超过普通通道初始容量的一半 |
| `engine.spread-reads` | bool | 否 | `false` | 明确允许在启动时错开独立快采任务的首拍 |
| `engine.workers` | int | 否 | `NumCPU` | 规则管道处理协程数，`0` 表示按 CPU 核数 |
| `engine.shutdown-timeout` | duration | 否 | `30s` | 优雅关停时等待驱动/传输停止的最大时长 |
| `engine.error-throttle-window` | duration | 否 | `10s` | 调度器重复错误/超限日志的抑制时间窗 |
| `engine.default-tag-interval` | duration | 否 | `1s` | 未显式设置 `interval` 的标签的回退采集周期 |
| `engine.on-bad-quality` | string | 否 | `publish` | 坏质量数据处理策略，取值见下文 |
| `engine.stale-threshold` | duration | 否 | `0`（禁用） | 数据陈旧判定阈值，超过此时长未更新的缓存值标记为 `is_stale` |
| `engine.write-retry-count` | int | 否 | `3` | 传输命令通道的失败重试次数，不适用于 HTTP 写入 |
| `engine.command-concurrency` | int | 否 | `16` | 传输命令通道的最大并行数，超限施加背压；设 `1` 串行处理 |
| `engine.write-min-interval` | duration | 否 | `""`（不限速） | 按驱动限制被接受的写入间隔。单写限速返回 `429`，批写逐项报告；传输命令通道会做有界等待，耗尽后进入死信队列 |
| `engine.write-audit-path` | string | 否 | `""`（仅内存） | 写审计轨迹**落盘持久化**：追加式 JSONL，重启回放进内存环形（`GET /write/history` 立即有历史）。文件超过 5MiB 轮转为 `<path>.old`，磁盘占用上限约 2×5MiB |
| `engine.high-priority-workers` | int | 否 | `2` | 快间隔标签（`interval` ≤ 1s）专用处理协程数，与批量读取协程隔离 |
| `engine.alert-active-window` | duration | 否 | `15m` | 告警活动窗口——告警静默满该时长后自动清除（移入历史）。确认（ack）不会清除告警，只有静默会；详见 [告警 API](../api/alerts.md) |
| `engine.dead-letter-path` | string | 否 | `""`（禁用） | 写死信队列**落盘持久化**：追加式 JSONL 文件，重启时把记录**回放进内存队列**（`GET /write/failed` 可查；**回放是恢复队列内容，不重新执行写入**，服务端不提供重放端点）。命令值含 64 位整数逐位保留，回放不失真。文件超过 5MiB 轮转为 `<path>.old`，磁盘占用上限约 2×5MiB（轮转丢弃更早世代，与滚动日志同语义）。未设置时死信队列仅存于内存，进程退出即丢失 |

`engine.*` 里的 **duration** 字段一律用 Go 时长语法（`500ms`、`30s`、`15m`、`1h`；单位必写，`200` 裸数字不合法）。
**留空 = 使用默认值；写错 = 启动失败**（`error` 指明字段与期望语法，同时经 `POST /configs/validate` 返回同样的错误）。

```yaml
global:
  engine:
    data-bus-size: 8192
    # workers: 0                 # 0 = runtime.NumCPU()（默认）
    shutdown-timeout: 30s
    error-throttle-window: 10s
    default-tag-interval: 1s
    on-bad-quality: mark-and-publish
    stale-threshold: 30s
    write-retry-count: 3
    # command-concurrency: 16
    # write-min-interval: 200ms      # per-driver write spacing
    # write-audit-path: ./data/write-audit.jsonl  # durable write audit trail (survives restarts)
    # high-priority-workers: 2
```

### data-bus-size

连接驱动与处理管道的内部数据通道容量。突发负载下较大的值可减少丢点，但会增加内存占用。

### workers

规则管道处理协程数。设为 `0` 或不设置时按运行时 CPU 核数（`runtime.NumCPU()`）确定。

### shutdown-timeout

优雅关停时等待所有驱动与传输停止的最大时长，超时后强制退出。采用 Go duration 字符串。

### error-throttle-window

调度器在此时长窗口内抑制重复的错误/超限日志，避免日志风暴。

### default-tag-interval

标签未显式设置 `interval` 时的回退采集周期。采用 Go duration 字符串。

### on-bad-quality

控制处理管线对 `QualityBad` 数据点的处理策略。驱动层在读取失败时标记 `QualityBad`（如 Modbus 异常响应、通信超时），此配置决定这些坏值如何流转：

| 取值 | 行为 | 适用场景 |
| --- | --- | --- |
| `publish` | 正常发布（默认） | 下游系统自行处理坏值 |
| `drop` | 丢弃，不进入规则匹配和发布 | 避免坏值污染下游数据 |
| `mark-and-publish` | 发布但清空 `value`（置 nil），保留 `quality=bad` | 让下游知晓点位状态但不受错误值影响 |
| `alert` | 正常发布并触发告警回调 | 需要对坏值即时告警的场景 |

未识别的取值会导致核心启动失败（fail-fast，用于拦截拼写错误）。

```yaml
global:
  engine:
    on-bad-quality: mark-and-publish
```

### stale-threshold

数据陈旧判定阈值。当缓存中某个数据点的 `Timestamp` 距当前时间超过此阈值时，`/tags` 与 `/drivers/{name}/tags` 响应中该数据点的 `is_stale` 字段标记为 `true`，帮助消费者区分实时数据与因驱动断连而停滞的旧值。设为 `0` 或不设置则禁用陈旧检测。该阈值可通过 `PATCH /configs` 传递 `stale-threshold` 键在运行时调整（传 `"0"` 禁用），无需重启。

```yaml
global:
  engine:
    stale-threshold: 30s   # 超过 30s 未更新的数据点标记为 stale
```

### write-retry-count

仅适用于经传输命令通道（如 MQTT `command-topic`）到达的反向指令。未设置或为 `0` 时使用默认值 3。临时失败指数退避（100ms × 2^n，上限 2s），通常最多尝试 `write-retry-count + 1` 次。永久性错误不消耗剩余重试；永久失败和重试耗尽均进入死信队列。`GET /write/failed` 返回当前配置 `command_retry_count` 与每条记录的实际 `attempts`。入站丢弃和移除传输时尚未派发的命令为 0 次。

`POST /write` 和 `POST /write/batch` 每条只同步尝试一次，失败不自动重试、不转入死信。超时或断线不能判定为未执行，请用 `request_id` 核对 `GET /write/history` 和设备状态后再决定是否提交新命令。

```yaml
global:
  engine:
    write-retry-count: 5
```

### command-concurrency

传输命令通道的最大并行执行数，不限制 HTTP 单写或批写。超出此限额时施加背压；MQTT 命令通道填满后的入站丢弃可通过 `GET /write/failed?source=ingress` 查看。未设置或设为 `0` 时使用默认值 16，设为 `1` 时串行处理反向指令。

```yaml
global:
  engine:
    command-concurrency: 32
```

### 错相与优先级容量

`spread-reads: true` 只适用于允许首拍延后的独立设备。引擎按同周期任务的点数分配一次性延迟，延迟小于一个采集周期且不超过 100 ms，后续采集间隔不变。具有派生点的配置、同一主机的连接、多周期、显式分组、门控、心跳、单点超时、驱动最小间隔以及热更新的标签文件不参与。运行中新增或替换的驱动不重新分配其他任务的相位。需要跨设备对时、共享总线或严格首拍期限时保持关闭；不同主机名仍可能指向同一设备。

快通道原始容量为普通通道初始容量的四分之一，最少 64 点、最多 1024 点。`priority-reserve` 只在两个队列之间转移容量。例如普通通道初始容量 8192，转移 2048 后，普通通道可容纳 6144 点、快通道 3072 点。普通通道抗突发能力会相应降低。先核对两个通道的丢弃计数、采集时延和下游确认；持续过载不能靠重分配解决。两个选项都需要重启进程才生效。恢复默认策略时将它们分别设回 `false`、`0` 再重启。

当两个选项同时启用、快通道拥挤时，参与错相的任务可在读完后短暂延后整组入队。等待预算不超过一个周期的五分之一和 20 ms，且仅使用本周期前九成内的剩余时间。定时器不重置；预算耗尽后仍按普通入队策略处理，不能保证零丢弃。要求读完立即入队时，不要同时启用这两个选项。

### high-priority-workers

快间隔标签（`interval` ≤ 1s）的专用处理协程数。这些协程仅从 DataBus 高优先级通道读取，与批量读取协程隔离。未设置或设为 `0` 时使用默认值 2。

```yaml
global:
  engine:
    high-priority-workers: 4
```

### write-min-interval

同一驱动两次被接受写入的最小间隔。窗口内的写入不会立即送达驱动：

- `POST /write` 返回 `429` 并带 `Retry-After`；`POST /write/batch` 在对应项返回失败，整批按成功条数返回 `200` 或 `422`。两者均不自动重试。
- 传输命令通道对限速单独做有界等待，不消耗常规重试次数；等待耗尽后进入死信队列。`GET /write/failed` 只读；从 `dead-letter-path` 回放只恢复记录，不重新执行命令。人工重发属于新写入，不会移除原条目。

未设置或设为 `0` 时不限速；时间窗按**驱动名**（即设备）独立计算——只有被接受的写入才推进该设备的时间窗，失败写入不占用下一次机会。

```yaml
global:
  engine:
    write-min-interval: 200ms
```

### write-audit-path

写审计轨迹（`GET /write/history`）的**落盘持久化**。默认审计轨迹仅在内存中保留最近 1000 条，进程重启即丢失。设置后每条记录在写入返回前 fsync 到追加式 JSONL 文件；启动时把最近 1000 条回放进内存环形，`GET /write/history` 立即有历史。文件超过 5MiB 轮转为 `<path>.old`（替换上一世代），磁盘占用上限约 2×5MiB。与死信队列落盘（`dead-letter-path`）同一套机制：文件打开失败时拒绝启动，不静默降级为内存。

```yaml
global:
  engine:
    write-audit-path: /var/lib/corec/write-audit.jsonl
```

---

## buffer

离线持久化缓冲配置。主传输重试耗尽且备用链路未配置或未能全部送达时，批量器将仍未确认的点写入本地磁盘，待原主传输恢复后自动回放（drain）。回放的批次与落盘前**逐位一致**——数据点按声明的 `type` 反序列化，64 位整数（int64/uint64）不经过浮点转换，超过 ±2^53 的值不会失真。

| 字段 | 类型 | 必填 | 默认值 | 说明 |
| --- | --- | --- | --- | --- |
| `buffer.enabled` | bool | 否 | `false` | 是否启用离线缓冲 |
| `buffer.required` | bool | 否 | `false` | 仅可在 `enabled: true` 时设为 `true`；严格模式下，缓冲初始化失败会阻止引擎启动 |
| `buffer.max-size` | int | 否 | `10000` | 缓冲批次（文件）最大数量，每个文件存一个发布批次；超出时驱逐最旧文件并记录 `warn` 日志 |
| `buffer.path` | string | **是**† | — | 缓冲文件存储目录路径 |

> † `buffer.enabled` 为 `true` 时 `buffer.path` 必填，且 `max-size` 若设置需 ≥ 10，否则配置加载时返回错误。

```yaml
global:
  buffer:
    enabled: true
    required: true  # 需要持久化才能启动；省略则允许在初始化失败后继续运行
    path: /var/lib/corec/buffer
    max-size: 10000
```

启用后，引擎启动时创建或扫描缓冲目录，并通过临时文件验证写入、同步、重命名和删除。目录不可用时，默认记录错误并继续运行，保留管理 API 供排查；此时**没有离线缓冲保护**，`/stats` 的 `offline_buffer.state` 为 `unavailable`，`/healthz/ready` 返回 `503`。若配置 `required: true`，同样的初始化错误会使启动失败。请检查路径、运行用户权限及磁盘空间，修复后重新启动。修改 `global.buffer` 需重启生效。

`required` 只控制启动。在运行中，最近一次落盘失败时状态为 `degraded`，就绪检查不通过；下一次落盘成功后恢复为 `active`。下游暂时不可达本身不算缓冲写入错误，也不会触发存活探针失败。详见[离线缓冲指标](../guide/observability#离线缓冲指标)。

::: tip 工作机制
缓冲初始化成功后，**每个传输**都会创建批量器并启动独立的 drain 协程（无论是否配置 `batch-size`/`flush-interval`），每 30s 尝试回放缓冲文件中属于该传输的批次。回放按批次序号（即写入顺序）逐文件进行，首个文件发送失败则停止本轮回放等待下一轮；回放成功的批次文件随即删除。传输恢复后缓冲数据自动清空。
:::

::: warning 与重试的关系
离线缓冲位于主传输 `retry-count` 重试和一次可选 `fallback` 尝试之后。回放如部分成功，按传输报告的失败索引原子替换原批次，再等待下次回放。缓冲初始化成功且未配置传输的 `batch-size`/`flush-interval` 时，传输仍会启用默认 5s 定时刷新以支持缓冲回放。
:::

---

## 完整示例

```yaml
global:
  log-level: info
  api:
    listen: 0.0.0.0:9090
    secret: "change-me-to-a-strong-random-token"
    rate-limit-per-sec: 100
  engine:
    data-bus-size: 8192
    # workers: 0                 # 0 = runtime.NumCPU()（默认）
    shutdown-timeout: 30s
    default-tag-interval: 1s
```

::: tip
将 `secret` 通过环境变量或外部密钥管理注入，而非直接写入配置文件。可结合启动脚本做 `${COREC_API_SECRET}` 替换。
:::
