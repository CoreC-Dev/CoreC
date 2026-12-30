---
title: API 总览
description: CoreC RESTful API 与 WebSocket 接口总览，包含基础地址、认证方式、CORS、错误格式及全部端点索引。
---

# API 总览

CoreC 核心内置一套 RESTful API 与 WebSocket 实时流接口，用于驱动管理、数据读写、配置热更新、规则控制及运行时监控。API 服务通过配置项 `global.api.listen` 启动；该配置项未设置（空字符串）时不启动任何 API 服务，**没有默认监听地址**。配置监听地址后，启动时端口绑定或 TLS 证书加载失败将使进程退出，不会继续以无管理面的状态运行。

## 基础信息

| 项目 | 说明 |
|:---|:---|
| 协议 | HTTP/1.1（RESTful）+ WebSocket；配置 `global.api.tls-cert` 与 `global.api.tls-key` 后启用 HTTPS（WebSocket 对应 `wss://`） |
| 基础地址 | `http://<host>:<port>`，由 `global.api.listen` 决定 |
| 内容类型 | `application/json`（绝大多数请求体与响应体）；例外：`GET /configs/raw` 与 `GET /configs/backups/{name}` 返回 `application/yaml`，`GET /metrics` 返回 Prometheus 文本格式（`text/plain; version=0.0.4`） |
| 字符编码 | UTF-8 |
| 请求体上限 | 1 MiB（`maxRequestBody`）。超出上限：`/write`、`/write/batch` 返回 `500`，`/ingest/preview` 返回 `413`，其余端点返回 `400` |
| 鉴权方式 | Bearer Token（`Authorization` 请求头；WebSocket 升级请求另可用子协议 `token.<secret>`（首选）或 `?token=` 查询参数（legacy），见下文） |

## 认证

当配置项 `global.api.secret` 非空时，除公开端点外的所有端点均需鉴权。普通 HTTP 请求**只接受 `Authorization` 请求头**；WebSocket 升级请求可用子协议 `token.<URL编码secret>`（首选，不进访问日志）或 `?token=` 查询参数（legacy 回退，会进访问日志）：

::: code-group

```bash [Authorization Header（HTTP 请求）]
curl http://localhost:9090/drivers \
  -H "Authorization: Bearer corec-secret-token"
```

```js [子协议（WebSocket，首选）]
const ws = new WebSocket('ws://localhost:9090/tags/stream', [
  'corec.v1',
  `token.${encodeURIComponent('corec-secret-token')}`,
])
```

```bash [Query 参数（WebSocket，legacy 回退）]
wscat -c "ws://localhost:9090/tags/stream?token=corec-secret-token"
```

:::

Token 比较先将双方做 SHA-256 哈希再以恒定时间比较（`crypto/hmac.Equal`），可防止时序攻击并避免泄露 Secret 长度。

::: warning 未配置 Secret
若 `global.api.secret` 为空，核心将**拒绝启动**（fail-closed）以确保安全，而非跳过鉴权公开所有端点。具体而言：

- **配置加载阶段**：当 `global.api.listen` 非空时，`global.api.secret` 必须非空且不少于 8 个字符，否则配置加载直接失败（参见 `config.validate`）。
- **服务启动阶段**：即便绕过配置校验直接调用 `ReCreateServer`，空 Secret 也会令服务端打印 `API server refusing to start: api.secret is empty.` 并**拒绝启动**（参见 `hub/route/server.go`）。

**Secret 必须显式设置**，不存在"空 Secret 即跳过鉴权、公开所有端点"的回退行为。
:::

### 公开端点

以下端点无需认证，始终可访问：

| 方法 | 路径 | 说明 |
|:---|:---|:---|
| `GET` | `/` | 服务信息，返回 `{"name": "corec", "version": "...", "status": "ok", "time": "...", "uptime": "..."}` |
| `GET` | `/version` | 版本信息，返回 `{"version": "<构建版本>"}`（默认 `dev`，经 `-ldflags` 注入 `hub/route.Version`） |
| `GET` | `/healthz/live` | 存活探针，返回 `{"status": "alive"}`（Kubernetes liveness） |
| `GET` | `/healthz/ready` | 就绪探针，检查引擎状态、启用的离线缓冲及数据通路（Kubernetes readiness） |

## CORS

API 内置 CORS 中间件，用于支持浏览器端仪表盘跨域访问。行为取决于 `global.api.allowed-origins` 配置：

- **未配置 `allowed-origins`（默认）**：返回 `Access-Control-Allow-Origin: *`，允许任意来源跨域访问，便于本地开发与快速接入仪表盘。
- **配置了 `allowed-origins`**：仅对列表中的来源反射其 `Origin` 值，其余来源不返回 CORS 头（限制模式）。

