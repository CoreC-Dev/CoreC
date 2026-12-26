---
title: 配置管理
description: CoreC 配置管理 API，包含配置概要、脱敏投影、保留环境引用的编辑底稿、预检、条件重载与补丁、持久化重试、变更审计与服务端备份恢复。
---

# 配置管理

以下端点用于查询当前配置概要，以及对核心配置进行全量重载或增量热更新。

所有端点均需认证。

## 获取配置概要

`GET /configs` 返回当前活动配置的安全概要（脱敏），包含全局设置、驱动/传输/规则的数量与名称列表。不暴露敏感字段（如 API Secret）。

### 请求

```http
GET /configs
```

### 响应

`200 OK`

```json
{
  "global": {
    "log-level": "info",
    "api": {
      "listen": ":9090",
      "secret-set": true
    }
  },
  "drivers": [
    { "name": "plc1", "type": "modbus-tcp" },
    { "name": "plc2", "type": "opcua" }
  ],
  "transports": [
    { "name": "mqtt-out", "type": "mqtt" }
  ],
  "rules": [
    { "name": "temp-alert", "type": "value > 80", "action": "alert", "priority": 10 }
  ]
}
```

| 字段 | 类型 | 说明 |
|:---|:---|:---|
| `global.log-level` | string | 当前日志级别 |
| `global.api.listen` | string | API 监听地址 |
| `global.api.secret-set` | boolean | 是否配置了 API Secret（值本身不暴露） |
| `drivers` | array | 驱动列表，每项含 `name` 与 `type` |
| `transports` | array | 传输列表，每项含 `name` 与 `type` |
| `rules` | array | 规则列表，每项含 `name`、`type`(match 表达式)、`action`、`priority` |

::: warning 无活动配置 — `503 Service Unavailable`

核心无活动配置（如空配置启动）时返回 `{"error": "no active configuration"}` 而非空配置概要。

```json
{
  "error": "no active configuration"
}
```

:::

### 示例

```bash
curl http://localhost:9090/configs \
  -H "Authorization: Bearer corec-secret-token"
```

---

## 获取配置脱敏投影

`GET /configs/projection` 返回**结构完整、凭据脱敏**的配置视图。与两个既有端点的分工：

| 端点 | 内容 |
|:---|:---|
| `GET /configs` | 概要：全局设置 + 驱动/传输/规则的数量与名称 |
| `GET /configs/projection` | 结构：驱动 `settings`、标签、传输参数、规则表达式与变换全覆盖，凭据替换为占位符 |
| `GET /configs/raw` | 原文：YAML 全文，凭据明文 |

### 请求

```http
GET /configs/projection?scope=drivers&name=plc1
```

| 参数 | 说明 |
|:---|:---|
| `scope` | `all`（默认）、`global`、`drivers`、`transports`、`rules` |
| `name` | 对 `drivers`/`transports`/`rules` 按实体名精确过滤；`global` 不受影响 |

### 响应

`200 OK`

```json
{
  "schema_version": "1",
  "captured_at": "2026-11-29T05:00:00Z",
  "config_digest": "sha256:9f2c...",
  "scope": "drivers",
  "redacted": ["drivers[plc1].settings.password"],
  "drivers": [
    {
      "name": "plc1",
      "type": "modbus",
      "settings": { "address": "192.168.1.10:502", "password": "<secret:set>" },
      "tags": [
        { "name": "temp", "address": "40001", "type": "float32", "protect": "read-only" }
      ]
    }
  ]
}
```

