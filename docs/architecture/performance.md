# 高性能设计

核心的高性能不是单一技巧，而是从数据流到 I/O 的**六层设计**，每层解决一个瓶颈。

## 第一层：独立的采集通道

```
Driver goroutine → DataBus 主通道 → 普通 worker ──────┬→ Transport
        └────────→ DataBus 高优先级通道 → 专属 worker ──┘
```

调度任务按采集周期选择带缓冲的 Go channel，两条通道各有独立的处理协程。入队和关闭通过读写锁同步。配置 [错相与优先级容量](/config/global#错相与优先级容量) 可以把一部分普通通道容量转给快通道，不增加总槽位。

## 第二层：Drop-oldest 背压策略

当采集速度超过处理速度时，DataBus 不阻塞生产端，而是**丢最旧、塞最新**；腾位后仍满则丢弃新点，两种丢弃均计数。

高优先级通道的 `PushHighPriority` 采用完全相同的弃旧语义，丢弃数单独记入 `highPriPushDropped`，两条通道的丢弃量分别经 `corec_databus_dropped_total{channel=main|priority}` 暴露。

## 第三层：并行调度

调度器为每个「驱动 + 有效采集周期」组合启动独立 goroutine，用 `time.Ticker` 定时读取。允许错相的独立设备可按读点数分散首拍。若还向快通道转移了容量，这些任务在快通道拥挤时可以用本周期的部分剩余时间错开结果交付，不重置定时器。

## 第四层：非阻塞 fan-out + RWMutex

**实时流订阅**用 `select + default` 非阻塞投递：无订阅者时经原子 `subCount` 快路径跳过加锁；带 filter 的订阅者只收匹配 driver 的点；订阅者通道满时丢弃该点并计数。

**读写锁策略**：LatestCache 采用 64 分片设计（按 driver 名 FNV 哈希分片，每片独立 `sync.RWMutex`，降低多 worker 并发更新时的锁竞争），RuleEngine 用 `sync.RWMutex`，N 个 API 请求并发读不互斥。

**规则匹配**：按 `priority` 升序稳定排序，同优先级保持配置顺序。同一点的普通表达式按需共用只读环境。只在语法树证明开头的 `driver` 或 `tag` 字符串比较足以判定未命中时跳过表达式执行，仍记录未命中。不能根据文本前缀排除后续的 `||` 分支。

## 第五层：原子计数器

引擎的吞吐/错误统计用 `sync/atomic`，无锁、无分配；读取速率用无锁滚动窗口计数器 `metrics.RateWindow`（60 个原子桶，每桶打包「unix 秒 << 24 | 计数」）。每次数据点经过管道时的计数累加是一条 CPU 原子指令，不触发 mutex 调度。超时/降级等调度器健康计数按任务本地累加、在 scheduler 锁下聚合暴露，不占热路径。

## 第六层：传输层 I/O 复用

**HTTP 连接池**预配置（`max-idle-conns`、`max-idle-conns-per-host`、`idle-conn-timeout` 可配），请求超时取传输 `timeout` 设置，复用空闲连接发布。

**MQTT 发布**：paho 客户端 `Publish` 后以 `token.WaitTimeout(publish-timeout)`（默认 5s）等待确认，发布失败即返回错误交给上层重试/落盘；重连由 paho 内置 auto-reconnect 处理（默认开启，重试间隔加 ±20% 抖动防惊群）。配置了 batcher 时，真正的 `PublishBatch` 在 batcher 自己的 flushLoop goroutine 上执行，处理 worker 只做非阻塞入队，不会被网络 I/O 阻塞；批量发布内部并发发出全部点再统一等待，把整批时延从 N×RTT 降到约一个 RTT。

## 附加：读取超时与错误抑制

一次采集中的条件读取和明细读取共享 `read-timeout`。开始第一轮、开始明细读取以及查到驱动准备调用时都会核对取消状态与截止时间。若已过期，不发起对应的读取，不延长预算，也不补发错过的读取。已发出的设备请求仍取决于驱动对取消的支持。

`read failed` 中的 `before first read` 表示尚未开始首轮读取；`before detail read` 表示没有发起明细读取；`before driver I/O` 表示本次调用在进入驱动前被拦截。这些情况不能直接判为设备响应慢。`tick_delay` 是定时器计划时刻到本轮开始的间隔，`context_setup` 是准备读取上下文的耗时，`read_timeout` 是本轮配置的超时预算。`scheduler overrun` 中的 `latency` 从本轮开始计到读取和取消处理结束，包含 `context_setup`，不含 `tick_delay` 和下游交付。

`read_failures_total` 按当前调度任务累计失败轮次，恢复后保留，任务重建时重新计数。调度器对重复的读取错误日志按窗口限频：首次失败或错误信息变化时立即记录，否则每个窗口至多一条。窗口默认 `core.DefaultErrorThrottleWindow`，可经 `global.engine.error-throttle-window` 配置。
