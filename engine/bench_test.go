package engine

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
	"github.com/CoreC-Dev/CoreC/rule"
)

// 全链路规模负载测试：N 设备 × M 采集点

// scaleMockDriver 是面向规模测试的高性能 mock 驱动。
// Read 直接返回预分配的 TagValue 切片，零 I/O 延迟，
// 从而测量的是核心本身的调度/总线/规则/缓存/发布开销。
type scaleMockDriver struct {
	name   string
	tags   []string
	values []core.TagValue
	status core.DriverStatus
}

func newScaleMockDriver(name string, tags []string) *scaleMockDriver {
	vals := make([]core.TagValue, len(tags))
	for i, t := range tags {
		vals[i] = core.TagValue{
			Tag:       t,
			Value:     42.5,
			Type:      core.TypeFloat64,
			Quality:   core.QualityGood,
			Timestamp: time.Now(),
		}
	}
	return &scaleMockDriver{
		name:   name,
		tags:   tags,
		values: vals,
		status: core.DriverStatus{Name: name, Type: "scale-mock", State: core.StateConnected},
	}
}

func (d *scaleMockDriver) Init(ctx context.Context, config core.DriverConfig) error {
	d.name = config.Name
	d.status = core.DriverStatus{Name: config.Name, Type: config.Type, State: core.StateConnected}
	return nil
}
func (d *scaleMockDriver) Start(ctx context.Context) error { return nil }
func (d *scaleMockDriver) Stop() error                     { return nil }
func (d *scaleMockDriver) Restart(ctx context.Context, config core.DriverConfig) error {
	return nil
}
func (d *scaleMockDriver) Read(ctx context.Context, tags []string) ([]core.TagValue, error) {
	now := time.Now()
	for i := range d.values {
		d.values[i].Timestamp = now
	}
	return d.values, nil
}
func (d *scaleMockDriver) Write(ctx context.Context, commands []core.WriteCommand) ([]core.WriteResult, error) {
	results := make([]core.WriteResult, len(commands))
	for i := range results {
		results[i] = core.WriteResult{Success: true}
	}
	return results, nil
}
func (d *scaleMockDriver) Subscribe(ctx context.Context, tags []string) (<-chan core.DataPoint, error) {
	return nil, core.ErrSubscribeNotSupported
}
func (d *scaleMockDriver) Name() string              { return d.name }
func (d *scaleMockDriver) Type() string              { return "scale-mock" }
func (d *scaleMockDriver) Status() core.DriverStatus { return d.status }
func (d *scaleMockDriver) Capabilities() core.DriverCapabilities {
	return core.DriverCapabilities{CanRead: true, CanWrite: true}
}

// scaleMockTransport 是面向规模测试的 mock 传输，计数发布量。
type scaleMockTransport struct {
	name      string
	published atomic.Int64
	status    core.TransportStatus
}

func (t *scaleMockTransport) Init(ctx context.Context, config core.TransportConfig) error {
	t.name = config.Name
	t.status = core.TransportStatus{Name: config.Name, Type: config.Type, State: core.StateConnected}
	return nil
}
func (t *scaleMockTransport) Start(ctx context.Context) error { return nil }
func (t *scaleMockTransport) Stop() error                     { return nil }
func (t *scaleMockTransport) Publish(ctx context.Context, point core.DataPoint) error {
	t.published.Add(1)
	return nil
}
func (t *scaleMockTransport) PublishBatch(ctx context.Context, points []core.DataPoint) error {
	t.published.Add(int64(len(points)))
	return nil
}
func (t *scaleMockTransport) OnCommand() <-chan core.WriteCommand { return nil }
func (t *scaleMockTransport) OnData() <-chan core.DataPoint       { return nil }
func (t *scaleMockTransport) Name() string                        { return t.name }
func (t *scaleMockTransport) Type() string                        { return "scale-mock" }
func (t *scaleMockTransport) Status() core.TransportStatus        { return t.status }