| 字段 | 类型 | 说明 |
|:---|:---|:---|
| `schema_version` | string | 投影结构版本；字段增删改时递增 |
| `captured_at` | RFC 3339 | 生成时间（UTC） |
| `config_digest` | string | 完整配置（含凭据）的 SHA-256，用于判断两次读取是否同一份配置；不含任何值 |
| `scope` | string | 本次返回的范围 |
| `redacted` | string[] | 被替换的字段路径 |
| `global.log_level` / `log_format` | string | 日志设置 |
| `global.node` | object | `id`、`role`（拓扑发现配置） |
| `global.api` | object | `listen`、`secret_set`（布尔）、`allowed_origins`、`tls_enabled` |
| `global.engine` | object | `data_bus_size`、`workers`、`default_tag_interval`、`stale_threshold`、`write_retry_count` |
| `drivers[]` | array | `name`、`type`、`settings`（脱敏）、`tags[]`（`name`/`address`/`type`/`group`/`interval`/`scale`/`offset`/`deadband`/`protect`） |
| `transports[]` | array | `name`、`type`、`settings`（脱敏）、`batch_size`、`flush_interval`、`retry_count`、`fallback` |
| `rules[]` | array | `name`、`match`、`action`、`target`、`targets`、`priority`、`continue`、`transform`（`expression`、`tag_rename`） |

### 脱敏规则

- 类型化字段：`global.api.secret` 只输出 `secret_set` 布尔，路径始终记入 `redacted`。
- `settings` 自由映射：键名（不区分大小写）包含 `password`、`passwd`、`secret`、`token`、`credential`、`api-key`、`apikey`、`api_key`、`private-key`、`client-key`、`access-key`、`auth`、`bearer`、`hmac`、`cookie` 的条目，在**任意嵌套层级**都替换为占位符：值非空为 `<secret:set>`，空或缺失为 `<secret:unset>`。
- 非密钥字段原样保留，保留字段为显式白名单；配置新增字段在加入投影与本节之前不可见。

::: warning 投影不是"可以随意外发"的同义词
该端点不返回凭据值，但仍包含网络地址、点位地址、规则表达式等现场信息。是否离开本机、发给谁，由调用方自行决定。
:::

### 错误

| 状态 | 含义 |
|:---|:---|
| `400` | `scope` 不在允许值内 |
| `503` | 无活动配置（同 `GET /configs`） |

---

## 获取完整配置原文

编辑请用 **`GET /configs/raw?source=1`**：返回活动版本的 YAML 底稿（`Content-Type: application/yaml; charset=utf-8`），保留 `${ENV_VAR}` 引用。它不是重新读取磁盘：运行时补丁会同步到对应字段，此时 YAML 的排版与注释可能变化。若无法核实含引用的配置原文，返回 `409` 和 `X-Config-Env: unknown`，不要回退到展开值进行编辑。

`GET /configs/raw` 不带参数时仍返回展开后的内存配置。两种响应都可能含明文凭据，均设置 `Cache-Control: no-store`；不要写入日志或默认持久化到浏览器。只需要概要或脱敏副本时请用 `/configs` 或 `/configs/projection`。

```bash
curl -i 'http://localhost:9090/configs/raw?source=1' \
  -H "Authorization: Bearer corec-secret-token"
```

- `ETag`：与底稿一起保存的强版本（保留双引号），两种表示使用相同的活动版本。提交前不要另取新版本替换底稿版本。重载、运行时补丁、恢复或进程重启都可能改变它；直接编辑磁盘文件不会通知运行中的进程。
- `X-Config-Capabilities: conditional-restore, conditional-patch, persist-retry, env-source, receipts, backup-sha256`：允许的跨域来源可读这些响应头并发送 `If-Match` 和 `If-Backup-SHA256`。`conditional-restore` 保护目标活动版本，`backup-sha256` 保护预览的备份内容。未声明能力时，不能假定服务端会保留环境引用、检查版本或提供持久化保证。
- `X-Config-Env`：`references`（有需要保护的引用）、`none` 或 `unknown`。若 PATCH 显式覆盖了来自环境的字段，回存该覆盖值仍需确认。

::: warning 不要直接回存展开值
预检和 PUT 按 YAML 值的位置检查引用和出现次数；删除、替换或移动引用（包括数组重排）都可能触发保护。预检提示风险，PUT 默认返回 `409`，不应用或写盘。确需替换时，先检查候选配置，确认明文可能进入配置文件及后续备份、环境变量轮换不再作用于该值，再在同一个条件 PUT 中显式发送 `"allow_env_materialization": true`。注释中的占位符不算保留引用。
:::

---

## 校验配置（dry-run）

