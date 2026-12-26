---
title: MCP 服务
description: corec-mcp — 把运行中的 CoreC 实例暴露为 AI 智能体可调用的工具集，默认只读。
layout: doc
outline: [2, 3]
---

# MCP 服务

`corec-mcp` 是**独立可执行文件**，把运行中的 CoreC 实例按 [Model Context Protocol](https://modelcontextprotocol.io) 暴露给 AI 智能体（Claude Desktop、各类 IDE 编程助手、自建 agent）。智能体据此能"看懂现场"：列设备、查状态、读点位值、看告警；显式开启后可下发写入。

`corec-mcp` **无状态、只做转发**：它不连接任何设备、不缓存任何点位、不持有调度状态，每个工具调用就是一次带 API secret 的 HTTP 请求；引擎侧的写保护、限速和审计约束与 REST 一致，MCP 响应经安全出口净化：

- 点位写保护（`protect: read-only` 被拒，MCP 仅返回固定错误摘要）；
- 指令限速（`write-min-interval` 撞窗返回 `429`，**不排队**）；
- 审计留痕（每次写入照常进 `GET /write/history`）；
- 缺 secret 拒绝启动（fail-closed）。

## 安装与启动

```bash
go build -o corec-mcp ./cmd/corec-mcp
```

```bash
# 只读（默认）：智能体可以看，不能动
./corec-mcp -url http://127.0.0.1:8080 -secret "$COREC_API_SECRET"

# 受控写入：额外暴露写类工具
./corec-mcp -url http://127.0.0.1:8080 -secret "$COREC_API_SECRET" -allow-write
```

| 参数 | 说明 |
|:---|:---|
| `-url` | CoreC 控制面地址，**必填**（如 `http://127.0.0.1:8080`） |
| `-secret` | API secret；省略时读环境变量 `COREC_API_SECRET`；两者都空则拒绝启动 |
| `-allow-write` | 暴露写类工具（默认只读） |
| `-timeout` | 单次控制面请求超时，默认 `30s` |

传输为 **stdio**（按行分隔、每行一个 JSON-RPC 2.0 消息），是本地 MCP 客户端的标准方式。

## 工具面

读类工具（始终可见）：

| 工具 | 映射 | 说明 |
|:---|:---|:---|
| `list_drivers` | `GET /drivers` | 驱动清单：类型、状态、点位数 |
| `driver_status` | `GET /drivers/{name}` | 单个驱动状态（连接态、读取/错误/重连计数、点位数） |
| `list_tags` | `GET /tags?driver=&tag=` | 点位最新值，可按驱动、标签名子串过滤 |
| `read_tag` | `GET /tags?driver=<d>&tag=<t>` | 精确匹配驱动和点名。无精确缓存时返回空 `tags`，不将相似点当作结果；同名设备需另查完整快照 |
| `get_tags_catalog` | `GET /tags/catalog?driver=&limit=&cursor=` | 已配置点位目录：地址、类型、采集周期、变换与写保护；不含实时值、连接设置或凭据，按 `next_cursor` 翻页 |
| `list_alerts` | `GET /alerts` | 活动告警及确认状态。`active_count`、`acked_count`、`unacked_count` 是筛选后数量，`total_active`、`total_acked` 是全实例数量 |
| `list_paused_drivers` | `GET /drivers/paused` | 当前被暂停采集的驱动 |
| `get_configs` | `GET /configs/projection?scope=&name=` | 配置的脱敏投影：驱动/传输/规则结构与标签保留，凭据替换为占位符并在 `redacted` 列出路径；`/configs/raw`（明文凭据）不对智能体开放 |
| `list_transports` | `GET /transports` | 传输清单：类型、状态、发布/失败计数、队列深度 |
| `transport_status` | `GET /transports/{name}` | 单个传输详情 |
| `get_stats` | `GET /stats` | 引擎统计：状态、运行时长、读写/错误/丢弃计数、点速率 |
| `list_rules` | `GET /rules` | 规则清单：表达式、动作、优先级、启停状态、命中/未命中计数 |
| `failed_writes` | `GET /write/failed?source=` | 死信写入（重试耗尽），可按驱动/点位/来源过滤 |
| `diagnostics_snapshot` | `GET /diagnostics/snapshot` | 聚合证据包：状态、规则计数、调度、点位、告警、死信、写历史、延迟与数据年龄；`stats` / `dlq` 是别名，日志历史报告不可用 |
| `validate_configs` | `POST /configs/validate` | dry-run 校验候选配置，返回 valid/invalid 与错误摘要；不改任何状态 |
| `preview_rules_batch` | `POST /rules/preview/batch` | 单条表达式对多组样本隔离试算，逐项返回 `matched` / `ok` / `error`；不更改活动规则、不发布数据、不执行动作 |

`get_configs` 的 `scope` 可选 `all`（默认）、`global`、`drivers`、`transports`、`rules`；`name` 把驱动/传输/规则收窄到单个实体名。投影里的 `config_digest` 是对完整配置（含凭据）的哈希，可用来判断两次读取是否对应同一份配置，而不会暴露值。

`get_tags_catalog` 每次只取一页；将响应的 `next_cursor` 原样带入下一次调用，并保持相同的驱动过滤条件。配置改变后应从第一页重新读取。

`preview_rules_batch` 接受 `{match, cases:[{point, expected?}]}`，样本数量与字段见[批量试算 API](../api/rules.md#批量试算-post-rules-preview-batch)。`expected:false` 与省略 `expected` 不同：前者检查表达式是否不匹配，后者只取得实际结果。编译错误、逐例求值错误和期望不一致均是正常响应（`isError=false`），HTTP 鉴权、限流、请求格式错误或服务不可用仍为工具错误。

### 工具契约同步

CoreC 的 `cmd/corec-mcp/tools.go` 是工具定义来源；生成测试从中产出 `cmd/corec-mcp/tools_manifest.json`，包括标题、参数 schema、读写分类、危险等级和 REST 映射。Dashboard 仓库 vendored 同一份 `src/features/assistant/tools.contract.json`，两侧的 parity 检查比对完整字段与契约摘要。变更工具时，先更新 Go 定义并运行 `go test ./cmd/corec-mcp -run TestToolsManifest -update`，再同步 Dashboard 契约并运行两侧检查；不要维护独立的工具元数据副本。`class` 和兼容字段 `write` 必须一致，校验配置的 POST 请求仍属于只读工具。

写类工具（**仅** `-allow-write` 时可见；不开时连工具 definition 都不下发，智能体无法知道它们存在）：

| 工具 | 映射 | 说明 |
|:---|:---|:---|
| `write_tag` | `POST /write` | 写点位；写保护与限速在引擎侧强制，智能体绕不过 |
| `pause_driver` | `POST /drivers/{name}/pause` | 暂停采集（保持连接） |
| `resume_driver` | `POST /drivers/{name}/resume` | 恢复采集 |
| `ack_alert` | `POST /alerts/ack` | 确认告警（不立即清除，静默满窗口才清除） |

工具与资源通过同一条 stdio 安全出口。响应保留可用的状态与遥测数据；已知凭据字段和头部被替换，端点只保留 scheme 与 host，错误自由文本改为固定摘要。非 2xx 文本仍以前缀 `HTTP <code> <text>:` 标示状态，后续内容经过相同净化。

- `HTTP 429` 保留限速状态，调用方应退避而不要立即重试；
- 错误细节不通过 MCP 回显，需结合 REST 控制台或服务端日志排查；
- `HTTP 401` 标示 CoreC 鉴权失败，不会回显配置中的 secret。

### 文本之外的第二个通道：`isError`

文本里带原因，**并不等于**这次调用"成功返回了一句否定的话"。JSON-RPC 结果上还有一个布尔
`isError`，两者是不同的信息：

| `isError` | 含义 | 智能体的正确解读 |
|:---|:---|:---|
| `false` | 调用**发生了**，文本就是结果 | 这是答案，据此决定下一步 |
| `true` | 调用**没发生**（或无法判定其效果） | 不是答案；换条件、退避，或交给人工 |

这个区分不是形式主义。多数 MCP 客户端会把 `isError` 渲染成错误状态，并倾向重试，
而不去读文本。于是同样一段 `HTTP 400 ... valid:false`：

- 标 `true` → 模型以为**工具坏了**，重试或向人报告"CoreC 连不上"；
- 标 `false` → 模型以为**配置错了**，去改配置。

哪一个错，代价完全不同。

`validate_configs` 的 `400` 降级为 `isError=false`（校验结论"不合法"以文本返回）；其余非 2xx 一律 `true`。

写类工具：任何非 2xx（含 read-only `400`、限速 `429`、鉴权 `401`、`5xx`）都 `isError=true`，文本保留 HTTP 状态码与固定错误摘要；仅 `validate_configs` 的 `400` 降级为 `false` 并保留 `valid:false` 校验结论。

## 资源与提示词

除工具外，`corec-mcp` 还发布两个只读资源，客户端可以直接挂到对话里，不必调用工具：

| 资源 URI | 内容 |
|:---|:---|
| `corec://config/projection` | 配置脱敏投影（`GET /configs/projection?scope=all`） |
| `corec://diagnostics/snapshot?driver=&transport=&tag=&since=&until=&include=&limit=` | 诊断证据包；查询串可选，指向单个主体时带上 |

`resources/read` 每次实时向控制面取数，不缓存：读到的就是那一次请求的结果。

提示词（`prompts/list` / `prompts/get`）：

| 名称 | 参数 | 作用 |
|:---|:---|:---|
| `diagnose_no_data` | `driver`（必填） | 要求先读该驱动的诊断资源、逐条引用证据 id，再区分事实与假设并列出下一步 |

提示词只提供起始文本，不授予任何权限；模型仍然只能通过工具做事，工具集合仍受 `-allow-write` 控制。

## 客户端配置示例

以 Claude Desktop 的 `claude_desktop_config.json` 为例（MCP 标准 `mcpServers` 形状，其他客户端大同小异）：

```json
{
  "mcpServers": {
    "corec": {
      "command": "/opt/corec/bin/corec-mcp",
      "args": ["-url", "http://127.0.0.1:8080"],
      "env": { "COREC_API_SECRET": "${COREC_SECRET}" }
    }
  }
}
```

`secret` 走环境变量、不写进命令行参数：命令行会出现在进程列表（`ps`）与 shell 历史里。

## 安全边界（务必读）

1. **默认只读**。不开 `-allow-write`，写入工具既不可见、也不可调。
2. **凭证即权限**。`corec-mcp` 用你给的 API secret 说话，权限与 secret 完全相同。给智能体的 secret 若没有写保护兜底，就能改任何可写点——所以**至少用一个分配了 `protect: read-only` 点位的驱动做试点**，再谈放开写。
3. **不引入额外权限模型**。没有 MCP 侧的 ACL、审批流或白名单；需要这些，做法是给智能体一个**只授予部分驱动的 CoreC 实例**（独立部署、独立 secret），而不是在适配器里加一层谁都说不清的过滤。
4. **审计在引擎侧**。智能体写了什么点、什么值、什么时候，都在 `GET /write/history`（`source: api`），与人工 API 调用在同一条流里，不区分入口。
5. **别把它暴露到公网**。stdio 是本地传输；若要用 HTTP 传输，请把 `corec-mcp` 与 CoreC 一起放在同一个可信网络边界内，并对接入反向代理做认证。

## 与 Dashboard AI 助手的关系

官方 Dashboard（独立仓库 `CoreC-Dashboard`）在实例页内也有一个 AI 对话面板。它和 `corec-mcp` 是**同一个 REST 控制面的两个客户端**，不是两套权限：

| | `corec-mcp` | Dashboard AI 助手 |
|---|---|---|
| 运行位置 | 本地进程，stdio 给桌面 MCP 客户端 | 浏览器，`fetch` 直连你配置的 OpenAI 兼容端点 |
| 谁持 secret | 启动参数 / 环境变量 | 浏览器 localStorage（UI 明示披露） |
| 工具面 | 读类 + 写类（写类需 `-allow-write`），契约见两侧同步的工具清单 | 消费 CoreC vendored 工具契约，写类需用户显式开启 |
| 写操作 | `-allow-write` 默认关 | "允许写操作"默认关、刷新即回落，且每次写需人工确认 |

**对后端的影响：没有。** 助手不新增端点、不改鉴权、不改写保护；它产生的写入与人工 API、`corec-mcp` 的写入在引擎侧不可区分。

由此，以下约束属于 Dashboard 那一侧的实现，**不在 CoreC 里做**：

- 助手只能对**已连通**的实例工作——它复用 `/corec/:id/*` 下已有的连接上下文；`/`（实例选择页）没有活跃连接，放不下能真正执行的工具调用。
- provider 密钥存浏览器 localStorage，是 Dashboard 侧的凭据披露问题。
- Dashboard 侧使用 vendored 的 CoreC 工具契约；`make parity` 比较两侧的名称、schema、分类、危险等级、REST 映射与摘要。

CoreC 侧对任何 AI 客户端的立场不变：**它只是 `source: api` 的又一个写入者**，没有特权，也没有豁免。

## 验证

```bash
# 只读握手：返回的工具清单中没有任何写类工具
printf '%s\n' '{"jsonrpc":"2.0","id":1,"method":"tools/list"}' | ./corec-mcp -url http://127.0.0.1:8080
```

开 `-allow-write` 后同一命令应答中出现 `write_tag` / `pause_driver` / `resume_driver` / `ack_alert`。只读模式下调用写入工具会得到 `unknown tool`（工具根本不在清单里，而不是"调用被拒"）。

## 它不做什么

- **不缓存**：每次工具调用都是一次实时 HTTP 往返，无本地缓存；
- **不做软写入/自动重试**：非 2xx 保留 HTTP 状态并返回净化后的固定摘要，不自动重试；
- **不改变引擎语义**：不转义质量、不连点、不补心跳；
- 运维脚本、Dashboard、监控采集走 REST/WS；MCP 是同一控制面的另一个客户端。
