package engine

import (
	"context"
	"log/slog"
	"math"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/CoreC-Dev/CoreC/common/util"
	"github.com/CoreC-Dev/CoreC/core"
)

// scheduler manages periodic data collection tasks using goroutines and tickers.
type scheduler struct {
	mu           sync.RWMutex
	tasks        map[string]*taskRunner
	paused       map[string]bool
	globalPaused atomic.Bool
	readFunc     func(ctx context.Context, driver string, tags []string) ([]core.TagValue, error)
	onData       func(driver string, values []core.TagValue, plan *triggerPlan, priority int)

	// errorThrottleWindow is the time window for suppressing repeated
	// error/overrun log messages. Defaults to core.DefaultErrorThrottleWindow.
	errorThrottleWindow time.Duration

	ctx    context.Context
	cancel context.CancelFunc

	// wg tracks all runTask goroutines so Stop() can wait for
	// them to fully exit before returning.  Without this, a
	// runTask goroutine may still call onData (→ DataBus.Push)
	// after the engine has called DataBus.Close(), causing a
	// send-on-closed-channel panic / data race.
	wg sync.WaitGroup
}

// Only the task goroutine and its synchronous read callback access these
// timestamps. A delayed tick and time spent preparing a timeout are distinct.
type readTiming struct {
	tick, start, ready time.Time
	budget             time.Duration
}

type taskRunner struct {
	task   core.ScheduleTask
	cancel context.CancelFunc

	// Deadband: last reported numeric value per tag
	lastValues map[string]float64
	// lastSent records when each tag's value was last released downstream
	// (deadband skip or not). Heartbeats (enforce-interval) compare against
	// it; tags without a heartbeat never write to the map.
	lastSent map[string]time.Time

	// heartbeats counts samples released by an elapsed enforce-interval
	// heartbeat (atomic: read from the metrics path without s.mu).
	heartbeats atomic.Uint64
	gate       *triggerGate
	phase      readPhase

	// Health and the task goroutine share these three fields. Log throttles
	// and inError are private to the task goroutine.
	healthMu          sync.Mutex
	overrunsTotal     uint64
	consecutiveErrors int
	degraded          bool

	// skipped counts cycles with one or more suppressed details.
	skipped atomic.Uint64

	timing readTiming

	lastErrLog        time.Time
	lastErrMsg        string
	errCount          uint64 // throttled log window only
	readFailuresTotal uint64 // all failed cycles, including recovered failures

	// Overrun throttling state. overrunCount is the windowed counter
	// printed by the throttled log (reset each time the log fires);
	// overrunsTotal is the cumulative lifetime count exposed via
	// Health() for Prometheus — never reset.
	lastOverrunLog time.Time
	overrunCount   uint64
	inError        bool
}

// NewScheduler creates a new scheduler.
// onData is called when data is received, with the task's priority so the
// engine can route fast-interval data to a dedicated high-priority channel.
// errorThrottleWindow is the time window for suppressing repeated error
// logs; <=0 falls back to core.DefaultErrorThrottleWindow.
func NewScheduler(
	readFunc func(ctx context.Context, driver string, tags []string) ([]core.TagValue, error),
	onData func(driver string, values []core.TagValue, plan *triggerPlan, priority int),
	errorThrottleWindow time.Duration,
) *scheduler {
	if errorThrottleWindow <= 0 {
		errorThrottleWindow = core.DefaultErrorThrottleWindow
	}
	return &scheduler{
		tasks:               make(map[string]*taskRunner),
		paused:              make(map[string]bool),
		readFunc:            readFunc,
		onData:              onData,
		errorThrottleWindow: errorThrottleWindow,
	}
}

func (s *scheduler) Start(ctx context.Context) error {
	s.ctx, s.cancel = context.WithCancel(ctx)
	slog.Info("scheduler started")
	return nil
}

func (s *scheduler) Stop() error {
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Lock()
	for _, t := range s.tasks {
		t.cancel()
	}
	s.tasks = make(map[string]*taskRunner)
	s.mu.Unlock()

	s.wg.Wait()

	slog.Info("scheduler stopped")
	return nil
}

