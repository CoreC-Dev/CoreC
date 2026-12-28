package engine

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"runtime/metrics"
	"runtime/trace"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

const (
	sustainedPeriod = 100 * time.Millisecond
	sustainedTags   = 100
	sustainedStall  = 5 * time.Second
)

// COREC_SUSTAINED=30m go test ./engine -run '^TestSustainedEngine$' -v -count=1 -timeout=35m
// For the longer/faster runs use COREC_SUSTAINED=24h, -timeout=25h and/or COREC_SUSTAINED_RATE=100000.
func TestSustainedEngine(t *testing.T) {
	raw := os.Getenv("COREC_SUSTAINED")
	if raw == "" || testing.Short() {
		t.Skip("set COREC_SUSTAINED to a duration and omit -short")
	}
	duration, n := sustainedSettings(t, raw)
	traceFault := sustainedTrace(t)
	sink, cfg := newSustainedLoad(n, uint64(duration/sustainedPeriod))
	e := New().(*CoreCEngine)
	sink.engine = e
	logBase := e.DroppedBreakdown().LogEvents
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	cpu := sustainedCPU()
	start := time.Now()
	if err := e.Start(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	t.Logf("engine startup=%s; planned due time is per-device activation + phase + cycle*period", time.Since(start))
	bus := e.processing.dataBus
	scheduler := e.lifecycle.scheduler
	t.Logf("fast-only plan=%d pts/s duration=%s drivers=%d cycles/driver=%d expected=%d GOMAXPROCS=%d workers(main/priority)=%d/%d capacities(main/priority)=%d/%d reserve=%d (less normal burst capacity; mixed traffic untested)",
		n*sustainedTags*int(time.Second/sustainedPeriod), duration, n, sink.cycles, sink.expected, runtime.GOMAXPROCS(0),
		e.processing.numWorkers, e.processing.numHighPriorityWorkers, cap(bus.Channel()), cap(bus.HighPriorityChannel()), cfg.Global.Engine.PriorityReserve)

	sink.wait(t, e, start, traceFault)
	// Stop only the producers first. Stop on the whole engine can discard queued points.
	scheduler.cancel()
	scheduler.wg.Wait()
	var overruns, readFailures uint64
	for _, h := range scheduler.Health() {
		overruns += h.OverrunsTotal
	}
	// Producers have joined. EngineStats.TotalErrors does not count read failures.
	for _, runner := range scheduler.tasks {
		readFailures += runner.readFailuresTotal
	}
	if traceFault != nil && (overruns+readFailures+sink.skipped+sink.late != 0) {
		traceFault()
	}
	dropped := uint64(bus.PushDropped() + bus.HighPriorityPushDropped())
	deadline := time.Now().Add(sustainedStall)
	for e.stats.totalPublish.Load()+dropped < e.stats.totalRead.Load() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if err := e.Stop(); err != nil {
		t.Error(err)
	}
	elapsed := time.Since(start)
	cpu = sustainedCPU() - cpu
	runtime.ReadMemStats(&after)
	stats := e.Stats()
	drops := e.DroppedBreakdown()
	drops.LogEvents -= logBase
	route := stats.TransportStats["sink"].Delivery
	t.Logf("wall=%s read=%d published=%d sink=%d unique=%d unissued=%d read_without_unique=%d duplicates=%d invalid=%d actual(read/unique)=%.3f/%.3f pts/s",
		elapsed, stats.TotalRead, stats.TotalPublish, sink.unique+sink.duplicates+sink.invalid, sink.unique, int64(sink.expected)-int64(stats.TotalRead), int64(stats.TotalRead)-int64(sink.unique), sink.duplicates, sink.invalid,
		float64(stats.TotalRead)/elapsed.Seconds(), float64(sink.unique)/elapsed.Seconds())
	t.Logf("drops=%+v delivery=%+v errors=%d scheduler_overruns=%d reads_late_by_period=%d early=%d", drops, route, stats.TotalErrors, overruns, sink.late, sink.early)
	t.Logf("skipped schedule slots before later ticks=%d invalid_ticks=%d scheduler_read_failures=%d", sink.skipped, sink.invalidTicks, readFailures)
	t.Logf("due->read %s; due->sink %s; read->sink %s", &sink.readLag, &sink.dueAge, &sink.readAge)
	t.Logf("heap(start/end)=%d/%d bytes allocated=%d GC=%d pause=%s Go_busy_CPU_est=%.2fs goroutines=%d",
		before.HeapAlloc, after.HeapAlloc, after.TotalAlloc-before.TotalAlloc, after.NumGC-before.NumGC,
		time.Duration(after.PauseTotalNs-before.PauseTotalNs), cpu, runtime.NumGoroutine())
	sink.check(t)
	if stats.TotalRead != sink.expected || stats.TotalPublish != sink.expected ||
		route == nil || route.Primary != sink.expected || route.Dropped+route.Enqueued != 0 || stats.TotalErrors != 0 ||
		drops.DataBusMain+drops.DataBusPriority+drops.SlowSubscriber+drops.BadQuality != 0 || overruns != 0 || readFailures != 0 {
		t.Error("sustained schedule or exact single-route delivery failed")
	}
}

func sustainedSettings(t *testing.T, raw string) (duration time.Duration, drivers int) {
	t.Helper()
	duration, err := time.ParseDuration(raw)
	if err != nil || duration <= 0 || duration > 24*time.Hour || duration%sustainedPeriod != 0 {
		t.Fatal("COREC_SUSTAINED must be a positive multiple of 100ms up to 24h")
	}
	switch os.Getenv("COREC_SUSTAINED_RATE") {
	case "", "50000":
		return duration, 50
	case "100000":
		return duration, 100
	default:
		t.Fatal("COREC_SUSTAINED_RATE must be 50000 or 100000")
		return 0, 0
	}
}

// Each driver has one scheduled task. Only a contiguous prefix of complete
// cycles may retire: any later arrival for that prefix is a duplicate.
type sustainedDriver struct {
	*scaleMockDriver
	sink     *sustainedSink
	id       uint64
	phase    time.Duration
	epoch    time.Time
	runner   *taskRunner
	reads    uint64
	nextTick uint64
	next     uint64
	frames   [128]sustainedFrame
}

type sustainedFrame struct {
	issued time.Time
	seen   [2]uint64
}

func (d *sustainedDriver) Start(context.Context) error {
	d.epoch = time.Now().Add(d.phase)
	return nil
}

func (d *sustainedDriver) due(seq uint64) time.Time {
	return d.epoch.Add(time.Duration(seq+1) * sustainedPeriod)
}

// The ticker is created after activation and the one-time phase delay.
// A late wakeup does not move the tick into the callback's wall-clock slot.
func sustainedCycle(epoch, tick time.Time) (uint64, bool) {
	cycle := tick.Sub(epoch) / sustainedPeriod
	if cycle < 1 {
		return 0, false
	}
	return uint64(cycle - 1), true
}

// This fixture never replaces a task. Resolve it on the first synchronous
// callback, which can precede the return from engine.Start.
func (d *sustainedDriver) scheduledTick() time.Time {
	if d.runner == nil {
		s := d.sink.engine.lifecycle.scheduler
		s.mu.RLock()
		defer s.mu.RUnlock()
		d.runner = s.tasks[d.name+"_"+sustainedPeriod.String()]
		if d.runner == nil {
			return time.Time{}
		}
	}
	return d.runner.timing.tick
}

func (d *sustainedDriver) Read(_ context.Context, tags []string) ([]core.TagValue, error) {
	s := d.sink
	seq, validTick := sustainedCycle(d.epoch, d.scheduledTick())
	s.mu.Lock()
	if !validTick || seq < d.nextTick || !slices.Equal(tags, d.tags) {
		s.invalidTicks++
		s.mu.Unlock()
		return nil, fmt.Errorf("invalid scheduled tick or tags for %s", d.name)
	}
	s.skipped += min(seq, s.cycles) - d.nextTick
	d.nextTick = min(seq+1, s.cycles)
	if seq >= s.cycles || seq-d.next >= uint64(len(d.frames)) {
		s.mu.Unlock()
		return nil, nil
	}
	now := time.Now()
	lag := now.Sub(d.due(seq))
	s.readLag.observe(lag)
	if lag < 0 {
		s.early++
	} else if lag >= sustainedPeriod {
		s.late++
	}
	d.reads++
	d.frames[seq%uint64(len(d.frames))].issued = now
	s.mu.Unlock()

	// Encode the configured driver, tag and cycle, independently of arrival order.
	base := (seq*uint64(len(s.drivers)) + d.id) * sustainedTags
	for i := range d.values {
		d.values[i].Value = base + uint64(i)
		d.values[i].Type = core.TypeUint64
		d.values[i].Timestamp = now
	}
	return d.values, nil
}

type sustainedSink struct {
	scaleMockTransport
	engine           *CoreCEngine
	drivers          []*sustainedDriver
	cycles, expected uint64
	done             chan struct{}

	mu                                       sync.Mutex // both priority workers, driver cursors and progress snapshots
	unique, duplicates, invalid, late, early uint64
	skipped, invalidTicks                    uint64
	readLag, dueAge, readAge                 sustainedHistogram
}

func (s *sustainedSink) check(t *testing.T) {
	t.Helper()
	if s.unique != s.expected || s.invalid+s.duplicates+s.early+s.late+s.skipped+s.invalidTicks != 0 {
		t.Error("incomplete, invalid, duplicated or off-cadence traffic")
	}
	if s.dueAge.withinPeriod*100 < s.unique*99 {
		t.Error("fewer than 99% of received points reached the sink within one period")
	}
}

func (s *sustainedSink) Publish(_ context.Context, p core.DataPoint) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := p.Value.(uint64)
	if !ok || id >= s.expected || p.Type != core.TypeUint64 || p.Quality != core.QualityGood || p.Timestamp.IsZero() {
		s.invalid++
		return nil
	}
	tag := id % sustainedTags
	row := id / sustainedTags
	d := s.drivers[row%uint64(len(s.drivers))]
	seq := row / uint64(len(s.drivers))
	if p.Driver != d.name || p.Device != "" || p.Tag != d.tags[tag] || p.Metadata["rule"] != "all" {
		s.invalid++
		return nil
	}
	if seq < d.next {
		s.duplicates++
		return nil
	}
	frame := &d.frames[seq%uint64(len(d.frames))]
	if seq-d.next >= uint64(len(d.frames)) || frame.issued.IsZero() || !frame.issued.Equal(p.Timestamp) {
		s.invalid++
		return nil
	}
	word := &frame.seen[tag/64]
	bit := uint64(1) << (tag % 64)
	if *word&bit != 0 {
		s.duplicates++
		return nil
	}
	*word |= bit
	for {
		head := &d.frames[d.next%uint64(len(d.frames))]
		if head.seen != [2]uint64{^uint64(0), 1<<(sustainedTags-64) - 1} {
			break
		}
		*head = sustainedFrame{}
		d.next++
	}
	now := time.Now()
	s.dueAge.observe(now.Sub(d.due(seq)))
	s.readAge.observe(now.Sub(p.Timestamp))
	s.unique++
	if s.unique == s.expected {
		close(s.done)
	}
	return nil
}