`POST /configs/validate` 对候选 YAML 做解析与校验，不应用、不备份、不写盘。建议在确认前提交实际候选内容并带底稿 `If-Match`（可选，不匹配返回 `412`）。候选或底稿改变后重新预检。

### 请求

```http
POST /configs/validate
Content-Type: application/json
If-Match: "example-version"
```

```json
{
  "payload": "global:\n  log-level: info\ndrivers:\n  - name: plc1\n    type: modbus-tcp\n"
}
```

### 响应

#### 校验通过 — `200 OK`

`warnings` 为非阻塞告警（无告警时为 `null`）。`restart_required` 是相对**正在运行的设置**仍需重启的配置段，无需重启为 `[]`；`env_materialization` 表示环境引用可能丢失。`valid: true` 不表示管理 API 重启后仍可访问，也不保证设备可连接或文件可写。

```json
{
  "valid": true,
  "warnings": ["control plane (global.api.listen) not configured — ..."],
  "restart_required": ["global.api"],
  "env_materialization": false
}
```

#### 校验失败 — `400 Bad Request`

错误原因原样返回（可由调用方修复，无需查服务端日志）：

```json
{
  "valid": false,
  "error": "config validation failed: duplicate driver name: plc1",
  "warnings": null
}
```

请求体非法（JSON 解析失败）与空 payload（`empty config payload`）同样返回 `400`。请求体同样受 1 MiB 上限约束。

---

## 全量重载配置

通过指定配置文件路径或内容重载配置。核心以**差量方式**更新驱动、传输和规则——仅对发生变更的组件执行添加/移除/修改，未变更的组件不受影响。

### 请求

```http
PUT /configs
Content-Type: application/json
If-Match: "example-version"
```

`If-Match` 可选。建议原样发送编辑底稿的 `ETag`；省略时不检查版本，兼容无条件重载。支持强标签列表；`*` 只检查是否存在活动配置，不能防止覆盖并发修改。允许的跨域来源可发送 `If-Match` 并读取 `ETag`。

#### 请求体

```json
{
  "path": "config.yaml",
  "payload": "global:\n  log-level: info\ndrivers:\n  - name: plc1\n    type: modbus-tcp\n"
}
```

| 字段 | 类型 | 必填 | 说明 |
|:---|:---|:---|:---|
| `path` | string | 否 | 配置文件路径，**必须是相对当前活动配置文件所在目录的相对路径**：绝对路径与越出该目录的路径（`../` 等）会被拒绝。仅当 `payload` 为空时才读取该路径对应的文件；`payload` 非空时本字段被忽略。从该路径加载成功后，它成为新的活动配置文件路径 |
| `payload` | string | 否 | 配置文件内容（YAML 文本）。非空时优先使用，`path` 被忽略；写盘时保留原始字节 |
| `allow_env_materialization` | boolean | 否 | 默认 `false`；仅在确认允许替换或移除环境引用时设为 `true` |

::: tip 两者均可省略
`path` 与 `payload` 均非必填。当 `payload` 为空且 `path` 也为空时，将重载核心启动时记录的当前配置文件路径（即重载当前配置）。仅 `payload` 为空、`path` 非空时，才从指定路径加载（并做路径穿越校验）。
:::

::: warning 非法 path 返回 400 并携带原因
`path` 未通过校验（绝对路径、越出配置目录、或未设置活动配置路径且请求未携带 payload）时返回 `400 Bad Request` 与具体原因（如 `invalid config path: absolute config paths are not allowed`），调用方无需查服务端日志即可修复。
:::

::: warning 部分配置项需重启生效
`PUT /configs` 差量热更新支持驱动、传输、规则、**派生标签（derived-tags）**和日志级别的运行时变更。派生标签热更新为原子换装：新表达式先编译，编译失败时旧标签集继续运行；更新成功后旧的求值协程即停止。

以下配置项变更会被**检测并记录警告日志**，但不会热生效，需重启进程：

