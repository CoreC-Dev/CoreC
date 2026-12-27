---
title: 规则管理
description: CoreC 规则管理 API，包含列出规则运行统计（GET /rules）、启用/禁用规则（PATCH /rules/disable）与规则试算（POST /rules/preview）。
---

# 规则管理

规则（Rule）是 CoreC 规则引擎的核心单元，定义数据点的路由策略。以下端点用于查询规则运行统计及动态启用/禁用规则。

所有端点均需认证。

## 获取规则列表

获取所有规则的运行统计信息，包括命中次数、禁用状态等。

### 请求

```http
GET /rules
```

### 响应

`200 OK`

```json
{
  "rules": [
    {
      "index": 0,
      "name": "forward-all",
      "type": "simple",
      "match": "ALL",
      "action": "forward",
      "target": "mqtt-out",
      "targets": [],
      "priority": 100,
      "disabled": false,
      "hit_count": 44997,
      "hit_at": "2024-09-08T10:30:00Z",
      "miss_count": 0,
      "miss_at": "0001-01-01T00:00:00Z"
    },
    {
      "index": 1,
      "name": "drop-noise",
      "type": "simple",
      "match": "tag prefix 'noise_'",
      "action": "drop",
      "target": "",
      "targets": [],
      "priority": 200,
      "disabled": true,
      "hit_count": 0,
      "hit_at": "0001-01-01T00:00:00Z",
      "miss_count": 12000,
      "miss_at": "2024-09-08T10:29:59Z"
    }
  ]
}
```

### 字段说明 — RuleStat

| 字段 | 类型 | 说明 |
|:---|:---|:---|
| `index` | int | 规则在配置中的序号（用于禁用/启用操作） |
| `name` | string | 规则名称 |
| `type` | string | 规则类型（`simple`、`rule-set`、`sub-rule`） |
| `match` | string | 匹配表达式 |
| `action` | string | 匹配后执行的动作，见下表 |
| `target` | string | 目标传输名称（`forward`/`alert`/`transform` 动作使用） |
| `targets` | string[] | 多目标传输名称列表（`mirror` 动作使用） |
| `priority` | int | 优先级（数值越小优先级越高，按升序排列后 first-match-wins） |
| `continue` | bool | 命中后是否继续评估后续规则（默认 `false` = 终止） |
| `disabled` | bool | 是否已禁用 |
| `hit_count` | uint64 | 累计命中次数 |
| `hit_at` | string (RFC 3339) | 最近一次命中时间 |
| `miss_count` | uint64 | 累计未命中次数 |
| `miss_at` | string (RFC 3339) | 最近一次未命中时间 |
| `eval_errors` | uint64 | 匹配表达式**求值失败**次数（如对 string 值做 `value > 90` 数值比较）。非零表示表达式在部分点上求值失败（该点不匹配）；首次失败有一条 Warn 日志，计数持续累计 |
| `eval_at` | string (RFC 3339) | 最近一次求值失败时间 |

### 动作类型（action）

| 值 | 说明 |
|:---|:---|
| `forward` | 转发至 `target` 指定的传输 |
| `drop` | 丢弃该数据点 |
| `alert` | 转发并触发告警回调 |
| `transform` | 变换值后转发 |
| `mirror` | 转发至 `targets` 指定的多个传输 |

### 示例

```bash
curl http://localhost:9090/rules \
  -H "Authorization: Bearer corec-secret-token"
```

---

## 启用/禁用规则

动态启用或禁用指定规则，无需重载配置。禁用的规则不再参与匹配，但保留其统计计数。

推荐按 `name` 寻址：规则名唯一（配置校验强制），在配置 reload / 重排后保持稳定；`index` 会随规则增删或重排漂移，仅为向后兼容保留。

### 请求

```http
PATCH /rules/disable
Content-Type: application/json
```

#### 请求体

```json
{
  "name": "overtemp-alarm",
  "disabled": true
}
```