func runScaleTest(b *testing.B, numDrivers, tagsPerDriver int, interval time.Duration) scaleResult {
	b.Helper()
	driverType := fmt.Sprintf("scale-mock-%dx%d", numDrivers, tagsPerDriver)
	core.RegisterDriver(driverType, func(config core.DriverConfig) (core.Driver, error) {
		tags := make([]string, tagsPerDriver)
		for i := range tags {
			tags[i] = fmt.Sprintf("tag_%04d", i)
		}
		return newScaleMockDriver(config.Name, tags), nil
	})

	transportType := fmt.Sprintf("scale-transport-%dx%d", numDrivers, tagsPerDriver)
	var tr *scaleMockTransport
	core.RegisterTransport(transportType, func(config core.TransportConfig) (core.Transport, error) {
		tr = &scaleMockTransport{status: core.TransportStatus{Name: config.Name, Type: config.Type, State: core.StateConnected}}
		return tr, nil
	})

	drivers := make([]core.DriverConfig, numDrivers)
	for i := range numDrivers {
		tags := make([]core.TagConfig, tagsPerDriver)
		for j := range tagsPerDriver {
			tags[j] = core.TagConfig{
				Name:     fmt.Sprintf("tag_%04d", j),
				Address:  fmt.Sprintf("400%03d", j+1),
				Type:     "float64",
				Interval: interval.String(),
			}
		}
		drivers[i] = core.DriverConfig{
			Name:     fmt.Sprintf("dev_%04d", i),
			Type:     driverType,
			Settings: map[string]any{},
			Tags:     tags,
		}
	}

	cfg := &core.Config{
		Drivers: drivers,
		Transports: []core.TransportConfig{
			{Name: "sink", Type: transportType},
		},
		Rules: []core.RuleConfig{
			{Name: "forward-all", Match: "ALL", Action: "forward", Target: "sink"},
		},
	}

	ce := New().(*CoreCEngine)
	started := time.Now()
	if err := ce.Start(b.Context(), cfg); err != nil {
		b.Fatalf("engine start failed: %v", err)
	}
	bus := ce.processing.dataBus

	// Active deltas can straddle in-flight batches. Only the start-through-drain
	// totals reconcile across stages.
	time.Sleep(interval + interval/2)
	activeStart := time.Now()
	readBefore := ce.stats.totalRead.Load()
	confirmedBefore := tr.published.Load()
	dropsBefore := bus.PushDropped() + bus.HighPriorityPushDropped()
	for b.Loop() {
		time.Sleep(5 * interval)
	}
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	goroutines := runtime.NumGoroutine()
	activeRead := ce.stats.totalRead.Load() - readBefore
	activeConfirmed := tr.published.Load() - confirmedBefore
	activeDrops := bus.PushDropped() + bus.HighPriorityPushDropped() - dropsBefore
	activeEnd := time.Now()

	// Freeze producers, then let the single-target, non-batched route settle.
	scheduler := ce.lifecycle.scheduler
	scheduler.cancel()
	scheduler.wg.Wait()
	mainDrops := uint64(bus.PushDropped())
	priorityDrops := uint64(bus.HighPriorityPushDropped())
	read := ce.stats.totalRead.Load()
	deadline := time.Now().Add(5 * time.Second)
	for ce.stats.totalPublish.Load()+mainDrops+priorityDrops < read && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	drained := time.Now()
	var overruns uint64
	for _, health := range scheduler.Health() {
		overruns += health.OverrunsTotal
	}
	stats := ce.Stats()
	confirmed := uint64(tr.published.Load())
	_, _, ageSum, ageCount := ce.stats.labeled.globalAge.Snapshot()
	avgAgeMs := ageSum * 1000 / float64(max(ageCount, 1))
	if err := ce.Stop(); err != nil {
		b.Fatal(err)
	}

	return scaleResult{
		numDrivers:      numDrivers,
		tagsPerDriver:   tagsPerDriver,
		totalTags:       numDrivers * tagsPerDriver,
		interval:        interval,
		startup:         activeStart.Sub(started),
		active:          activeEnd.Sub(activeStart),
		drain:           drained.Sub(activeEnd),
		activeRead:      activeRead,
		activeConfirmed: uint64(activeConfirmed),
		activeDrops:     uint64(activeDrops),
		totalRead:       stats.TotalRead,
		totalPublish:    stats.TotalPublish,
		confirmed:       confirmed,
		mainDrops:       mainDrops,
		priorityDrops:   priorityDrops,
		subscriberDrops: uint64(bus.Dropped()),
		avgAgeMs:        avgAgeMs,
		overruns:        overruns,
		heapMiB:         float64(m.HeapAlloc) / (1 << 20),
		goroutines:      goroutines,
	}
}

