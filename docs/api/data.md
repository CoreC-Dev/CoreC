---
title: 数据读写
description: CoreC 数据 API，包含标签值、点表目录、离线入站解析预览、设备写入、写入审计历史与死信队列。
---

# 数据读写

以下端点用于读取核心缓存的最新标签值，以及向设备下发写入指令（反向控制）。

所有端点均需认证。

## 获取所有标签最新值

读取 `LatestCache` 按标签名聚合的视图。重名时只返回一个值：同驱动保留最后更新的设备，跨驱动由分片遍历、分片内驱动名排序决定覆盖顺序，不能据此推断最后写入者。保留同名点位或与实时流对账时使用 [`GET /tags/snapshot`](#point-snapshot)。

### 请求

```http
GET /tags
GET /tags?driver={name}
GET /tags?prefix={prefix}
GET /tags?tag={substr}
```

#### 查询参数

| 参数 | 类型 | 必填 | 说明 |
|:---|:---|:---|:---|
| `driver` | string | 否 | 只返回该驱动的最新值快照（跨驱动同名标签不受平铺冲突影响） |
| `prefix` | string | 否 | 标签名**前缀**匹配（如 `?prefix=temp_`） |
| `tag` | string | 否 | 标签名**子串**匹配（如 `?tag=hum`） |

多个参数可组合（如 `?driver=plc2&tag=hum`）。数千 tag 部署建议按驱动或前缀分片查询，避免整表拉取。

### 响应

`200 OK`

返回以标签名为键、`DataPoint` 为值的映射：

```json
{
  "tags": {
    "temperature": {
      "driver": "plc1",
      "device": "",
      "group": "g1",
      "tag": "temperature",
      "value": 42.5,
      "type": "float64",
      "quality": 0,
      "timestamp": "2024-09-08T10:30:00.123456789Z"
    },
    "motor_speed": {
      "driver": "plc2",
      "device": "",
      "group": "g1",
      "tag": "motor_speed",
      "value": 1500,
      "type": "int32",
      "quality": 0,
      "timestamp": "2024-09-08T10:30:00.987654321Z"
    }
  }
}
```

::: tip 按驱动过滤
如需仅获取单个驱动的标签值，使用 `GET /drivers/{name}/tags`，详见[驱动管理](./drivers)。
:::

### DataPoint 字段说明

| 字段 | 类型 | 说明 |
|:---|:---|:---|
| `driver` | string | 采集该值的驱动名称 |
| `device` | string | 设备标识。普通采集驱动未提供子设备时为 `""`，与其他设备分开计入点位身份 |
| `group` | string | 采集分组名称 |
| `tag` | string | 标签名称 |
| `value` | any | 标签值 |
| `type` | string | 数据类型枚举（`DataType` 实现了自定义 `MarshalJSON`/`UnmarshalJSON`）：序列化为可读字符串 `bool, int8, int16, int32, int64, uint8, uint16, uint32, uint64, float32, float64, string, bytes`。反序列化同时接受字符串（如 `"float32"`）和整数形式（`9` = float32） |
| `quality` | int | 数据质量枚举（`Quality` 为 `int`，按整数序列化）：`0=good, 1=bad, 2=uncertain` |
| `timestamp` | string (RFC 3339) | 采集时间戳 |
| `is_stale` | bool | 数据是否陈旧（超过引擎 `stale-threshold` 未更新），仅在启用陈旧检测时出现 |
| `metadata` | object | 附加元数据（可选） |

### 示例

```bash
curl http://localhost:9090/tags \
  -H "Authorization: Bearer corec-secret-token"
```

---

## 按身份读取最新值 — `GET /tags/snapshot` {#point-snapshot}

```http
GET /tags/snapshot
GET /tags/snapshot?driver=plc-a
```

成功响应为 `200 OK`，带 `Cache-Control: no-store`。`points` 按 `(driver, device, tag)` 排序，每个身份最多一条，字段与上面的 `DataPoint` 相同。

```json
{
  "scope": { "driver": "" },
  "complete": true,
  "points": [
    { "driver": "plc-a", "device": "", "group": "", "tag": "temp", "value": 21, "type": "int16", "quality": 0, "timestamp": "2026-01-01T00:00:00Z" },
    { "driver": "plc-b", "device": "", "group": "", "tag": "temp", "value": 35, "type": "int16", "quality": 0, "timestamp": "2026-01-01T00:00:00Z" }
  ]
}
```

- `scope.driver` 为空字符串表示全缓存；指定驱动时回显其名称。没有缓存值时返回 `points: []`，包括不存在的驱动。
- `complete: true` 表示已遍历该范围的缓存，不表示所有已配置的点都已采集，也不是跨驱动的原子时间截面。不会触发设备读取。
- 对账使用与 `/tags/stream` 相同的三元组。只有完整且范围与请求一致的响应才能移除范围内缺失的点。请求期间收到的实时更新应保留到下一次对账。
- 只接受无参数或一个非空 `driver`。重复、为空或含其他筛选参数返回 `400`。引擎未实现可选 `core.PointSnapshotProvider` 时返回 `501`。旧服务可能返回 `404`；按名称聚合的 `/tags` 只能补充已知值，不能证明其他身份已被删除。

## 点表目录 — `GET /tags/catalog`

返回**已配置点位**的清单（不是最新值）：用于核对点表、生成配置草稿或回答"这个驱动配了哪些点"。不含驱动/传输的 `settings`，也不含任何凭据。

### 请求

```http
GET /tags/catalog?driver=plc1&limit=100&cursor=
```

| 参数 | 说明 |
|:---|:---|
| `driver` | 只看某个驱动 |
| `limit` | 每页条数，默认 200，上限 500 |
| `cursor` | 上一页返回的 `next_cursor`；省略表示第一页 |

### 响应

```json
{
  "tags": [
    { "driver": "plc1", "name": "temp", "address": "40001", "type": "float32", "interval": "1s" },
    { "driver": "plc1", "name": "press", "address": "40002", "type": "float32", "protect": "read-only" }
  ],
  "total": 2
}
```

| 字段 | 说明 |
|:---|:---|
| `tags[].driver` / `name` | 点位身份 |
| `tags[].address` / `type` | 设备地址与数据类型 |
| `tags[].group` / `interval` | 分组与采集周期（可选） |
| `tags[].scale` / `offset` / `deadband` | 变换与抑制参数（可选） |
| `tags[].protect` | 写保护声明（`read-only` 等） |
| `total` | 过滤后的点位总数 |
| `next_cursor` | 还有下一页时给出 |

`limit` 非正整数、`cursor` 非非负整数 → `400`；无活动配置 → `503`。

## 入站解析预览 — `POST /ingest/preview` {#ingest-preview}

用调用方提供的样本离线运行入站解析器，返回一个 `DataPoint`。不创建驱动或传输、不连接设备或 Broker、不发布数据、不进入引擎缓存或规则管道，也不读取或修改活动配置。该端点不是连通性测试。

### 请求

```http
POST /ingest/preview
Content-Type: application/json
```

```json {v-pre}
{
  "parser": {
    "type": "jsonpath",
    "driver": "gateway",
    "tag": "{{ .payload.name }}",
    "value": "{{ .payload.value }}",
    "data-type": "float64",
    "timestamp": "{{ .payload.ts }}",
    "timestamp-format": "unix"
  },
  "payload": "{\"name\":\"temperature\",\"value\":42.5,\"ts\":1700000000}",
  "topic": "plant/sensor"
}
```

| 字段 | 类型 | 必填 | 说明 |
|:---|:---|:---|:---|
| `parser` | object | 否 | 与传输 `settings.parser` 相同的解析设置；省略或 `null` 时使用 `default` 解析器。支持 `default`、`jsonpath`、`raw`，详见[Parser 配置](../guide/chained-core.md#parser-配置) |
| `payload` | string | 是 | 原始样本的字符串表示，JSON 载荷须作为字符串转义；允许空字符串，是否可解析由所选解析器决定 |
| `topic` | string | 否 | MQTT 主题上下文，供 <code v-pre>{{ .topic }}</code> 或 `tag-from-topic` 使用；默认空字符串 |

请求体必须是单个 JSON 对象，不接受其他顶层字段或尾随 JSON。`payload` 上限 64 KiB、`topic` 上限 4 KiB（均按 UTF-8 字节计算）；整个编码后的请求体仍受 1 MiB 上限约束。

### 响应

`200 OK` 返回 `{"point": <DataPoint>}`。解析行为与 MQTT/HTTP 入站路径一致：未提供时间戳时使用当前时间，`jsonpath` 时间戳无法解析时也回退到当前时间；原始标量转换保留运行时的回退语义（例如无效数值可转为零）。成功仅表示该解析器产生了可 JSON 序列化的点位，不代表配置、设备地址、规则或业务值有效；该端点不会执行整份配置的语义校验。

指定整数 `data-type` 时，解析器保留 64 位整数精度；客户端应避免将超出 JavaScript 安全整数范围的 JSON 数字转成普通 `number`。样本和返回点位可能含业务敏感数据，该端点不做内容脱敏。

| 状态码 | 说明 |
|:---|:---|
| `400 Bad Request` | 请求格式错误、缺失或非字符串 `payload`、未知解析器、样本解析失败，或结果含 `NaN`/无穷值等无法 JSON 序列化的内容 |
| `413 Request Entity Too Large` | 请求体、样本或主题超限 |
| `501 Not Implemented` | 嵌入式宿主未注入 `core.IngestPreviewer`；标准 `corec` 入口已装配纯解析实现 |

## 写入标签值

向指定设备的指定标签写入值。写入指令通过核心 `WriteTag` 方法转发至对应驱动的 `Write` 接口，不阻塞上行采集管道。

### 请求

```http
POST /write
Content-Type: application/json
```

#### 请求体 — WriteCommand

```json
{
  "driver": "plc1",
  "device": "192.168.1.10",
  "tag": "setpoint",
  "value": 50.0,
  "type": "float64"
}
```

| 字段 | 类型 | 必填 | 说明 |
|:---|:---|:---|:---|
| `driver` | string | 是 | 目标驱动实例名称 |
| `device` | string | 否 | 目标设备标识（当前未使用，保留字段） |
| `tag` | string | 是 | 目标标签名称 |
| `value` | any | 是 | 待写入的值（默认为**工程值**，见下方 scale 说明） |
| `type` | string \| int | 是 | 值的数据类型。接受可读字符串（如 `"float32"`，推荐）或整数形式（`10` = float64）。完整映射：`bool=0, int8=1, int16=2, int32=3, int64=4, uint8=5, uint16=6, uint32=7, uint64=8, float32=9, float64=10, string=11, bytes=12` |
| `raw` | bool | 否 | 默认 `false`。设为 `true` 时跳过 scale/offset 反演，把 `value` 按设备原始值直接编码（用于调试/原始报文下发场景） |

::: tip 与 scale/offset 的关系（写路径反演）
读取方向配置了 `scale`/`offset` 的标签，读取上报的是工程值（`原始值 × scale + offset`）。写入时默认接受**工程值**，驱动在编码前自动反演回原始值（`(value - offset) / scale`），保证读写往返一致：UI 显示 1.5（scale=0.01），下发 1.5，设备寄存器收到 150。需要直接写设备原始值的调试场景，传 `"raw": true`。`bool`/`string`/`bytes` 类型不参与变换，原样透传。
:::

::: warning 请求体超限
`POST /write` 与 `POST /write/batch` 超出全局请求体上限时读取请求体失败，返回 `500`（脱敏 `internal server error`）。
:::

::: warning 省略 `type` 会被 400 拒绝
`type` 是必填字段：请求体缺失 `"type"` 键时返回 `400 Bad Request` 与错误信息 `"type" is required (one of: bool, int8, …)`。此校验在 API 边界执行。MQTT 命令通道（反向流）不受此校验影响，其载荷契约仍按[传输配置](../config/transports.md#命令认证与防重放)执行。
:::

### 响应

#### 写入成功 — `200 OK`

```json
{
  "success": true
}
```

#### 目标不存在或未连接 — `400 Bad Request`

错误信息中含 `not found` / `not connected`（如驱动名写错、目标驱动未连接）时返回 `400`，并**原样携带**该错误信息（可由调用方修复）：

```json
{
  "error": "driver not found: plc1"
}
```

#### 其他写入失败 — `500 Internal Server Error`

其余失败（驱动内部错误、通信异常等）可能包含设备地址等内部细节，仅记录在服务端日志中，响应体返回脱敏的通用错误：

```json
{
  "error": "internal server error"
}
```

#### 请求格式错误 — `400 Bad Request`

```json
{
  "error": "invalid character 'x' looking for beginning of value"
}
```

### 批量写入 — `POST /write/batch`

一次提交一组写入指令，**顺序执行、逐条返回结果**——部分失败不影响后续指令。每条尝试记入写入审计历史；与单条 API 写一致——失败不重试、不进死信队列（死信仅作用于反向流指令）。

```json
{
  "writes": [
    { "driver": "plc1", "tag": "setpoint", "value": 50.0, "type": "float64" },
    { "driver": "plc1", "tag": "motor_enable", "value": true, "type": "bool" }
  ]
}
```

| 状态码 | 说明 |
|:---|:---|
| `200 OK` | 至少一条成功（含部分失败）；`results` 按请求顺序逐条返回，`succeeded`/`failed` 汇总 |
| `422 Unprocessable Entity` | 全部失败（请求合法、设备层面全部拒绝）——与 2xx 部分成功区分 |
| `400 Bad Request` | 空数组、超过 128 条、JSON 非法、或任一元素缺失 `type`（错误信息形如 `writes[N]: "type" is required …`，整批拒绝、不执行任何写入） |

**响应示例**：

```json
{
  "results": [
    { "success": true },
    { "success": false, "error": "modbus: device rejected" }
  ],
  "succeeded": 1,
  "failed": 1
}
```

::: warning 顺序性与体积上限
指令**严格按数组顺序执行**；单批上限 128 条，更大批次拆分为多个请求。
:::

### WriteResult 字段说明

| 字段 | 类型 | 说明 |
|:---|:---|:---|
| `success` | bool | 写入是否成功 |
| `error` | string | 错误信息（仅失败时出现） |

### 示例

::: code-group

```bash [curl]
curl -X POST http://localhost:9090/write \
  -H "Authorization: Bearer corec-secret-token" \
  -H "Content-Type: application/json" \
  -d '{
    "driver": "plc1",
    "device": "192.168.1.10",
    "tag": "setpoint",
    "value": 50.0,
    "type": "float64"
  }'
```

```bash [写入布尔值]
curl -X POST http://localhost:9090/write \
  -H "Authorization: Bearer corec-secret-token" \
  -H "Content-Type: application/json" \
  -d '{
    "driver": "plc1",
    "device": "192.168.1.10",
    "tag": "motor_enable",
    "value": true,
    "type": "bool"
  }'
```

```bash [写入整数]
curl -X POST http://localhost:9090/write \
  -H "Authorization: Bearer corec-secret-token" \
  -H "Content-Type: application/json" \
  -d '{
    "driver": "plc2",
    "device": "192.168.1.20",
    "tag": "target_speed",
    "value": 3000,
    "type": "int32"
  }'
```

:::

### 反向控制流程

```
API POST /write  →  Engine.WriteTag(cmd)  →  Driver.Write([]cmd)  →  设备
```

`POST /write`（及 `/write/batch`）在 HTTP 处理中**同步单次执行**：调用 `Engine.WriteTag` 转发至对应驱动的 `Write` 方法，结果立即返回给调用方——失败不重试、也不进入死信队列，由调用方决定后续动作。写路径不占用采集 goroutine，不影响上行数据流。

**重试与死信队列仅作用于反向流指令**（`source=command`，即经传输命令通道（如 MQTT command-topic）到达的写指令）：引擎在独立 goroutine 中按 `global.engine.write-retry-count`（默认 3）做指数退避重试（100ms 起步、上限 2s，总尝试次数 = 重试次数 + 1）；判定为永久性错误的指令（未知标签、只读区域、类型不匹配等配置类错误）跳过剩余重试立即进入死信队列，重试耗尽的指令同样进入死信队列。可通过 `GET /write/failed` 查询死信队列中的失败指令。

两条路径的每次写尝试（成功与失败）均会记入写入审计历史，可通过 [`GET /write/history`](#查询写入审计历史) 查询。

---

## 查询失败写入指令

查询死信队列中最终失败的写入指令：重试耗尽、永久性配置类错误、入站丢弃、传输移除前未派发等。死信队列在内存中维护，上限 1000 条，超出时驱逐最旧条目；配置 `global.engine.dead-letter-path` 后，条目会同时追加写入 JSONL 文件并在进程启动时回放（重启不丢失）。

### 请求

```http
GET /write/failed
GET /write/failed?source=ingress
```

`?source=` 选择要查询的死信来源（默认 `engine`）：

| `source` | 说明 |
|:---|:---|
| `engine`（默认） | 引擎死信队列——反向流中最终失败的写指令（重试耗尽、永久性配置类错误、传输移除前未派发等） |
| `ingress` | **入站丢弃**——命令到达传输时因命令通道满而被丢弃的指令（如 MQTT command-topic 消费洪峰）。条目带 `transport` 字段标明丢弃它的传输 |

未知 `source` 值返回 `400 Bad Request`。死信深度与累计入队数也可经 `corec_dead_letter_queue_size` / `corec_dead_letter_pushed_total` 指标监控（入站丢弃量见 `corec_transport_dropped_commands_total`）。

### 响应

`200 OK`

```json
{
  "failed_writes": [
    {
      "command": {
        "driver": "plc1",
        "device": "192.168.1.10",
        "tag": "setpoint",
        "value": 50.0,
        "type": "float64"
      },
      "error": "modbus: connection refused",
      "failed_at": "2024-09-08T10:30:05.123456789Z",
      "attempts": 4
    }
  ],
  "count": 1
}
```

### DeadLetterEntry 字段说明

| 字段 | 类型 | 说明 |
|:---|:---|:---|
| `command` | object | 原始 `WriteCommand`（driver, device, tag, value, type） |
| `error` | string | 最后一次失败的错误信息（入站丢弃为丢弃原因，如 `command channel full at ingress`；传输被移除时为 `transport removed before dispatch`） |
| `failed_at` | string (RFC 3339) | 进入死信队列的时间 |
| `attempts` | int | 写入尝试次数：重试耗尽类为 `write-retry-count + 1`，永久性错误类为实际尝试次数；入站丢弃、传输移除前未派发等**从未执行写入**的条目为 `0` |
| `transport` | string | 仅 `source=ingress` 时出现：丢弃该命令的传输实例名 |

### 示例

```bash
curl http://localhost:9090/write/failed \
  -H "Authorization: Bearer corec-secret-token"
```

---

## 查询写入审计历史

返回写入审计历史（audit trail）：最近 **1000** 条写入尝试，**成功与失败均记录**，按时间新→旧排列。

与 `GET /write/failed` 的区别：死信队列保留反向流中最终失败的写指令（重试耗尽、永久性配置类错误、入站丢弃、传输移除前未派发等）；审计历史是"最近发生了哪些写"的完整有界记录，每一条**尝试**记一条（反向流指令重试时，每次重试各记一条）。

### 请求

```http
GET /write/history
GET /write/history?driver={name}&tag={substr}
GET /write/history?since={rfc3339}&limit={n}
```

#### 查询参数

| 参数 | 类型 | 必填 | 说明 |
|:---|:---|:---|:---|
| `driver` | string | 否 | 只返回该驱动的写记录（精确匹配） |
| `tag` | string | 否 | 标签**子串**匹配 |
| `since` | string (RFC 3339) | 否 | 只返回该时刻**及之后**的记录（如 `2026-10-20T12:00:00Z`；非法值返回 400） |
| `limit` | int | 否 | 最多返回前 n 条（新→旧截断）；无法解析、负数或不小于结果长度的值被忽略（返回全量） |

参数可组合，过滤在服务端完成。

### 响应

`200 OK`

```json
{
  "writes": [
    {
      "timestamp": "2024-09-08T10:30:01Z",
      "driver": "plc1",
      "device": "",
      "tag": "target_speed",
      "value": 3000,
      "type": "int32",
      "success": true,
      "source": "api-batch",
      "remote": "192.168.1.50:53413"
    },
    {
      "timestamp": "2024-09-08T10:30:00.123456789Z",
      "driver": "plc1",
      "device": "192.168.1.10",
      "tag": "setpoint",
      "value": 50.0,
      "type": "float64",
      "success": true,
      "source": "api",
      "remote": "192.168.1.50:53412"
    },
    {
      "timestamp": "2024-09-08T10:29:58.987654321Z",
      "driver": "plc1",
      "device": "192.168.1.10",
      "tag": "motor_enable",
      "value": true,
      "type": "bool",
      "success": false,
      "error": "modbus exception code 3",
      "source": "command"
    }
  ],
  "count": 3
}
```

### WriteAuditEntry 字段说明

| 字段 | 类型 | 说明 |
|:---|:---|:---|
| `timestamp` | string (RFC 3339) | 该次写尝试的记录时间 |
| `driver` | string | 目标驱动实例名称 |
| `device` | string | 目标设备标识（常为空字符串） |
| `tag` | string | 目标标签名称 |
| `value` | any | 实际写入的值 |
| `type` | string | 值的数据类型（`DataType`，按字符串序列化） |
| `success` | bool | 该次尝试是否成功 |
| `error` | string | 失败信息（仅失败时出现） |
| `source` | string | 写来源：`api`（`POST /write` 直写）、`api-batch`（`POST /write/batch` 批量写，逐条各记一条）或 `command`（反向流指令，即 MQTT/HTTP 命令通道触发的写） |
| `remote` | string | `source=api` / `api-batch` 时为调用方网络地址（`r.RemoteAddr`）；命令通道不提供可信对端地址，此字段为空时省略 |
| `raw` | bool | `true` 表示该写跳过了 scale/offset 反演（记录的 `value` 即设备原始值）；默认省略（`value` 为工程值） |

::: info 审计来源
同一页可同时包含三种来源。HTTP 处理器在解码后覆盖请求中的 `source` 和 `remote`：`POST /write` 标记为 `api`，`POST /write/batch` 的每一项标记为 `api-batch`，地址均取自 `r.RemoteAddr`。批量写入即使全部失败（`422`），每次尝试也分别留痕。引擎命令监听器将传输通道收到的指令统一标记为 `command`。
:::

::: warning 历史边界
审计历史默认为内存环形缓冲（上限 1000 条，超出驱逐最旧条目）：跨配置 reload 存活，**进程重启后清空**。配置 `global.engine.write-audit-path` 后逐条追加 JSONL 落盘，并在重启时回放最近记录。
:::

### 引擎不支持时 — `501 Not Implemented`

当引擎未实现可选角色接口 `core.WriteAuditor`（如测试替身、第三方 Engine 实现）时返回：

```json
{
  "error": "write history not supported by this engine"
}
```

### 示例

```bash
curl http://localhost:9090/write/history \
  -H "Authorization: Bearer corec-secret-token"
```