| 字段 | 类型 | 必填 | 说明 |
|:---|:---|:---|:---|
| `name` | string | 与 `index` 二选一 | 规则名（对应 `GET /rules` 返回的 `name` 字段）。**推荐**，reload 后仍稳定。同时传入 `name` 与 `index` 时以 `name` 为准 |
| `index` | int | 与 `name` 二选一 | 规则索引（对应 `GET /rules` 返回的 `index` 字段）。向后兼容保留；注意 reload 或重排后索引会漂移。**`name` 与 `index` 均省略时返回 `400`（`name or index is required`）** |
| `disabled` | bool | 是 | `true` 为禁用，`false` 为启用 |

### 响应

#### 操作成功 — `204 No Content`

无响应体。

#### 规则不存在 — `400 Bad Request`

```json
{
  "error": "rule not found: \"overtemp-alarm\""
}
```

#### 索引越界 — `400 Bad Request`（index 寻址时）

```json
{
  "error": "rule index out of range: 99"
}
```

#### 请求格式错误 — `400 Bad Request`

```json
{
  "error": "invalid character 'x' looking for beginning of value"
}
```

### 示例

::: code-group

```bash [禁用规则（按名）]
curl -X PATCH http://localhost:9090/rules/disable \
  -H "Authorization: Bearer corec-secret-token" \
  -H "Content-Type: application/json" \
  -d '{"name": "overtemp-alarm", "disabled": true}'
```

```bash [启用规则（按名）]
curl -X PATCH http://localhost:9090/rules/disable \
  -H "Authorization: Bearer corec-secret-token" \
  -H "Content-Type: application/json" \
  -d '{"name": "overtemp-alarm", "disabled": false}'
```

```bash [禁用规则（index，向后兼容）]
curl -X PATCH http://localhost:9090/rules/disable \
  -H "Authorization: Bearer corec-secret-token" \
  -H "Content-Type: application/json" \
  -d '{"index": 1, "disabled": true}'
```

:::

---

## 规则试算

离线试算：将一条 match 表达式在**临时规则引擎**中编译，并对一个样例数据点求值——**不触碰生产规则集**（不修改任何规则、不影响命中统计）。用于在保存规则前验证表达式的语法与语义，避免"保存后靠生产数据暴露编译错误"。

试算直接编译并求值 `match` 表达式：`action`/`target` 的合法性属于配置校验（config.validate）的职责，试算只关心 `match` 表达式本身。

试算把**编译错误**与**求值错误**都原样返回给规则作者：写错类型（如对 string 值做 `value > 90`）会得到 400 与具体原因，而不是一个无声的 `matched: false`。

### 请求

```http
POST /rules/preview
Content-Type: application/json
```

#### 请求体

```json
{
  "match": "tag == 'temperature' && value > 95",
  "point": {
    "driver": "plc1",
    "device": "",
    "group": "g1",
    "tag": "temperature",
    "value": 96.5,
    "type": "float64",
    "quality": 0,
    "timestamp": "2024-09-08T10:30:00Z"
  }
}
```

| 字段 | 类型 | 必填 | 说明 |
|:---|:---|:---|:---|
| `match` | string | 是 | 待试算的 match 表达式。空字符串返回 `400` |
| `point` | object (DataPoint) | 否 | 可只给表达式所需字段。省略时以零值数据点试算，不会读取设备 |

单次与批量试算只接受一个合法的 JSON 对象，字段名区分大小写，不接受重复或未知字段。显式 `type` 必须与 `value` 类型及范围一致，例如 `uint8` 的 `256` 返回 `400`，不会变成 `0`。不指定类型时可使用有限数值、布尔或字符串；大整数请显式指定整数类型并使用可精确编码的客户端。`value: null` 仅限坏质量。`quality` 为 0、1、2，`timestamp` 使用带时区的 RFC 3339，`metadata` 只能包含字符串值。

### 响应

#### 试算成功 — `200 OK`

```json
{
  "matched": true
}
```

| 字段 | 类型 | 说明 |
|:---|:---|:---|
| `matched` | bool | 拥有该 match 表达式的规则是否会在此样例点上命中 |

#### 表达式编译错误 — `400 Bad Request`

错误信息**原样返回**（不做脱敏），便于前端在表达式编辑器旁直接展示 expr 的具体报错（含源码位置指示行）：