- `global.api`（监听地址、Secret、TLS）— HTTP 服务启动时绑定，无法运行时重新绑定
- `rule-providers`（外部规则集提供者）— 需重启加载
- `rule-groups`（子规则组）— 需重启加载
- `global.engine`（引擎调优参数）— 需重启应用，可单独 PATCH 的陈旧阈值除外（PUT 不热更新该值）
- `global.log-format` — 全量重载不切换日志格式，可单独 PATCH。有效的 `global.log-level` 可热更新；省略级别而需恢复默认值时可能仍需重启
- `node`（自动发现/心跳组网）— 引擎启动时接线
- `global.buffer`（离线缓冲）— 引擎启动时接线
:::

### 响应

#### 重载成功 — `204 No Content`

无响应体。`ETag` 为本次重载产生的版本。**204 不保证写盘或备份成功**，请检查下方配置回执。

#### 环境引用冲突 — `409 Conflict`

候选配置可能丢失环境引用，且未获得明确授权。请保留引用或先核实替换的影响。

#### 版本冲突 — `412 Precondition Failed`

服务端在应用锁内检查 `If-Match`。不匹配时不切换配置路径、不修改引擎、不备份或写盘，也不记录成功变更。请保留草稿，重新获取 `GET /configs/raw?source=1`，查看差异并合并修改，确认后再提交；不要自动换用新版本重试。

#### 配置无效 — `400 Bad Request`

提交的配置**解析失败或未通过校验**（可由调用方修复）时，响应携带真实原因，操作者无需再查服务端日志或先跑一遍 `POST /configs/validate`：

```json
{
  "error": "config validation failed: duplicate driver name: plc1"
}
```

#### 应用失败 — `500 Internal Server Error`

配置校验通过、但应用到运行引擎时失败（如驱动/传输无法初始化）。此类错误可能包含内部细节（连接地址等），响应体返回脱敏的通用错误，真实原因仅记录在服务端日志：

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

### 示例

```bash
curl -i -X PUT http://localhost:9090/configs \
  -H 'If-Match: "example-version"' \
  -H "Authorization: Bearer corec-secret-token" \
  -H "Content-Type: application/json" \
  -d '{
    "payload": "global:\n  log-level: info\ndrivers:\n  - name: plc1\n    type: modbus-tcp\n"
  }'
```

::: tip 重载失败自动回滚
差量热更新过程中若任一步失败（驱动/传输无法重建、规则编译失败、派生标签表达式非法），引擎会把本次重载**已应用的变更全部回滚到重载前状态**（删除/新增/替换的组件与规则集均恢复），因此 `GET /configs/raw` 与运行态始终一致。回滚为尽力而为语义：个别组件恢复失败时记录服务端日志，其余组件继续回滚。
:::

---

## 配置回执与保存重试

PUT、PATCH、恢复和保存重试成功时返回 `204` 和以下响应头。`GET /configs/raw`（含 `?source=1`）也会返回当前版本在本进程中的最近回执。缺少回执表示结果未知，不代表已经写盘。允许的跨域来源可读取所有这些响应头。

| 响应头 | 含义 |
|:---|:---|
| `ETag` | 本次操作对应的活动版本，不是磁盘内容摘要 |
| `X-Config-Apply` | `applied` 已接受配置并应用可热更新部分；`runtime-only` 仅运行时变更；`not-applied` 未执行应用（仅重试保存或空补丁） |
| `X-Config-Restart` | `none` 或逗号分隔的待重启段名：`global.api`、`global.engine`、`global.buffer`、`global.log-format`、`global.log-level`、`rule-providers`、`rule-groups`、`node`、`derived-tags`（引擎不支持热更新时）。后续无关变更不会清除仍待重启的设置 |
| `X-Config-Persistence` | `saved` 已写盘；`failed` 写盘失败；`no-path` 未设置活动路径；`runtime-only` 补丁不写盘；`loaded` 从文件重载，无需写盘 |
| `X-Config-Backup` | `created` 已创建；`failed` 快照失败；`not-needed` 首次写入无旧文件；`skipped` 未执行写盘流程 |
| `X-Config-Backup-Name` | 仅 `created` 时返回旧**磁盘文件**的备份名，不代表恢复后能找回未写盘的运行时修改 |