func (s *scheduler) AddTask(task core.ScheduleTask) error {
	return addScheduledTask(s, task, readPhase{})
}

func addScheduledTask(s *scheduler, task core.ScheduleTask, phase readPhase) error {
	runner, err := newTaskRunner(task)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx != nil && s.ctx.Err() != nil {
		return s.ctx.Err()
	}

	if existing, ok := s.tasks[task.ID]; ok {
		existing.cancel()
	}

	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	taskCtx, taskCancel := context.WithCancel(ctx)
	runner.cancel, runner.phase = taskCancel, phase
	s.tasks[task.ID] = runner

	s.wg.Add(1)
	go s.runTask(taskCtx, runner)

	slog.Info("task added", "id", task.ID, "driver", task.Driver, "interval", task.Interval, "phase", phase.delay, "tags", len(task.Tags))
	return nil
}

// Health aggregates per-driver scheduler health for Prometheus
// exposure (core.SchedulerHealthProvider). Safe on a nil scheduler (an
// engine that has not started has no scheduler yet): returns nil so
// the metrics route simply omits the families.
//
// Aggregation per driver across all of its tasks: Degraded is true if
// ANY task is auto-degraded; ConsecutiveErrors is the worst streak (max);
// OverrunsTotal/HeartbeatsTotal/TriggerSkipsTotal are sums across tasks.
// Drivers are emitted in sorted name order for deterministic output.
func (s *scheduler) Health() []core.TaskHealth {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	if len(s.tasks) == 0 {
		return nil
	}
	byDriver := make(map[string]*core.TaskHealth, len(s.tasks))
	for _, t := range s.tasks {
		h, ok := byDriver[t.task.Driver]
		if !ok {
			h = &core.TaskHealth{Driver: t.task.Driver}
			byDriver[t.task.Driver] = h
		}
		t.healthMu.Lock()
		if t.degraded {
			h.Degraded = true
		}
		if t.consecutiveErrors > h.ConsecutiveErrors {
			h.ConsecutiveErrors = t.consecutiveErrors
		}
		h.OverrunsTotal += t.overrunsTotal
		t.healthMu.Unlock()
		h.HeartbeatsTotal += t.heartbeats.Load()
		h.TriggerSkipsTotal += t.skipped.Load()
	}

	names := make([]string, 0, len(byDriver))
	for name := range byDriver {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]core.TaskHealth, 0, len(names))
	for _, name := range names {
		out = append(out, *byDriver[name])
	}
	return out
}

func (s *scheduler) Pause() error {
	s.globalPaused.Store(true)
	slog.Info("scheduler paused globally")
	return nil
}

func (s *scheduler) Resume() error {
	s.globalPaused.Store(false)
	slog.Info("scheduler resumed globally")
	return nil
}

// RemoveDriverTasks cancels and removes all scheduler tasks belonging to
// the named driver: their contexts are cancelled and the entries removed
// from the tasks map so the task goroutines exit (PauseDriver only sets a
// flag and leaves the goroutines running).
func (s *scheduler) RemoveDriverTasks(driverName string) {
	cancelDriverTasks(s, driverName, true)
}

func cancelDriverTasks(s *scheduler, driverName string, forgetPause bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	for id, t := range s.tasks {
		if t.task.Driver == driverName {
			t.cancel()
			delete(s.tasks, id)
		}
	}
	if forgetPause {
		delete(s.paused, driverName)
	}
	s.mu.Unlock()
}

func (s *scheduler) PauseDriver(name string) error {
	s.mu.Lock()
	s.paused[name] = true
	s.mu.Unlock()
	slog.Info("driver paused", "driver", name)
	return nil
}

// ResumeDriver clears the driver's paused flag so its tasks resume at
// their next tick.
func (s *scheduler) ResumeDriver(name string) error {
	s.mu.Lock()
	delete(s.paused, name)
	s.mu.Unlock()
	slog.Info("driver resumed", "driver", name)
	return nil
}