```json
{
  "error": "compile expression \"tag ==\" (translated: \"tag ==\"): unexpected token EOF (1:6)\n | tag ==\n | .....^"
}
```

**求值错误**同样原样返回 `400`（不会被静默吞成"未匹配"）。如对 string 值做数值比较：

```json
{
  "error": "expression evaluation failed: invalid operation: string > int (1:7)\n | value > 90\n | ......^"
}
```

#### 请求格式错误 — `400 Bad Request`

```json
{
  "error": "expected one valid JSON request"
}
```

#### match 为空 — `400 Bad Request`

```json
{
  "error": "match is required"
}
```

#### 引擎不支持 — `501 Not Implemented`

当引擎未实现可选角色接口 `core.RulePreviewer`（如测试替身、第三方 Engine 实现）时返回：

```json
{
  "error": "rule preview not supported by this engine"
}
```

### 示例

::: code-group

```bash [命中试算]
curl -X POST http://localhost:9090/rules/preview \
  -H "Authorization: Bearer corec-secret-token" \
  -H "Content-Type: application/json" \
  -d '{
    "match": "value > 95",
    "point": {"driver": "plc1", "tag": "temperature", "value": 96.5, "type": "float64", "quality": 0, "timestamp": "2024-09-08T10:30:00Z"}
  }'
# → {"matched": true}
```

```bash [编译错误试算]
curl -X POST http://localhost:9090/rules/preview \
  -H "Authorization: Bearer corec-secret-token" \
  -H "Content-Type: application/json" \
  -d '{"match": "value >", "point": {"tag": "t", "value": 1}}'
```

:::

### 典型用法

```bash
# 在 Dashboard 规则编辑器中：先试算，再保存
# 1. 从 GET /tags 复制真实数据点作为样例，试算新表达式
curl -X POST http://localhost:9090/rules/preview \
  -H "Authorization: Bearer corec-secret-token" \
  -H "Content-Type: application/json" \
  -d '{"match": "value > 95 && value in 0..200", "point": {"driver": "plc1", "group": "safety", "tag": "temperature", "value": 96.5, "type": "float64", "quality": 0}}'
# → {"matched": true} 后再写入配置并 PUT /configs
```

## 批量试算 — `POST /rules/preview/batch`

单条表达式对多个样本逐项求值。与 `POST /rules/preview` 一样在隔离引擎里运行，**不触碰活动规则集**；区别是一次提交多组样本，并可按样本给出期望值，用于核对边界条件。

### 请求

```json
{
  "match": "value > 90",
  "cases": [
    { "point": { "driver": "plc1", "tag": "temp", "value": 95 }, "expected": true },
    { "point": { "driver": "plc1", "tag": "temp", "value": 20 }, "expected": true },
    { "point": { "driver": "plc1", "tag": "temp", "value": 20 } }
  ]
}
```

| 字段 | 说明 |
|:---|:---|
| `match` | 待验证的表达式，必填 |
| `cases` | 样本列表，1~20 条；`expected` 可选，给出时期望值参与比对 |

### 响应

```json
{
  "results": [
    { "index": 0, "matched": true,  "expected": true, "ok": true },
    { "index": 1, "matched": false, "expected": true, "ok": false },
    { "index": 2, "matched": false, "ok": true }
  ],
  "errors": 0
}
```

| 字段 | 说明 |
|:---|:---|
| `results[].matched` | 该样本的实际求值结果 |
| `results[].ok` | 有 `expected` 时是否一致；无 `expected` 时为 `true` |
| `results[].error` | 该样本的求值错误（例如类型不匹配） |
| `errors` | 求值失败的样本数 |
| `compile_error` | 仅当**所有**样本以同一条错误失败时给出，此时错误来自表达式本身 |

`cases` 为空、超过 20 条、`match` 为空 → `400`；引擎未实现试算能力 → `501`。

::: tip 判定是后端算的
`matched` 由隔离引擎实际求值得出，不由调用方声明。批量结果为**单条表达式对单个样本**的结论，不等同于完整规则链或物理动作仿真。
:::
