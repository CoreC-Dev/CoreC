# 数据流图

下方为 archify 生成的交互式数据流图，展示 CoreC 上行采集管道的完整数据流转。点击图片可全屏查看：

<DiagramFrame src="/diagrams/corec-dataflow.html" title="CoreC 数据流图" height="720px" />

## 管道阶段

| 阶段 | 组件 | 数据类型 | 说明 |
|:---|:---|:---|:---|
| Devices | PLC / S7 / OPC UA | `TagValue` | 设备原始读数（tag, value, type, quality, timestamp） |
| Ingest | Scheduler | `TagValue` | `Driver.Read` 按 interval 分组，goroutine 并行读取 |
| Core | onDriverData → DataBus.Push → Processing Loop | `DataPoint` | TagValue 被 enriched 为 DataPoint（加 driver、group）；主通道多 worker（`runtime.NumCPU()`）并发消费，快周期任务（interval ≤ 1s）进入高优先级通道由 2 个专属 worker 消费 |
| Route | Rule Engine | `DataPoint` | 优先级匹配，决定 forward/drop/alert/transform/mirror |
| Cloud | MQTT / HTTP | `DataPoint` | 发布到云端（连接池 / token 确认） |

## 数据类型转换

```
输入：TagValue                          输出：DataPoint
┌──────────────────┐                   ┌──────────────────────┐
│ Tag       string │                   │ Driver    string     │
│ Value     any    │                   │ Device    string     │
│ Type      DataType│  ──enrich──►     │ Group     string     │
│ Quality   Quality│                   │ Tag       string     │
│ Timestamp time   │                   │ Value     any       │
│ Error     error  │                   │ Type      DataType   │
└──────────────────┘                   │ Quality   Quality   │
                                       │ Timestamp time      │
                                       │ IsStale   bool      │
                                       │ Metadata  map       │
                                       └──────────────────────┘
```

`onDriverData()` 是核心转换点：从「裸设备读数」变成「可路由的工业数据点」。

## 背压策略

当采集速度超过处理速度时：

```
DataBus.Push(point)
  ├─ 有空间 → ch <- point     // 直接塞入
  └─ 满了   → 尝试移除最旧点 → 重试一次，仍满则丢弃新点
```

DataBus 入队不等空位，丢弃的旧点和新点都按通道计数。若同时启用[错相与优先级容量](/config/global#错相与优先级容量)，参与错相的任务可在进入 DataBus **之前**短暂错开本轮结果的交付。

## 交付语义（Delivery Semantics）

正向数据链路（Batcher → Transport）采用 **at-least-once** 重试与回放语义，不保证 exactly-once。队列接收不代表发布成功；断网、背压驱逐、磁盘故障等情况下仍可能丢点。

- **部分失败 → 仅重发失败子集**。MQTT 部分失败时仅重发失败子集（`core.BatchPublishError` 按索引收缩）；返回无索引错误的传输（如 HTTP 整批 POST）仍整批重试。MQTT 默认 QoS 1（broker 侧同样 at-least-once），重复消息会被投给订阅者。
- **主备切换**。主传输重试耗尽后直接向备用传输发送一次未确认的点；不会递归切换。剩余点按主传输名落盘，回放只走原主传输。确认丢失可能使主备两端都收到同一点。
- **离线回放可能重复**。部分成功时原子替换为失败子集，全部成功后删除文件；若进程在接收端确认后、更新或删除文件前崩溃，重启后会再次回放原批次。`os.Remove` 失败（日志记录 Warn）时该批同样会于下一轮重复发布。
- **下游幂等建议**：消费侧按 **(driver, tag, timestamp)** 去重（或利用 QoS 1 + 幂等存储），将重复投递合并为一次写入。
- **关停窗口**：优雅关停时，排队的整批和尾批共享关停时间预算；预算耗尽或发送被取消时，未确认点在启用离线缓冲且写盘成功时保留。仍滞留在 DataBus 通道、未被处理管线消费的点位在关停时被丢弃——丢弃有 Warn 日志并计入 error 计数，但不会落盘。第二个 SIGINT/SIGTERM 会强制退出，正在进行的 flush 不再保证完成。

## 链式入站（Chained-core Inbound）

传输可通过 `Transport.OnData()` 接收上游数据（如另一个 CoreC 实例经 MQTT `data-topic` 或 HTTP webhook 推送），由 `startDataListener` goroutine 送入 DataBus，复用同一条处理管道：

```
上游 CoreC → Transport.OnData() → startDataListener → DataBus.Push → ProcessingLoop(多worker) → Rule → Publish
```

这条路径与上行采集汇合于 DataBus，使多级 CoreC 可链式级联而无需额外接线。

## 下行控制

下行控制（Downlink）不经过 DataBus，由每个传输在 `AddTransport` 时启动的独立 `startCommandListener` goroutine 按传输逐个处理命令分发：

```
MQTT command-topic → Transport.OnCommand() → startCommandListener → Driver.Write() → Device
```

命令并发度有上界（默认 16，`core.DefaultCommandConcurrency`），写失败按指数退避重试（默认 3 次），耗尽或命中不可重试的配置类错误后进入死信队列。中继节点没有目标驱动的本地实例时，会经实现了 `core.CommandForwarder` 的传输把命令转发给下游节点（链式命令透传）。

详见 [架构总览](/architecture/overview) 中的完整架构图。