`failed` 或 `no-path` 表示变更**未保存，重启可能丢失**。请检查服务端配置路径、目录及文件写权限和可用空间。仅 `failed` 可重试：

```http
POST /configs/persist
If-Match: "failed-save-version"
```

无请求体；必须使用失败回执中单个明确的强版本。重试只写入该版本保留的原始字节，不重新解析环境变量、热更新引擎、生成新版本或重复记录应用。已成功备份且旧文件未变时复用备份。新的配置变更或进程重启会使待保存版本失效。

| 状态码 | 说明 |
|:---|:---|
| `204` | 已写盘，版本不变，`X-Config-Apply: not-applied` |
| `400` | 携带请求体 |
| `409` | 此版本无待保存内容（包括已经保存） |
| `412` | 版本不匹配；不要自动换用新版本 |
| `428` | 缺少明确版本，或提供 `*`、多个标签 |
| `503` | 写盘仍失败，返回失败回执 |

---

## 配置变更审计 — `GET /configs/audit`

每次**成功**的配置变更（PUT `/configs` 重载、PATCH `/configs` 补丁、备份恢复、资源级 DELETE）都会记入有界审计轨迹（内存态，最近 500 条，新→旧，重启清零——磁盘事实以配置文件与 `/configs/backups` 快照为准）。引擎未接线审计时返回 `501 Not Implemented`（`config audit not supported by this engine`）。

```json
{
  "changes": [
    { "at": "2026-10-20T12:00:00Z", "action": "patch", "remote": "192.168.1.10:53412", "keys": ["log-level"] },
    { "at": "2026-10-20T11:45:00Z", "action": "reload", "remote": "192.168.1.10:53400", "keys": ["payload"] }
  ],
  "count": 2
}
```

| 字段 | 说明 |
|:---|:---|
| `at` | 变更生效时间 |
| `action` | `reload`（PUT `/configs`、备份恢复、资源级 DELETE——三者都走完整重载链）/ `patch`（PATCH `/configs`） |
| `remote` | 调用方网络地址（来自服务端 RemoteAddr；无来源时省略） |
| `keys` | 变更摘要：备份恢复为 `restore:<备份名>`；PUT 为 `payload`（载荷方式）或 `path:<文件>`（指定路径方式）或 `active-file`（两者均省略、重载当前配置文件）；PATCH 为被应用的键（`log-level` / `log-format` / `stale-threshold`），**一次多键补丁每个键各记一条**；资源级 DELETE 为 `delete-<kind>:<name>`（kind ∈ driver/transport/rule） |
| `details` | 人类可读的变更说明（资源级 DELETE 记录 `"<kind> <name> removed via resource endpoint"`；可缺省） |

---

## 增量更新配置

以键值映射对运行时设置进行增量更新，无需重载配置文件。建议使用底稿的 `If-Match`（可选）。在同一应用锁内检查版本并校验所有键，再一起应用并发布一个版本。

### 请求

```http
PATCH /configs
Content-Type: application/json
If-Match: "example-version"
```

#### 请求体

请求体为 JSON 对象，键为配置路径，值为更新内容。支持以下运行时键：

| 键 | 类型 | 说明 |
|:---|:---|:---|
| `log-level` | string | 运行时日志级别，接受 `debug` / `info` / `warn` / `warning` / `error` / `silent`；空串为 no-op，未知值返回 `400` |
| `log-format` | string | 运行时日志输出格式（`text`/`json`）；空串为 no-op。只影响 stdout 渲染，`/logs` WS 流的负载不受影响 |
| `stale-threshold` | string (duration) | 运行时数据陈旧阈值（如 `"45s"`；`"0s"` 或 `"0"` 禁用，空串返回 `400`）——`/tags` 的 `is_stale` 标注随之生效，无需重启。引擎不支持运行时阈值调整时返回 `400`（`stale-threshold patching not supported by this engine`） |

```json
{
  "log-level": "debug",
  "log-format": "json",
  "stale-threshold": "45s"
}
```