type scaleResult struct {
	numDrivers      int
	tagsPerDriver   int
	totalTags       int
	interval        time.Duration
	startup         time.Duration
	active          time.Duration
	drain           time.Duration
	activeRead      uint64
	activeConfirmed uint64
	activeDrops     uint64
	totalRead       uint64
	totalPublish    uint64
	confirmed       uint64
	mainDrops       uint64
	priorityDrops   uint64
	subscriberDrops uint64
	avgAgeMs        float64
	overruns        uint64
	heapMiB         float64
	goroutines      int
}

func (r scaleResult) balanced() bool {
	return r.totalPublish == r.confirmed && r.totalRead == r.confirmed+r.mainDrops+r.priorityDrops
}

func (r scaleResult) report(b *testing.B) {
	// One iteration is a sampling window, not a point operation.
	b.ReportMetric(0, "ns/op")
	b.ReportMetric(float64(r.totalTags)/r.interval.Seconds(), "planned-pts/s")
	b.ReportMetric(float64(r.activeRead)/r.active.Seconds(), "active-read-pts/s")
	b.ReportMetric(float64(r.activeConfirmed)/r.active.Seconds(), "active-confirmed-pts/s")
	b.ReportMetric(float64(r.activeDrops)/r.active.Seconds(), "active-drop-pts/s")
	wall := (r.startup + r.active + r.drain).Seconds()
	b.ReportMetric(float64(r.totalRead)/wall, "wall-read-pts/s")
	b.ReportMetric(float64(r.confirmed)/wall, "wall-confirmed-pts/s")
	b.ReportMetric(float64(r.mainDrops+r.priorityDrops)/wall, "wall-drop-pts/s")
	b.ReportMetric(100*float64(r.mainDrops+r.priorityDrops)/float64(max(r.totalRead, 1)), "%wall-bus-dropped")
	b.ReportMetric(r.heapMiB, "active-heap-MiB")
	b.ReportMetric(float64(r.goroutines), "active-goroutines")
}

func (r scaleResult) String() string {
	confirmedPct := 100 * float64(r.confirmed) / float64(max(r.totalRead, 1))
	zeroDrops := r.balanced() && r.totalRead > 0 && r.totalRead == r.confirmed && r.subscriberDrops == 0
	return fmt.Sprintf(
		"设备=%d 采集点/设备=%d 总采集点=%d 间隔=%v | "+
			"启动含预热=%v 采样=%v 排空=%v | "+
			"全程读取=%d 发布=%d 接收=%d (%.1f%%) 收支平衡=%t 已读点零丢弃=%t | "+
			"主通道丢弃=%d 高优先级丢弃=%d 订阅丢弃=%d | "+
			"平均数据年龄=%.3fms 读取超限=%d",
		r.numDrivers, r.tagsPerDriver, r.totalTags, r.interval,
		r.startup, r.active, r.drain,
		r.totalRead, r.totalPublish, r.confirmed, confirmedPct, r.balanced(), zeroDrops,
		r.mainDrops, r.priorityDrops, r.subscriberDrops,
		r.avgAgeMs, r.overruns,
	)
}

// BenchmarkScaleEngine measures overload accounting, not lossless capacity.
func BenchmarkScaleEngine(b *testing.B) {
	if testing.Short() {
		b.Skip("skipping scale test in short mode")
	}

	scenarios := []struct {
		name    string
		drivers int
		tags    int
	}{
		{"10dev×100tag", 10, 100},
		{"50dev×100tag", 50, 100},
		{"100dev×100tag", 100, 100},
		{"100dev×500tag", 100, 500},
		{"200dev×500tag", 200, 500},
		{"500dev×200tag", 500, 200},
	}

	const interval = 100 * time.Millisecond
	for _, sc := range scenarios {
		b.Run(sc.name, func(b *testing.B) {
			r := runScaleTest(b, sc.drivers, sc.tags, interval)
			r.report(b)
			b.Log(r)

			if !r.balanced() {
				b.Errorf("unreconciled single-route traffic: %s", r)
			}
			if r.activeRead == 0 || r.activeConfirmed == 0 {
				b.Errorf("no active progress: read=%d confirmed=%d", r.activeRead, r.activeConfirmed)
			}
		})
	}
}

