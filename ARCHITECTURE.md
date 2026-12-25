# ARCHITECTURE.md

> CoreC 领域与包分层地图。依赖方向规则是**不可违反的约束**，由 `archtest/` 结构测试机械强制。

## 架构风格

**六边形可插拔（Ports & Adapters）**。核心定义接口缝隙（`core.Driver`、`core.Transport`、`core.Rule`），驱动/传输/规则作为适配器实现这些接口，通过 `init()` 工厂注册到全局 registry。入口 `cmd/corec` 做 wiring：加载配置 → 构建引擎 → 启动 hub → 空导入触发插件注册。

## 数据流

```
南向设备                    核心引擎                     北向传输
┌─────────┐            ┌──────────────┐            ┌─────────┐
│ Modbus  │──Read──→   │  Scheduler   │            │  MQTT   │
│ OPC UA  │──Read──→   │  ↓           │  ─Push──→  │  HTTP   │
│ S7      │──Read──→   │  Rules       │  ─Push──→  │(webhook)│
│         │←─Write──   │  ↓           │            │         │
│         │            │  Transport   │            │         │
└─────────┘            └──────────────┘            └─────────┘
       ↑                                                ↑
       └────────── 控制指令（反向流）──────────────────┘
```

- **正向流**：Driver.Read → DataBus → Rule 变换 → Batcher → Transport.Publish
- **反向流**：Transport 收到命令 → HMAC 校验（transport/mqtt 命令处理）→ 引擎 `writeManager`（engine/write_manager.go）→ Driver.Write → PLC

## 包分层与依赖方向

```
Layer 0 (接口层):    core
Layer 1 (适配层):    driver/{modbus,opcua,s7} + driverbase   transport/{mqtt,httppush,notify} + transport/parser   rule
Layer 2 (编排层):    engine   hub/{route,executor}
Layer 3 (支撑层):    config   common   log
Layer 4 (入口层):    cmd/corec（wiring 点，装配一切）
```

### 依赖方向规则（允许边表）

判定源：`archtest/arch_test.go` 的 `allowedDeps`（default-deny——未列出的新包零内部依赖，须先在此分类）。

| 包 | 允许依赖（→） | 禁止 |
|---|---|---|
| `core` | （无，纯接口/类型） | 依赖任何业务包 |
| `common`（纯工具包） | （无） | 依赖任何业务包 |
| `driver/*` | `core`, `common`, `driverbase` | 依赖 `engine`/`transport`/`hub`/`config`/其他 `driver/*` |
| `driverbase` | `core`, `common` | 依赖 `driver/*`/`engine`/`transport`/`hub`/`config` |
| `transport/*` | `core`, `common`, `transport/parser` | 依赖 `engine`/`driver`/`hub`/`config`/其他 `transport/*`（可依赖 `transport/parser`，但 `parser` 不得反向依赖其他 transport） |
| `rule` | `core`, `common` | 依赖 `engine`/`driver`/`transport`/`hub` |
| `engine` | `core`, `common`, `rule`, `log`, `engine/*` | 依赖 `hub`/`cmd`/`driver`/`transport`/`config`（驱动/传输经 `core` 接口解耦，装配在 `cmd/corec`） |
| `hub/*` | `core`, `common`, `config`, `log`, `hub/*` | 依赖 `driver`/`transport`/`rule`/`engine`（引擎实例经 `route.SetEngine` 运行时注入，无编译期依赖） |
| `config` | `core`(仅类型), `common` | 依赖 `engine`/`driver`/`transport`/`hub` |
| `log` | `core`, `common/observable` | 依赖 `engine`/`driver`/`transport`/`hub`/`config` |
| `cmd/corec`、`driver/all`、`transport/all`、`demo/*` | 所有（wiring 点） | — |

**跨域禁止**：`driver/modbus` 不可依赖 `driver/opcua` 或 `driver/s7`；`transport/mqtt` 不可依赖 `transport/httppush`。

## Go 接口兼容

导出接口有可直接替换的入口时，先用 Go 的 `Deprecated:` 标明迁移路径，保留原签名、行为和兼容测试。移除必须经过至少一个带弃用提示的正式发布，并在明确允许破坏兼容的发布中列出迁移方法。仓内无调用不是移除依据。

- `common/util.ReconnectLoopWithBreaker` 可迁移到 `ReconnectLoopWithBreakerCounted`，无需计数时末参数传 `nil`；`route.ReCreateServer` 可迁移到 `ReCreateServerWithError` 并处理启动错误。
- `executor.RawConfigYAML` 是不含版本的明文读取；`log.SubscribeWithBuffer` 支持显式缓冲大小。两者仍是支持的公开能力。
- 新能力通过可选角色暴露，例如 `core.PointSnapshotProvider`。不具备角色的 `core.Engine` 实现仍可提供原有服务。

## 插件注册机制

```
cmd/corec/main.go
  import (
      _ "github.com/.../driver/all"     // 触发 driver/modbus, opcua, s7 的 init()
      _ "github.com/.../transport/all"   // 触发 transport/mqtt, httppush, notify 的 init()
  )
```

每个驱动/传输包的 `init()` 调用 `core.RegisterDriver()` / `core.RegisterTransport()` 注册工厂函数。`all` 包仅做空导入聚合。新增插件须在对应 `all` 包添加空导入。

## 核心接口缝隙

| 接口 | 职责 |
|------|------|
| `core.Driver` | 南向设备读写：生命周期、读/写/订阅、元数据与能力 |
| `core.Transport` | 北向推送：生命周期、发布（单条/批量）、命令/数据反向通道 |
| `core.IngestPreviewer` | 纯入站样本解析；由入口向 hub 注入，不创建传输或访问活动引擎 |
| `core.Rule` | 规则求值：匹配、动作/目标、优先级、变换与继续语义 |
| `core.RuleEngine` | 规则集管理：设置规则/子规则、匹配、统计、启用/禁用 |

## 关停顺序

```
signal.Notify(SIGINT, SIGTERM) → hub.Stop() → engine.Stop()
  → cancel()（级联取消所有子 ctx）
  → discovery.Stop()
  → derivedEvaluator.stop()（派生标签求值器；须先于 stopComponents 关闭其推入的 dataBus）
  → scheduler.Stop()（wg 屏障：生产者先于消费者静默）
  → stopComponents():
      drivers（逐个带超时）
      排空 dataBus（滞留点位计数 + Warn 日志后丢弃）
      batchers（带超时；flushFinal 余量发布）
      transports（逐个带超时）
      dataBus.Close() → ruleProviders → tagWatchers
  → wg.Wait()（收集 processingLoop/listener goroutine）
  → deadLetterStore.close()（fsync 落盘后的 fd 释放；须在写者全部 join 后）
  → writeAudits.close()
  → alertRegistry.stop()（最后停：全部 worker 已 join，record() 不会与事件通道关闭竞争）
```

- **batchers 先于 transports 停止**（flushFinal 需要存活 transport）。
- **第二个 SIGINT/SIGTERM 强制退出**：优雅关停进行中再次收到信号时进程立即 `os.Exit(1)`，卡住的关停无需 `kill -9`。
- **关停数据语义**：已进入 Batcher 的数据保证被 flush（发布或落盘）；仍滞留在 DataBus 通道、未被处理管线消费的点位在关停时被丢弃（有 Warn 日志与 error 计数，不落盘）。详见 `docs/architecture/dataflow.md` 的交付语义一节。