| 响应头 | 值 |
|:---|:---|
| `Access-Control-Allow-Origin` | 默认 `*`；或白名单中匹配的 Origin 原值 |
| `Access-Control-Allow-Methods` | `GET, POST, PUT, PATCH, OPTIONS` |
| `Access-Control-Allow-Headers` | `Content-Type, Authorization, If-Match, If-Backup-SHA256` |
| `Access-Control-Expose-Headers` | `ETag, X-Config-Capabilities, X-Config-Env, X-Config-Apply, X-Config-Persistence, X-Config-Backup, X-Config-Backup-Name, X-Config-Restart, X-Backup-SHA256` |
| `Access-Control-Max-Age` | `86400`（24 小时） |

`OPTIONS` 预检请求直接返回 `204 No Content`。

::: tip 生产环境建议
默认配置下 CORS 策略为 `*`（宽松）。生产环境建议显式配置 `global.api.allowed-origins` 为指定仪表盘域名，或通过反向代理（如 Nginx）进一步收紧。
:::

## 错误格式

所有错误响应统一使用以下 JSON 结构，HTTP 状态码与错误语义对应：

```json
{
  "error": "unauthorized"
}
```

### 状态码约定

| 状态码 | 含义 | 触发场景 |
|:---|:---|:---|
| `200 OK` | 请求成功 | 所有 `GET` 端点、`POST /write` 成功、`POST /write/batch`（含部分失败）、`POST /drivers/test` 与 `POST /transports/{name}/test`（连通与不通都是 200） |
| `201 Created` | 资源已创建 | `POST /configs/backups` 手动快照成功 |
| `204 No Content` | 操作成功，无响应体 | `PUT /configs`、`PATCH /configs`、`POST /configs/persist`、`PATCH /rules/disable`、`POST /configs/backups/{name}/restore`、资源级 `DELETE /drivers/{name}`、`DELETE /transports/{name}`、`DELETE /rules/{name}`、`POST /drivers/{name}/pause`、`POST /drivers/{name}/resume`、`POST /alerts/ack` |
| `400 Bad Request` | 请求格式错误 | JSON 解析失败、规则名/索引不存在、`POST /write` 目标驱动不存在或未连接、`POST /write` 与 `/write/batch` 缺失 `type` 字段、批量写空数组或超 128 条、备份名非法或备份校验失败、PATCH 配置键不合法、`PUT /configs` 的 `path` 校验失败（绝对路径/越出配置目录）等 |
| `401 Unauthorized` | 认证失败 | Token 缺失或不匹配 |
| `404 Not Found` | 资源不存在 | 驱动/传输名称未找到、规则名未找到、告警键不存在、配置备份不存在 |
| `409 Conflict` | 配置状态冲突 | 环境引用需确认、无法核实未展开原文或无待重试的保存 |
| `412 Precondition Failed` | 配置版本冲突 | `If-Match` 与活动配置版本不匹配，或 `If-Backup-SHA256` 与备份内容不匹配 |
| `413 Request Entity Too Large` | 请求体积超限 | `POST /ingest/preview` 的请求体、样本或主题超限 |
| `422 Unprocessable Entity` | 全部批量写失败 | `POST /write/batch` 请求合法但所有指令均被设备层面拒绝 |
| `428 Precondition Required` | 缺少明确的配置版本 | 重试保存要求单个明确的 `If-Match`；按摘要恢复还要求单个 `If-Backup-SHA256` |
| `429 Too Many Requests` | 请求频率超限 | 触发速率限制中间件（`global.api.rate-limit-per-sec`，按客户端 IP 令牌桶，超限响应带 `Retry-After: 1`） |
| `500 Internal Server Error` | 内部错误 | 写入失败、配置应用失败、资源级 DELETE 应用失败等（响应体为脱敏的 `internal server error`，真实原因仅记录服务端日志） |
| `501 Not Implemented` | 能力不支持 | `POST /ingest/preview` 未注入纯解析适配器，或引擎未实现端点依赖的可选角色接口（如 `GET /write/history` 需要 `core.WriteAuditor`、`POST /rules/preview` 需要 `core.RulePreviewer`、`GET /alerts`/`POST /alerts/ack`/`WS /alerts/stream` 需要 `core.AlertProvider`/`core.AlertStreamer`、驱动暂停/恢复与 `GET /drivers/paused` 需要暂停角色、`GET /configs/audit` 需 executor 注入审计函数） |
| `503 Service Unavailable` | 服务状态不满足 | 空配置启动（无配置文件路径）时访问配置/备份端点、`GET /configs` 无活动配置、`POST /configs/persist` 重试保存仍失败、`GET /healthz/ready` 引擎未就绪 |