// DataBus 微基准

func BenchmarkDataBusPush(b *testing.B) {
	bus := NewDataBus(8192)
	dp := core.DataPoint{Driver: "d", Tag: "t", Value: 1.0, Timestamp: time.Now()}

	var consumer sync.WaitGroup
	consumer.Go(func() {
		for range bus.Channel() {
		}
	})

	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			bus.Push(dp)
		}
	})
	b.StopTimer()
	b.ReportMetric(100*float64(bus.PushDropped())/float64(b.N), "%push-dropped")
	bus.Close()
	consumer.Wait()
}

func BenchmarkDataBusBroadcast(b *testing.B) {
	benchmarkDataBusBroadcast(b, 10)
}

func BenchmarkDataBusBroadcastManySubs(b *testing.B) {
	for _, numSubs := range []int{1, 10, 50, 100} {
		b.Run(fmt.Sprintf("subs=%d", numSubs), func(b *testing.B) {
			benchmarkDataBusBroadcast(b, numSubs)
		})
	}
}

func benchmarkDataBusBroadcast(b *testing.B, numSubs int) {
	bus := NewDataBus(8192)
	var consumers sync.WaitGroup
	for range numSubs {
		ch, _ := bus.Subscribe("")
		consumers.Go(func() {
			for range ch {
			}
		})
	}

	dp := core.DataPoint{Driver: "d", Tag: "t", Value: 1.0, Timestamp: time.Now()}
	for b.Loop() {
		bus.Broadcast(dp)
	}
	attempts := float64(b.N) * float64(numSubs)
	b.ReportMetric(100*float64(bus.Dropped())/attempts, "%subscriber-dropped")
	bus.Close()
	consumers.Wait()
}

// LatestCache 微基准

func BenchmarkCacheUpdate(b *testing.B) {
	cache := NewLatestCache()
	dp := core.DataPoint{Driver: "dev_0000", Tag: "tag_0000", Value: 42.5, Timestamp: time.Now()}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		cache.Update(dp)
	}
}

func BenchmarkCacheUpdateConcurrent(b *testing.B) {
	cache := NewLatestCache()
	var drivers [100]string
	for i := range drivers {
		drivers[i] = fmt.Sprintf("dev_%04d", i)
	}
	const tagsPerDriver = 500
	points := make([]core.DataPoint, 0, len(drivers)*tagsPerDriver)
	now := time.Now()
	for i := range tagsPerDriver {
		tag := fmt.Sprintf("tag_%04d", i)
		for _, driver := range &drivers {
			dp := core.DataPoint{Driver: driver, Tag: tag, Value: 42.5, Timestamp: now}
			points = append(points, dp)
			cache.Update(dp)
		}
	}

	var worker atomic.Uint64
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := int(worker.Add(1) - 1)
		for pb.Next() {
			cache.Update(points[i%len(points)])
			i++
		}
	})
}

func BenchmarkCacheGetByDriver(b *testing.B) {
	cache := NewLatestCache()
	for i := range 500 {
		cache.Update(core.DataPoint{
			Driver:    "dev_0000",
			Tag:       fmt.Sprintf("tag_%04d", i),
			Value:     42.5,
			Timestamp: time.Now(),
		})
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = cache.GetByDriver("dev_0000")
	}
}

// 规则匹配微基准

func BenchmarkRuleMatchAll(b *testing.B) {
	eng := rule.NewEngine()
	eng.SetRules([]core.RuleConfig{
		{Name: "catch-all", Match: "ALL", Action: "forward", Target: "sink"},
	})

	dp := core.DataPoint{Driver: "d", Tag: "t", Value: 42.5, Timestamp: time.Now()}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		eng.Match(dp)
	}
}

func BenchmarkRuleMatchMany(b *testing.B) {
	for _, numRules := range []int{1, 10, 50, 100} {
		b.Run(fmt.Sprintf("rules=%d", numRules), func(b *testing.B) {
			eng := rule.NewEngine()
			rules := make([]core.RuleConfig, numRules)
			for i := 0; i < numRules-1; i++ {
				rules[i] = core.RuleConfig{
					Name:     fmt.Sprintf("rule-%d", i),
					Match:    fmt.Sprintf("tag == 'nonexistent_%d'", i),
					Action:   "forward",
					Target:   "sink",
					Priority: i,
				}
			}
			rules[numRules-1] = core.RuleConfig{
				Name: "catch-all", Match: "ALL", Action: "forward", Target: "sink", Priority: 999,
			}
			eng.SetRules(rules)

			dp := core.DataPoint{Driver: "d", Tag: "t", Value: 42.5, Timestamp: time.Now()}
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				eng.Match(dp)
			}
		})
	}
}