func newSustainedLoad(n int, cycles uint64) (*sustainedSink, *core.Config) {
	const kind = "sustained-memory"
	cfg := &core.Config{
		Transports: []core.TransportConfig{{Name: "sink", Type: kind}},
		Rules:      []core.RuleConfig{{Name: "all", Match: "ALL", Action: "forward", Target: "sink"}},
	}
	cfg.Global.Engine.SpreadReads = true
	cfg.Global.Engine.PriorityReserve = 4096
	s := &sustainedSink{cycles: cycles, expected: cycles * uint64(n) * sustainedTags, done: make(chan struct{})}
	tags := make([]string, sustainedTags)
	for i := range tags {
		tags[i] = fmt.Sprintf("tag_%03d", i)
	}
	byName := make(map[string]*sustainedDriver, n)
	for i := range n {
		name := fmt.Sprintf("dev_%03d", i)
		d := &sustainedDriver{scaleMockDriver: newScaleMockDriver(name, tags), sink: s, id: uint64(i)}
		s.drivers = append(s.drivers, d)
		byName[name] = d
		config := core.DriverConfig{Name: name, Type: kind, Tags: make([]core.TagConfig, len(tags))}
		for j, tag := range tags {
			config.Tags[j] = core.TagConfig{Name: tag, Address: tag, Type: "uint64", Interval: sustainedPeriod.String()}
		}
		cfg.Drivers = append(cfg.Drivers, config)
	}
	for name, phase := range startupPhases(cfg, core.DefaultTagInterval) {
		byName[name].phase = phase
	}
	core.RegisterDriver(kind, func(c core.DriverConfig) (core.Driver, error) { return byName[c.Name], nil })
	core.RegisterTransport(kind, func(core.TransportConfig) (core.Transport, error) { return s, nil })
	return s, cfg
}

