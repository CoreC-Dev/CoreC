---
title: MCP 服务
description: 用 corec-mcp 查询 CoreC 的状态、点位和规则；默认只读，写点需要明确的目标、单位和驱动版本。
layout: doc
outline: [2, 3]
---

# MCP 服务

`corec-mcp` 是独立的 [Model Context Protocol](https://modelcontextprotocol.io) 服务。它通过本地 **stdio** 接收按行分隔的 JSON-RPC 消息，用 API secret 访问指定 CoreC 实例的 REST 控制面。它不直接连接设备，也不在调用之间缓存点值、审批或写入结果。

**默认只读**。可以查驱动、点值、告警、规则和诊断证据，也可以校验候选配置、隔离试算表达式。`-allow-write` 只开启进程级写入入口，**不代表操作员批准了任何动作**。没有独立的逐次确认和执行策略时，请保持只读。

## 安装与启动

```bash
go build -o corec-mcp ./cmd/corec-mcp

# 在启动环境中设置 COREC_API_SECRET
./corec-mcp -url http://127.0.0.1:8080
```

| 参数 | 说明 |
|:---|:---|
| `-url` | 必填，控制面 HTTP 或 HTTPS 基址，不含凭据、查询串或片段。每个进程固定访问一个基址 |
| `-secret` | API secret；省略时读取 `COREC_API_SECRET`。缺少有效值时拒绝启动。优先通过启动环境传入，避免进入命令行和历史记录 |
| `-timeout` | 单次 HTTP 请求的超时，不是整次工具调用的总时限 |
| `-allow-write` | 列出写类工具，并允许通过预检的 `write_tag`；不提供身份审批、白名单或撤销 |

客户端配置示例（由启动环境提供 `COREC_API_SECRET`）：

```json
{
  "mcpServers": {
    "corec": {
      "command": "/opt/corec/bin/corec-mcp",
      "args": ["-url", "http://127.0.0.1:8080"]
    }
  }
}
```

仅允许可信的本地客户端启动进程。确认基址和凭据属于同一站点；跨不可信网络使用 HTTPS。返回的遥测、规则和配置结构仍可能含有业务敏感信息，读取许可不等于向外部模型发送的许可。

## 查询点位

| 工具 | 请求 | 用途 |
|:---|:---|:---|
| `list_tags` | `GET /tags/snapshot` | 查缓存观测。`driver`、`device` 精确匹配；`tag` 匹配点名子串 |
| `read_tag` | `GET /tags/snapshot` | 必须给出精确的 `driver` 和 `tag`；有多个设备时还需给出 `device` |
| `get_tags_catalog` | `GET /tags/catalog` | 查配置目录：点名、地址、类型、分组、采样周期、变换与写保护，不含实时点值 |

例如，同一驱动下的 A、B 设备都报告 `temp`。先用 `list_tags` 查看候选，再把下面的对象作为 `read_tag` 的 `arguments`：

```json
{"driver":"plc","device":"A","tag":"temp"}
```

- 快照请求只向服务端传可选的 `driver`。适配器核对响应范围，再精确筛选设备和点名。可选条件不用时应省略，不能传空白、`null` 或错误类型。`read_tag` 拒绝多候选，不以返回顺序挑选设备。
- `tags` 在点名唯一时以点名为键；如有重名，则用 `[driver,device,tag]` 的 JSON 字符串作键。以点内的身份字段为准。`matched` 和 `returned` 是匹配与返回条数，`source` 是数据来源。
- `list_tags` 可传整数 `limit`（1–50），在应用全部筛选后限制展示行数。省略时保留客户端原有行为：MCP 不主动截断，Dashboard 助手最多展示 50 行。`matched` 是已知匹配数，`returned` 是实际展示数；截断时 `complete:false`。要查看未展示的值，请缩小筛选范围。
- 只指定 `limit` 或同时指定 `driver` 时，MCP 会向服务端请求[只读列表](/api/data#point-snapshot)。服务端不支持该格式时仍可从原快照提取。带设备或点名的筛选、精确读取与写入预检都不使用列表前缀。
- `complete:true` 仅表示该范围的**缓存快照**完整。空结果不是“没有配置”，也不是设备离线的证明。判断观测能否使用还需检查 `quality`、`timestamp`、`is_stale`。这不是一次现场读回。
- 只有快照端点返回 HTTP 404 或 501，读工具才尝试 `GET /tags`。这个按名称索引的视图总是标注 `complete:false`，不能证明唯一性或不存在。鉴权失败、超时、范围错配、重复身份和损坏的响应不会触发降级。部分快照不能用作写入依据。
- 目录按 `next_cursor` 翻页，保持相同的 `driver` 筛选条件。配置变化后需要重新读取。适配器保留 JSON 整数原文；客户端也必须无损解析，不能把已经舍入的数用于精确比较或写入。

## 其他只读工具

| 工具 | 映射 | 说明 |
|:---|:---|:---|
| `list_drivers` | `GET /drivers` | 驱动清单、状态和点位数 |
| `driver_status` | `GET /drivers/{name}` | 单个驱动的状态、计数和写入能力；核对 `can_write`、`write_route`、`write_revision` |
| `list_paused_drivers` | `GET /drivers/paused` | 暂停采集的驱动 |
| `list_alerts` | `GET /alerts` | 活动告警及确认状态。`active_count`、`acked_count`、`unacked_count` 为筛选后计数，`total_active`、`total_acked` 为返回集合的总计数 |
| `list_transports` | `GET /transports` | 传输清单、连接状态、发布计数和队列深度 |
| `transport_status` | `GET /transports/{name}` | 单个传输详情 |
| `get_stats` | `GET /stats` | 引擎状态、运行时长、读写及丢弃计数、点速率 |
| `list_rules` | `GET /rules` | 保留 `match`、`action`、`target`、镜像 `targets`、`continue`、`disabled`、`priority` 和计数。缺失不补默认值；规则和命中计数不证明送达 |
| `failed_writes` | `GET /write/failed` | 按驱动、点位或来源查询死信。不是某次写入的回执 |
| `diagnostics_snapshot` | `GET /diagnostics/snapshot` | 按主体和窗口收集状态、调度、告警、规则、写历史、死信、延迟等有限证据；不可用不等于没有发生 |
| `get_configs` | `GET /configs/projection` | 配置脱敏投影，凭据用占位符替代。可用 `scope`、`name` 收窄范围，不提供 `/configs/raw` |
| `validate_configs` | `POST /configs/validate` | `payload` 为完整候选配置文本；只校验，不应用 |
| `preview_rules_batch` | `POST /rules/preview/batch` | 隔离试算一条完整表达式，不修改活动规则、不执行动作、不发布数据 |

### 如何解读校验和试算

工具的 `result.content` 中是文本。`result.isError` 省略或为 `false` 时可读取业务结果，**不表示配置有效或断言通过**。`isError:true` 表示请求失败、证据不可用或控制未确认；它不是自动重试指令。无效的协议请求与不可见工具使用 JSON-RPC 错误通道。

`validate_configs` 只接受结构有效的校验结论。HTTP 400 且正文明确给出 `valid:false` 表示校验完成、配置不合法；只有请求错误、缺少布尔 `valid` 或响应矛盾时是工具错误，不能判定配置是否合法。成功校验也不等于已应用。响应可包含 `warnings`、`restart_required` 和 `env_materialization`。

`preview_rules_batch` 接受 `{match, cases:[{point, expected?}]}`，字段见[批量试算 API](../api/rules.md#批量试算-post-rules-preview-batch)。样本须匹配声明的具体类型，大整数需显式声明 `int64` 或 `uint64`。不能把被截断的表达式当作整条规则验证。

- `compile_error` 表示整批未运行，`evaluated:0`，`unavailable` 是未运行的样本数。没有逐例匹配结论。
- 逐例 `error` 表示求值失败，不是期望不符。只有求值成功且提供了 `expected`，才能用 `ok` 判断是否符合期望。
- `expected:false` 要求不匹配；省略 `expected` 时只观察 `matched`，即使 `ok:true` 也没有验证业务预期。单式试算不能证明实际路由或传输结果。

## 控制与回执

只读模式不列出写类工具，调用它们会得到未知工具错误。指定 `-allow-write` 后，`tools/list` 还会列出以下工具：

| 工具 | 执行边界 |
|:---|:---|
| `write_tag` | 核实能力、配置目录、目标快照和驱动版本后，才可发送一次 `POST /write` |
| `pause_driver`、`resume_driver` | 只有驱动名，不能绑定经核实的驱动实例；返回 `unsent`，不发送控制请求 |
| `ack_alert` | 只有告警键，不能绑定这一次告警发生；返回 `unsent`，不发送控制请求。确认告警也不等于恢复 |

### 写点前确认什么

由调用方在执行前确认**站点、驱动、设备、点位、地址、类型、数值、单位、变换和版本**。适配器无法判断是谁批准了请求。未得到批准或不能确认这些信息时，不调用写入工具。

1. 用 `driver_status` 核对目标已连接、可写，读取路由和 `write_revision`。用目录与缓存快照复核目标。`device-tag` 必须传精确的非空 `device`；`driver-tag` 必须省略 `device`。
2. `write_tag` 必填 `driver`、`tag`、`type`、`value`、`raw` 和已核对的 `write_revision`。`raw:true` 是设备原值，`raw:false` 是工程值，由引擎逆变换。不能用字符串代替布尔值。整数用对应位宽的 JSON 整数，`bytes` 用规范的标准 Base64。缩放整数寄存器可接收 `float64` 工程值，但逆变换必须得到可精确编码的整数。
3. 执行时重新读取驱动状态、该驱动的全部目录页和完整快照。路由不符、能力缺失、版本变化、身份不唯一、只读、类型或范围不符、预检不完整都会停止。设备路由必须有对应观测；无设备路由仅在配置为 `write-only` 时允许缺少该点观测。不会改用新版本、替换单位或省略设备继续执行。
4. 适配器在发送时生成 `request_id`，不接受调用方指定。引擎在分派前核对随命令传入的 `write_revision`，并执行写保护与限速。适配器不跟随重定向，不自动重发控制命令。

### 收到回执后怎么办

控制结果是 JSON 文本，含 `outcome`、`note`，尝试发送后还含 `request_id`；收到 HTTP 状态时含 `http_status`。**HTTP 200 也可能是拒绝或未知。**

| `outcome` | `isError` | 含义与下一步 |
|:---|:---|:---|
| `unsent` | `true` | 未向设备分派。检查参数、预检或取消原因。若控制面因版本前提不成立而返回 412，HTTP 请求已发出，需重新核实目标 |
| `rejected` | `true` | 控制面明确拒绝（如限速），或相同请求号的驱动回执明确失败且未标记未知。检查权限、目标和命令 |
| `unknown` | `true` | 可能已生效。包括发出后取消、超时、响应损坏、请求号缺失或不符、`outcome_unknown:true`、结果矛盾等。保留请求号并交给操作员查证，禁止自动重发 |
| `confirmed` | 省略或 `false` | 收到同一请求号且无矛盾的 `success:true` 驱动确认。**不是现场回读**；验证效果还需独立的、带时间和质量的现场观测 |

用 `notifications/cancelled` 的 `params.requestId` 指向原 JSON-RPC 请求可停止等待。写入发出后取消不等于撤销。丢失连接或未收到可信回执时不能假定未执行。

用 `GET /write/history?request_id=…` 在控制面关联写历史。`request_id` **不是幂等键**。历史有保留范围，查不到记录或死信为空都不能证明未执行。记录中的 `source: api` 不区分 MCP、Dashboard 或普通 API 调用，也不证明批准人身份。

## 资源与提示词

| 资源 URI | 内容 |
|:---|:---|
| `corec://config/projection` | 配置脱敏投影（默认 `scope=all`） |
| `corec://diagnostics/snapshot` | 诊断证据包，可带 `driver`、`transport`、`tag`、`since`、`until`、`include`、`limit` 查询参数 |

`resources/read` 每次向控制面取数。`prompts/list` 和 `prompts/get` 提供 `diagnose_no_data` 提示词，参数为 `driver`。它要求先收集诊断证据、引用证据标识，再区分事实与假设，不授予额外权限。

工具、资源和提示词通过同一条 stdio 出口。已知凭据字段和认证头被遮盖，端点只保留来源，错误字段使用固定摘要。排查错误时结合控制面和服务端日志，不依赖模型还原被隐藏的文本。

## 验证与工具契约同步

下面的命令只读取工具清单，不向控制面发送请求：

```bash
printf '%s\n' '{"jsonrpc":"2.0","id":1,"method":"tools/list"}' | ./corec-mcp -url http://127.0.0.1:8080
```

CoreC 和 Dashboard 是同一 REST 控制面的不同客户端。共享清单描述参数、读写分类、风险和 REST 映射，不保证两端的执行策略、审批或证据处理相同。用本地模拟控制面验证 MCP 实际请求和结果：

```bash
go test -race ./cmd/corec-mcp
```

变更工具定义后，重新生成 `cmd/corec-mcp/tools_manifest.json`，同步 Dashboard 的 `src/features/assistant/tools.contract.json` 并检查一致性：

```bash
go test ./cmd/corec-mcp -run TestToolsManifest -update
cp cmd/corec-mcp/tools_manifest.json ../CoreC-Dashboard/src/features/assistant/tools.contract.json
node scripts/check-tools-parity.mjs
```