// 处理流水线微基准（cache + broadcast + rule + publish）

func BenchmarkProcessingPipeline(b *testing.B) {
	for _, numDrivers := range []int{10, 100, 500} {
		for _, tagsPerDriver := range []int{100, 500} {
			label := fmt.Sprintf("dev=%d/tags=%d", numDrivers, tagsPerDriver)
			b.Run(label, func(b *testing.B) {
				e := New().(*CoreCEngine)
				e.runtime.ctx = b.Context()
				e.processing.dataBus = NewDataBus(8192)
				defer e.processing.dataBus.Close()
				sink := &scaleMockTransport{name: "sink"}
				e.transportMgr.transports["sink"] = sink
				e.transportMgr.routes["sink"] = e.transportMgr.newRoute(core.TransportConfig{Name: "sink"})
				if err := e.ruleSet.ruleEngine.SetRules([]core.RuleConfig{
					{Name: "all", Match: "ALL", Action: "forward", Target: "sink"},
				}); err != nil {
					b.Fatal(err)
				}

				points := make([]core.DataPoint, numDrivers*tagsPerDriver)
				idx := 0
				for d := range numDrivers {
					for t := range tagsPerDriver {
						points[idx] = core.DataPoint{
							Driver:    fmt.Sprintf("dev_%04d", d),
							Tag:       fmt.Sprintf("tag_%04d", t),
							Value:     42.5,
							Type:      core.TypeFloat64,
							Timestamp: time.Now(),
						}
						idx++
					}
				}

				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					e.processing.processPoint(points[i%len(points)])
				}
				b.StopTimer()
				if sink.published.Load() != int64(b.N) || e.stats.totalPublish.Load() != uint64(b.N) {
					b.Fatal("missing direct confirmation")
				}
			})
		}
	}
}

// Scheduler 调度吞吐微基准

func BenchmarkSchedulerManyTasks(b *testing.B) {
	const interval = 10 * time.Millisecond
	const tagsPerTask = 10
	for _, numTasks := range []int{10, 100, 500, 1000} {
		b.Run(fmt.Sprintf("tasks=%d", numTasks), func(b *testing.B) {
			var totalRead atomic.Int64
			sched := NewScheduler(
				func(ctx context.Context, driver string, tags []string) ([]core.TagValue, error) {
					vals := make([]core.TagValue, len(tags))
					now := time.Now()
					for i := range vals {
						vals[i] = core.TagValue{Tag: tags[i], Value: 42.5, Timestamp: now}
					}
					return vals, nil
				},
				func(driver string, values []core.TagValue, _ *triggerPlan, _ int) {
					totalRead.Add(int64(len(values)))
				},
				0, // default error-throttle window
			)

			if err := sched.Start(b.Context()); err != nil {
				b.Fatal(err)
			}
			defer sched.Stop()

			for i := range numTasks {
				tags := make([]string, tagsPerTask)
				for j := range tags {
					tags[j] = fmt.Sprintf("tag_%d", j)
				}
				if err := sched.AddTask(core.ScheduleTask{
					ID:       fmt.Sprintf("task-%d", i),
					Driver:   fmt.Sprintf("dev-%d", i),
					Tags:     tags,
					Interval: interval,
				}); err != nil {
					b.Fatal(err)
				}
			}

			time.Sleep(interval + interval/2)
			before := totalRead.Load()
			start := time.Now()
			for b.Loop() {
				time.Sleep(10 * interval)
			}
			read := totalRead.Load() - before
			elapsed := time.Since(start)
			if read == 0 {
				b.Fatal("no points read in active window")
			}
			b.ReportMetric(0, "ns/op")
			b.ReportMetric(float64(numTasks*tagsPerTask)/interval.Seconds(), "planned-pts/s")
			b.ReportMetric(float64(read)/elapsed.Seconds(), "pts/s")
		})
	}
}