// PausedDrivers returns the sorted names of currently-paused drivers.
func (s *scheduler) PausedDrivers() []string {
	s.mu.RLock()
	names := make([]string, 0, len(s.paused))
	for name, paused := range s.paused {
		if paused {
			names = append(names, name)
		}
	}
	s.mu.RUnlock()
	sort.Strings(names)
	return names
}

func (s *scheduler) runTask(ctx context.Context, runner *taskRunner) {
	defer s.wg.Done()

	task := runner.task
	interval := task.Interval
	if interval <= 0 {
		interval = core.DefaultTagInterval
	}
	// Delay ticker creation once; the first read still waits a full period.
	if !waitForPhase(ctx, runner.phase.delay) {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	// Auto-degrade: after this many consecutive error ticks, stretch the
	// interval to reduce load on a failing driver. When the driver
	// recovers, the ticker is reset to the original interval.
	const degradeAfterErrors = 5
	degradedInterval := max(interval*10, 10*time.Second)

	readTimeout := task.ReadTimeout
	if readTimeout <= 0 {
		readTimeout = interval
	}
	for {
		var tick time.Time
		select {
		case <-ctx.Done():
			return
		case tick = <-ticker.C:
		}

		if s.globalPaused.Load() {
			continue
		}

		s.mu.RLock()
		paused := s.paused[task.Driver]
		s.mu.RUnlock()
		if paused {
			continue
		}

		runner.timing = readTiming{tick: tick, start: time.Now(), budget: readTimeout}
		readCtx, readCancel := context.WithTimeout(ctx, readTimeout)
		runner.timing.ready = time.Now()

		values, plan, err := runner.readCycle(readCtx, s.readFunc)
		readCancel()
		if ctx.Err() != nil {
			return
		}

		latency := time.Since(runner.timing.start)
		s.logOverrunIfNeeded(runner, task, latency, interval)

		if err != nil {
			handleReadError(runner, task, err, interval, degradedInterval, degradeAfterErrors, s.errorThrottleWindow, ticker)
		} else if runner.inError {
			handleRecovery(runner, task, interval, ticker)
		}

		values = applyDeadbandFilter(runner, values)
		if len(values) > 0 || (plan != nil && len(plan.suppressed) > 0) {
			if !runner.phase.beforeDispatch(ctx, tick, interval, len(values)) {
				return
			}
			s.onData(task.Driver, values, plan, task.Priority)
		}
	}
}

// logOverrunIfNeeded warns when a read takes longer than the collection interval.
func (s *scheduler) logOverrunIfNeeded(runner *taskRunner, task core.ScheduleTask, latency, interval time.Duration) {
	if latency <= interval {
		return
	}
	runner.overrunCount++
	runner.healthMu.Lock()
	runner.overrunsTotal++
	runner.healthMu.Unlock()
	if time.Since(runner.lastOverrunLog) < s.errorThrottleWindow {
		return
	}
	slog.Warn("scheduler overrun",
		"task", task.ID,
		"latency", latency,
		"interval", interval,
		"tick_delay", runner.timing.start.Sub(runner.timing.tick),
		"context_setup", runner.timing.ready.Sub(runner.timing.start),
		"read_timeout", runner.timing.budget,
		"occurrences", runner.overrunCount,
	)
	runner.lastOverrunLog = time.Now()
	runner.overrunCount = 0
}

// handleReadError records the error, logs it (throttled), and auto-degrades
// the ticker if sustained errors reach the threshold.
func handleReadError(runner *taskRunner, task core.ScheduleTask, err error, interval, degradedInterval time.Duration, degradeAfterErrors int, errorThrottleWindow time.Duration, ticker *time.Ticker) {
	errMsg := err.Error()
	runner.errCount++
	runner.readFailuresTotal++
	now := time.Now()

	// Log immediately on first failure or when error message changes,
	// otherwise throttle to once per errorThrottleWindow.
	if !runner.inError || errMsg != runner.lastErrMsg || now.Sub(runner.lastErrLog) >= errorThrottleWindow {
		slog.Error("read failed",
			"task", task.ID,
			"driver", task.Driver,
			"error", err,
			"tick_delay", runner.timing.start.Sub(runner.timing.tick),
			"context_setup", runner.timing.ready.Sub(runner.timing.start),
			"read_timeout", runner.timing.budget,
			"repeated_count", runner.errCount,
			"read_failures_total", runner.readFailuresTotal,
		)
		runner.lastErrLog = now
		runner.lastErrMsg = errMsg
		runner.errCount = 0
	}
	runner.inError = true
	runner.healthMu.Lock()
	runner.consecutiveErrors++
	streak := runner.consecutiveErrors
	degrade := streak >= degradeAfterErrors && !runner.degraded
	if degrade {
		runner.degraded = true
	}
	runner.healthMu.Unlock()
	if degrade {
		ticker.Reset(degradedInterval)
		slog.Warn("scheduler auto-degrade: stretching interval due to sustained errors",
			"task", task.ID,
			"driver", task.Driver,
			"original_interval", interval,
			"degraded_interval", degradedInterval,
			"consecutive_errors", streak,
		)
	}
}

// handleRecovery logs the recovery and restores the original interval if degraded.
func handleRecovery(runner *taskRunner, task core.ScheduleTask, interval time.Duration, ticker *time.Ticker) {
	slog.Info("read recovered",
		"task", task.ID,
		"driver", task.Driver,
		"read_failures_total", runner.readFailuresTotal,
	)
	runner.inError = false
	runner.lastErrMsg = ""
	runner.errCount = 0
	runner.healthMu.Lock()
	runner.consecutiveErrors = 0
	wasDegraded := runner.degraded
	runner.degraded = false
	runner.healthMu.Unlock()
	if wasDegraded {
		ticker.Reset(interval)
		slog.Info("scheduler auto-degrade: restoring original interval",
			"task", task.ID,
			"driver", task.Driver,
			"interval", interval,
		)
	}
}

// applyDeadbandFilter skips values that haven't changed beyond the configured
// threshold since last report. A fresh slice is allocated so the filter never
// aliases the driver's returned slice.
//
// Bad or uncertain quality always passes through and never updates the
// baseline. Non-numeric values (bool, string, bytes) also bypass the
// deadband and never update the baseline: deadband only applies to
// numeric types.
func applyDeadbandFilter(runner *taskRunner, values []core.TagValue) []core.TagValue {
	if len(runner.task.DeadBands) == 0 {
		return values
	}
	// Lazily allocated so a runner built without AddTask (tests, embedded
	// callers) does not need to know about the heartbeat clock.
	if len(runner.task.EnforceIntervals) != 0 && runner.lastSent == nil {
		runner.lastSent = make(map[string]time.Time)
	}
	filtered := make([]core.TagValue, 0, len(values))
	for _, v := range values {
		threshold, ok := runner.task.DeadBands[v.Tag]
		if !ok || threshold <= 0 {
			filtered = append(filtered, v)
			continue
		}
		if v.Quality != core.QualityGood {
			filtered = append(filtered, v)
			continue
		}
		numVal, numeric := util.ToFloat64OK(v.Value)
		if !numeric {
			filtered = append(filtered, v)
			continue
		}
		lastVal, hasLast := runner.lastValues[v.Tag]
		if !hasLast || math.Abs(numVal-lastVal) >= threshold {
			filtered = append(filtered, v)
			runner.lastValues[v.Tag] = numVal
			if runner.task.EnforceIntervals[v.Tag] > 0 {
				runner.lastSent[v.Tag] = time.Now()
			}
			continue
		}
		// The value stayed inside the deadband. If the tag declares a
		// heartbeat period (enforce-interval), release one sample once
		// that period has elapsed since the last published one.
		if heartbeat, ok := runner.task.EnforceIntervals[v.Tag]; ok && heartbeat > 0 {
			if last, sent := runner.lastSent[v.Tag]; !sent || time.Since(last) >= heartbeat {
				filtered = append(filtered, v)
				runner.lastSent[v.Tag] = time.Now()
				runner.heartbeats.Add(1)
			}
		}
	}
	return filtered
}