## 端点索引

### RESTful 端点

| 方法 | 路径 | 鉴权 | 说明 |
|:---|:---|:---|:---|
| `GET` | `/` | 否 | 服务信息（名称/版本/运行时间） |
| `GET` | `/version` | 否 | 版本信息 |
| `GET` | `/healthz/live` | 否 | 存活探针（Kubernetes liveness） |
| `GET` | `/healthz/ready` | 否 | 就绪探针（Kubernetes readiness） |
| `GET` | `/configs` | 是 | 获取当前配置概要（脱敏） |
| `GET` | `/configs/raw` | 是 | 获取含凭据的配置与版本；编辑时用 `?source=1` 保留环境引用，默认返回展开值 |
| `GET` | `/configs/projection` | 是 | 获取配置的脱敏投影：结构完整、凭据替换为占位符，`redacted` 列出被替换的字段路径 |
| `PUT` | `/configs` | 是 | 全量重载配置，返回版本、应用、持久化、备份及重启回执 |
| `PATCH` | `/configs` | 是 | 按 `If-Match` 更新运行时设置并返回版本，不写盘 |
| `POST` | `/configs/validate` | 是 | 配置预检（不应用），返回告警、待重启范围和环境引用风险 |
| `POST` | `/configs/persist` | 是 | 仅重试指定版本未成功的持久化，不重新应用 |
| `GET` | `/configs/audit` | 是 | 配置变更审计轨迹（最近 500 次成功变更：何时、来自哪个调用方、改了什么） |
| `GET` | `/configs/backups` | 是 | 列出服务端配置备份（新→旧，仅元数据，保留最近 10 份） |
| `GET` | `/configs/backups/{name}` | 是 | 读取指定备份 YAML 原文（安全姿态同 `/configs/raw`） |
| `POST` | `/configs/backups` | 是 | 手动创建当前磁盘配置快照 |
| `POST` | `/configs/backups/{name}/restore` | 是 | `?reviewed=1` 同时核对目标 `If-Match` 和备份内容 `If-Backup-SHA256` 后恢复 |
| `GET` | `/drivers` | 是 | 列出所有驱动状态 |
| `GET` | `/drivers/{name}` | 是 | 获取指定驱动状态 |
| `GET` | `/drivers/{name}/tags` | 是 | 获取指定驱动最新标签值 |
| `POST` | `/drivers/test` | 是 | 驱动连通性测试（临时实例，不落配置，5s 超时） |
| `DELETE` | `/drivers/{name}` | 是 | 删除单个驱动——服务端拼接配置并走完整校验/应用/持久化链（含备份快照与审计） |
| `GET` | `/drivers/paused` | 是 | 列出当前暂停采集的驱动名 |
| `POST` | `/drivers/{name}/pause` | 是 | 暂停指定驱动的采集任务（不动配置；设备维修/换传感器场景） |
| `POST` | `/drivers/{name}/resume` | 是 | 恢复指定驱动的采集（下一 tick 起效） |
| `GET` | `/transports` | 是 | 列出所有传输状态 |
| `GET` | `/transports/{name}` | 是 | 获取指定传输状态 |
| `POST` | `/transports/{name}/test` | 是 | 向运行中传输真实发布测试点，返回 `{ok,outcome,message}`。发布结果均为 200，名称不存在 404，确认的通知目标不匹配 409 |
| `DELETE` | `/transports/{name}` | 是 | 删除单个传输——被规则引用时返回 400 并说明原因；同上走完整安全链 |
| `POST` | `/ingest/preview` | 是 | [离线解析入站样本](data.md#ingest-preview)，不连接、不发布、不进入引擎管道 |
| `GET` | `/tags/catalog` | 是 | 已配置点位清单（地址/类型/变换/写保护），分页；不含点位值与配置凭据 |
| `GET` | `/tags` | 是 | 按标签名聚合最新值，同名时保留一个 |
| `GET` | `/tags/snapshot` | 是 | [按驱动、设备、标签读取缓存快照](./data#point-snapshot)，可限定驱动范围 |
| `POST` | `/write` | 是 | 向设备写入标签值 |
| `POST` | `/write/batch` | 是 | 批量写入（顺序执行、逐条结果，上限 128 条） |
| `GET` | `/write/failed` | 是 | 查询死信队列中失败的写入指令 |
| `GET` | `/write/history` | 是 | 查询写入审计历史（最近 1000 条写记录，含成功与失败，新→旧） |
| `GET` | `/rules` | 是 | 列出所有规则统计 |
| `PATCH` | `/rules/disable` | 是 | 启用/禁用指定规则（按 name 推荐，index 向后兼容） |
| `POST` | `/rules/preview` | 是 |
| `POST` | `/rules/preview/batch` | 是 | 单条表达式对最多 20 个样本逐项试算，返回实际结果与期望值比对 | 规则试算——离线验证 match 表达式（不影响生产规则集） |
| `DELETE` | `/rules/{name}` | 是 | 删除单条规则（按 name）——同上走完整安全链 |
| `GET` | `/alerts` | 是 | 查询活动规则告警 + 有界生命周期历史（详见 [告警 API](alerts.md)） |
| `POST` | `/alerts/ack` | 是 | 确认（Acknowledge）一条活动告警（详见 [告警 API](alerts.md)） |
| `GET` | `/diagnostics/snapshot` | 是 | 聚合诊断证据（状态/规则计数/调度/点位/告警/死信/写历史/延迟/数据年龄），支持时间窗口与条数上限；日志历史明确报告不可用 |
| `GET` | `/stats` | 是 | 获取引擎运行统计 |
| `GET` | `/metrics` | 是 | Prometheus 文本格式指标 |
| `GET` | `/debug/pprof/*` | 是 | pprof 性能分析端点（可配置关闭或独立端口） |

::: tip 传输管理端点
`GET /transports` 与 `GET /transports/{name}` 用于查询传输运行状态，返回 `TransportStatus`（含 `name`、`type`、`state`、`published`、`failed`、`received`、`last_publish`、`queue_size`、`dropped_commands` 及可选的 `delivery`）。`{name}` 不存在时返回 `404 Not Found`。主备切换、落盘、回放和丢弃的计数与事件见[路由交付统计](./stats#路由交付统计)。
:::

### 传输测试的外发与回执

`POST /transports/{name}/test` 不是试算或连接检查。它向指定传输发布 `test-notification = 1`（规则键 `test`），可能通知真实收件人或触发下游操作。先核对运行中的目标。通知传输的 `GET /transports/{name}` 详情提供 `test_target`（接收主机或邮件收件人）和 `test_target_id`；将后者作为 `?target_id=...` 传回，实例已变时拒绝外发。未提供此参数时按名称发布。

- `sent`：通知渠道接受了请求，不能证明最终收件人收到；`accepted`：普通传输接受了测试点，不确认外部送达。仅这两种结果为 `ok:true`。
- `suppressed`：命中同一规则键的冷却，本次未外发；`rejected`：接收端明确拒绝；`unknown`：没有可靠的送达回执。若请求超时或结果未知，先核对接收端，避免重复发送。

### WebSocket 端点

| 路径 | 鉴权 | 说明 |
|:---|:---|:---|
| `/tags/stream` | 是 | 实时数据点流（支持 `?driver=` 过滤） |
| `/logs` | 是 | 实时日志流 |
| `/alerts/stream` | 是 | 实时告警生命周期事件流（fired/acked/cleared） |
| `/traffic` | 是 | 实时流量统计（默认每秒推送，支持 `?interval=`） |
| `/memory` | 是 | 实时内存统计（默认每秒推送，支持 `?interval=`） |

## 中间件链

所有请求依次经过以下中间件处理：

1. **RequestID** — 生成唯一请求 ID
2. **Trace** — W3C Trace Context 传播（解析 `traceparent` 头，注入 trace ID 到 context）
3. **SafeRequestLogger** — 计算耗时并以 **DEBUG 级别**记录访问日志（受 `global.log-level` 控制，info 及以上级别不输出；自动脱敏 `token` 查询参数，防止凭证泄露）
4. **Recoverer** — 捕获 panic，返回 `500` 防止进程崩溃
5. **CORS** — 跨域处理
6. **HTTP Metrics** — 记录 `corec_http_requests_total` / `corec_http_request_duration_seconds`（直方图，见[可观测性指南](../guide/observability.md)）
7. **RateLimit**（仅当 `global.api.rate-limit-per-sec > 0` 时启用）— 按客户端 IP 令牌桶限速，超限返回 `429 Too Many Requests`
8. **Authentication**（仅受保护路由，且 `global.api.secret` 非空时启用）— Bearer Token 校验

## 快速验证

启动核心后，可用以下命令快速验证 API 是否可用：

```bash
# 服务信息（无需认证）
curl http://localhost:9090/

# 获取驱动列表
curl http://localhost:9090/drivers \
  -H "Authorization: Bearer corec-secret-token"

# 获取引擎统计
curl http://localhost:9090/stats \
  -H "Authorization: Bearer corec-secret-token"
```