// COREC_SUSTAINED_TRACE_DIR opts into a diagnostic run, not a throughput
// comparison. Save one recent runtime window on a fault, never a day-long trace.
func sustainedTrace(t *testing.T) func() {
	t.Helper()
	dir := os.Getenv("COREC_SUSTAINED_TRACE_DIR")
	if dir == "" {
		return nil
	}
	recorder := trace.NewFlightRecorder(trace.FlightRecorderConfig{MinAge: 2 * time.Second, MaxBytes: 4 << 20})
	if err := recorder.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(recorder.Stop)
	t.Log("diagnostic run with runtime tracing enabled")
	return sync.OnceFunc(func() {
		file, err := os.CreateTemp(dir, "corec-schedule-*.trace")
		if err != nil {
			t.Error(err)
			return
		}
		_, writeErr := recorder.WriteTo(file)
		closeErr := file.Close()
		if writeErr != nil || closeErr != nil {
			t.Errorf("incomplete trace %s: write=%v close=%v", file.Name(), writeErr, closeErr)
			return
		}
		t.Logf("scheduler trace: %s", file.Name())
	})
}

func (s *sustainedSink) wait(t *testing.T, e *CoreCEngine, start time.Time, traceFault func()) {
	watch := time.NewTicker(sustainedPeriod)
	defer watch.Stop()
	progress := time.NewTicker(time.Minute)
	defer progress.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-watch.C:
			s.mu.Lock()
			for _, d := range s.drivers {
				if d.next < s.cycles && time.Since(d.due(d.next)) > sustainedStall {
					t.Errorf("stalled driver=%s first incomplete cycle=%d reads=%d", d.name, d.next, d.reads)
					s.mu.Unlock()
					return
				}
			}
			fault := s.skipped+s.late+s.early+s.invalidTicks != 0
			s.mu.Unlock()
			if traceFault != nil && fault {
				traceFault()
			}
		case <-progress.C:
			var mem runtime.MemStats
			runtime.ReadMemStats(&mem)
			s.mu.Lock()
			unique, late := s.unique, s.late
			s.mu.Unlock()
			elapsed := time.Since(start)
			t.Logf("wall=%s read=%d unique=%d/%d actual=%.2f pts/s late=%d drops=%+v heap=%d goroutines=%d", elapsed.Round(time.Millisecond),
				e.stats.totalRead.Load(), unique, s.expected, float64(unique)/elapsed.Seconds(), late, e.DroppedBreakdown(), mem.HeapAlloc, runtime.NumGoroutine())
		}
	}
}

// Millisecond upper bounds; the tail bucket uses the observed maximum.
type sustainedHistogram struct {
	bins         [1001]uint64
	n            uint64
	withinPeriod uint64
	max          time.Duration
}

func (h *sustainedHistogram) observe(d time.Duration) {
	h.bins[min(1000, (max(d, 0)+time.Millisecond-1)/time.Millisecond)]++
	h.n++
	if d <= sustainedPeriod {
		h.withinPeriod++
	}
	h.max = max(h.max, d)
}

func (h *sustainedHistogram) String() string {
	if h.n == 0 {
		return "no samples"
	}
	var count uint64
	for ms, n := range &h.bins {
		count += n
		if count*100 >= h.n*99 {
			upper := time.Duration(ms) * time.Millisecond
			if ms == len(h.bins)-1 {
				upper = h.max
			}
			return fmt.Sprintf("n=%d p99<=%s max=%s", h.n, upper, h.max)
		}
	}
	return "no samples"
}

func sustainedCPU() float64 {
	samples := []metrics.Sample{{Name: "/cpu/classes/total:cpu-seconds"}, {Name: "/cpu/classes/idle:cpu-seconds"}}
	metrics.Read(samples)
	return samples[0].Value.Float64() - samples[1].Value.Float64()
}