三个键均为**运行时即时生效**：当前配置摘要（`currentCfg`）同步更新，后续 `GET /configs/raw` 与热重载读到的是补丁后的值；每个成功的补丁都会记入 [`GET /configs/audit`](#配置变更审计--get-configsaudit)。

::: warning 不支持的键
传入表外键将返回 `400 Bad Request`。API 监听地址、Secret 等字段需通过 `PUT /configs` 全量重载并重启生效。
:::

### 响应

#### 更新成功 — `204 No Content`

无响应体，返回补丁后的 `ETag` 和配置回执。PATCH 只改变运行时，不写盘或备份。空补丁不改变版本。以补丁结果为基线继续编辑时请核对版本及字段变更；不要将新版本直接套用到不相关的草稿。

#### 版本冲突 — `412 Precondition Failed`

不应用任何键或记录成功变更。请重新获取底稿并比较差异。

#### 不支持的键或无效值 — `400 Bad Request`

```json
{
  "error": "unsupported patch key(s): [global.api.secret] (supported: log-format, log-level, stale-threshold)"
}
```

#### 请求格式错误 — `400 Bad Request`

```json
{
  "error": "invalid character 'x' looking for beginning of value"
}
```

### 示例

```bash
# 修改日志级别为 debug
curl -i -X PATCH http://localhost:9090/configs \
  -H 'If-Match: "example-version"' \
  -H "Authorization: Bearer corec-secret-token" \
  -H "Content-Type: application/json" \
  -d '{"log-level": "debug"}'
```

---

## 配置备份与恢复

CoreC 在活动配置文件所在目录保留最近 **10** 份磁盘快照，进程重启后仍可使用。它们不同于编辑器本机草稿，不含未写盘的运行时变更。恢复前应核实目标实例、源备份、当前活动版本和候选配置的预检结果。

**备份策略**：

- **自动快照**：每次通过 `PUT /configs`（payload 方式）成功变更配置、且活动配置文件已存在于磁盘时，在覆盖持久化**之前**，现有文件先被复制为一份备份（即"成功变更前"的时间点快照）。校验或应用失败不产生备份；复制失败会记录告警并在回执中标记 `failed`，不阻断写盘。资源级 `DELETE /drivers|transports|rules/{name}` 与备份恢复也会尝试快照旧文件。确认备份成功且仍在保留范围内，才可用它回退。
- **手动快照**：`POST /configs/backups` 立即对当前磁盘配置文件做一份快照（适合手工编辑配置文件或批量改动前留档）。
- **存储**：备份存放于活动配置文件同目录的 `backups/` 子目录，文件名 `<unix-nano>.yaml`，权限 `0o600`（备份内容含 API Secret 与驱动/传输凭据，禁止组/其他用户可读）。超出保留上限时删除最旧的备份。
- **恢复语义**：恢复内容走与 `PUT /configs` 完全相同的 parse → validate → ApplyConfig → persist 链，**绝不绕过校验直接覆盖**；校验失败时当前配置（内存与磁盘）均不受影响。
- 空配置启动（未指定配置文件路径）时没有可备份的文件，备份端点返回明确的 `503` 错误而非 panic。

### 列出备份

`GET /configs/backups` 返回备份元数据列表（新→旧排序）。**只返回元数据，不返回内容**——内容走单独端点。

#### 请求

```http
GET /configs/backups
```

#### 响应

`200 OK`

```json
{
  "backups": [
    { "name": "1760000000000000000.yaml", "timestamp": "2025-10-09T08:53:20Z", "size": 1842 },
    { "name": "1759999999999999999.yaml", "timestamp": "2025-10-09T08:53:19.999999999Z", "size": 1790 }
  ]
}
```

| 字段 | 类型 | 说明 |
|:---|:---|:---|
| `backups` | array | 备份列表，新→旧；无备份时为 `[]` |
| `backups[].name` | string | 备份文件名（`<unix-nano>.yaml`），作为读取/恢复的标识 |
| `backups[].timestamp` | string | RFC3339 快照时间（由文件名推导） |
| `backups[].size` | number | 文件大小（字节） |

错误：`503`（无活动配置文件路径，空配置启动）；`401`（未认证）。

### 读取备份内容

`GET /configs/backups/{name}` 返回指定备份的 YAML 原文。支持 `backup-sha256` 时，`X-Backup-SHA256` 为本次响应原始 YAML 字节的 SHA-256（64 位小写十六进制，含注释和原始换行）。预览时保留同一响应的内容和摘要；文件名、时间和大小不能证明内容未变。

::: warning 内容含明文凭据
安全姿态与 `GET /configs/raw` 一致：备份是磁盘配置文件的逐字节副本，包含 API Secret 与驱动/传输凭据明文，仅对已认证调用者可见——不新增任何放开面。`{name}` 必须严格匹配备份列表中的名字；任何路径拼接/穿越尝试（`../`、绝对路径、多余后缀等）在拼接路径之前即被拒绝，返回 `400`。
:::

| 状态码 | 说明 |
|:---|:---|
| `200` | YAML 原文（`Content-Type: application/yaml; charset=utf-8`） |
| `400` | `{name}` 非法（不符合 `<unix-nano>.yaml` 严格格式） |
| `404` | 备份不存在 |
| `503` | 无活动配置文件路径 |

### 恢复备份

`POST /configs/backups/{name}/restore?reviewed=1` 无请求体。先确认目标实例的 `GET /configs/raw?source=1` 同时声明 `conditional-restore` 和 `backup-sha256`，再提交预览时的两项条件：

- `If-Match`：目标**活动配置**的单个强 `ETag`，不是备份文件版本。
- `If-Backup-SHA256`：所选备份原文响应的 `X-Backup-SHA256`，不是恢复前另行读取的新摘要。

服务端在应用锁内先核对活动版本，再读取指定备份一次，对同一份字节核对摘要、校验、应用并尝试保存。备份可能含不同的明文或引用，恢复前应核对；此端点不接收 PUT 的替换标志。`reviewed` 参数或 `If-Backup-SHA256` 请求头任一存在即要求两项条件，防止代理丢失请求头时降级。两者都省略时，仅检查可选的 `If-Match`，不保护同名备份内容。

| 状态码 | 说明 |
|:---|:---|
| `204` | 已应用，无响应体；返回新 `ETag` 和配置回执，按摘要恢复时同时返回核对过的 `X-Backup-SHA256`；需另查持久化、备份及待重启状态 |
| `412` | 目标版本或备份内容已变；不应用、不备份或写盘。保留草稿，重新预览两边后再确认，不自动重试 |
| `428` | 按摘要恢复时缺少明确的活动版本或单个有效的备份摘要 |
| `501` | 引擎未提供所请求的条件恢复能力 |
| `400` | `{name}` 非法；或备份内容未通过校验（响应带具体错误信息，当前配置不受影响） |
| `404` | 备份不存在 |
| `500` | 校验通过但应用失败（真实错误仅记录服务端日志，响应脱敏） |
| `503` | 无活动配置文件路径 |

### 手动创建备份

`POST /configs/backups` 对当前磁盘配置文件立即做一份快照。无请求体。

| 状态码 | 说明 |
|:---|:---|
| `201` | 创建成功，返回 `{"name":"<unix-nano>.yaml"}` |
| `404` | 配置路径已设置但磁盘上尚无配置文件 |
| `503` | 无活动配置文件路径 |

### 示例

```bash
# 列出备份（新→旧）
curl http://localhost:9090/configs/backups \
  -H "Authorization: Bearer corec-secret-token"

# 读取备份，核对原文并保留 X-Backup-SHA256
curl -i http://localhost:9090/configs/backups/1760000000000000000.yaml \
  -H "Authorization: Bearer corec-secret-token"

# 手动创建一份快照
curl -X POST http://localhost:9090/configs/backups \
  -H "Authorization: Bearer corec-secret-token"

# ACTIVE_ETAG 含双引号，BACKUP_SHA256 为同一次预览保存的摘要
curl -i -X POST 'http://localhost:9090/configs/backups/1760000000000000000.yaml/restore?reviewed=1' \
  -H "If-Match: ${ACTIVE_ETAG}" \
  -H "If-Backup-SHA256: ${BACKUP_SHA256}" \
  -H "Authorization: Bearer corec-secret-token"
```
