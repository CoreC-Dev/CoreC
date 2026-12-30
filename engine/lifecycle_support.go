package engine

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/CoreC-Dev/CoreC/common/trace"
	"github.com/CoreC-Dev/CoreC/core"
)

// lifecycleSupport groups the background collection and topology
// components: the tag-collection scheduler, the topology auto-discovery
// module, the derived-tag evaluator, and the scheduler tuning windows.
// Its read/data callbacks (readFromDriver/onDriverData) are the plumbing
// the scheduler invokes. CoreCEngine drives it from its lifecycle
// methods.
type lifecycleSupport struct {
	scheduler *scheduler

	// discovery handles topology auto-discovery via MQTT heartbeats.
	// nil when node config is not set (auto-discovery disabled).
	discovery *Discovery

	// derivedEvaluator periodically computes derived tags from the latest
	// cache and pushes results into the data bus. nil when no derived tags
	// are configured.
	derivedEvaluator *derivedTagEvaluator

	// errorThrottleWin is the time window within which repeated
	// error/overrun log messages from the scheduler are suppressed.
	errorThrottleWin time.Duration

	// defaultTagInterval is the fallback collection interval for tags
	// that do not specify their own interval.
	defaultTagInterval time.Duration

	// eng is the owning engine: the callbacks reach the driver registry,
	// data bus, stats counters, and shared lock through it; the starters
	// reach the lifecycle context and wait group.
	eng *CoreCEngine
}

// startScheduler creates the data bus and scheduler, then starts the
// scheduler goroutine.
func (l *lifecycleSupport) startScheduler(reserve int) error {
	l.eng.mu.Lock()
	l.eng.processing.dataBus = newPartitionedBus(l.eng.processing.dataBusSize, reserve)
	l.scheduler = NewScheduler(l.readFromDriver, l.onDriverData, l.errorThrottleWin)
	l.eng.mu.Unlock()

	if err := l.scheduler.Start(l.eng.runtime.ctx); err != nil {
		return fmt.Errorf("failed to start scheduler: %w", err)
	}
	return nil
}

// startDerivedTags compiles and launches the derived tag evaluator. The
// evaluator reads the latest cache and pushes computed points into the data
// bus. Each derived tag runs in its own goroutine, tracked by the
// evaluator's own wait group (hot-reload support).
func (l *lifecycleSupport) startDerivedTags(config *core.Config) error {
	if err := validateDerivedTags(config.DerivedTags); err != nil {
		return fmt.Errorf("derived tags config: %w", err)
	}
	ev, err := newDerivedTagEvaluator(config.DerivedTags, l.eng.processing.cache, l.eng.processing.dataBus)
	if err != nil {
		return fmt.Errorf("derived tags: %w", err)
	}
	l.swapDerivedEvaluator(ev)
	ev.start(l.eng.runtime.ctx)
	slog.Info("derived tag evaluator started", "count", len(config.DerivedTags))
	return nil
}

// applyDerivedTags hot-swaps the derived tag set on a config reload.
// The new set is validated and compiled BEFORE the old evaluator is
// stopped, so a broken expression keeps the previous tags running
// (fail-safe swap); the old goroutines are joined before the new ones
// start, so exactly one evaluator is live at any moment.
func (l *lifecycleSupport) applyDerivedTags(configs []core.DerivedTagConfig) error {
	if l.eng.runtime.ctx == nil {
		return fmt.Errorf("engine not started: derived tags can only be applied to a running engine")
	}
	if err := validateDerivedTags(configs); err != nil {
		return fmt.Errorf("derived tags config: %w", err)
	}
	ev, err := newDerivedTagEvaluator(configs, l.eng.processing.cache, l.eng.processing.dataBus)
	if err != nil {
		return fmt.Errorf("derived tags: %w", err)
	}
	old := l.swapDerivedEvaluator(ev)
	if old != nil {
		old.stop()
	}
	ev.start(l.eng.runtime.ctx)
	slog.Info("derived tags applied", "count", len(configs))
	return nil
}

// swapDerivedEvaluator atomically installs the given evaluator (may be
// nil to detach the current one, e.g. at engine shutdown) and returns
// the previously active evaluator so the caller can stop it outside
// any engine lock.
func (l *lifecycleSupport) swapDerivedEvaluator(ev *derivedTagEvaluator) *derivedTagEvaluator {
	l.eng.mu.Lock()
	old := l.derivedEvaluator
	l.derivedEvaluator = ev
	l.eng.mu.Unlock()
	return old
}

// startDiscovery launches the topology auto-discovery module if node config
// is present. It collects the broker URLs from MQTT transports and derives
// the publish endpoint (subscription pattern) from each transport's topic-template.
func (l *lifecycleSupport) startDiscovery(config *core.Config) {
	if config.Node.ID == "" {
		return // auto-discovery disabled
	}

	// Collect broker endpoints from MQTT transports.
	brokerMap := make(map[string]*brokerEndpoint) // deduplicate by broker URL
	for _, tc := range config.Transports {
		if tc.Type != "mqtt" {
			continue
		}
		broker, ok := tc.Settings["broker"].(string)
		if !ok || broker == "" {
			continue
		}

		be, exists := brokerMap[broker]
		if !exists {
			be = &brokerEndpoint{Broker: broker}
			brokerMap[broker] = be
		}

		// If this transport has a topic-template (explicit or auto-filled),
		// it's an outbound transport — advertise a publish endpoint.
		if topicTpl, ok := tc.Settings["topic-template"].(string); ok && topicTpl != "" {
			be.Publish = &endpoint{
				Type:  "mqtt",
				Topic: topicTemplateToSubscriptionPattern(topicTpl),
			}
		}
	}

	if len(brokerMap) == 0 {
		slog.Warn("discovery: node config set but no MQTT transports found, auto-discovery disabled",
			"node", config.Node.ID)
		return
	}

	brokers := make([]brokerEndpoint, 0, len(brokerMap))
	for _, be := range brokerMap {
		brokers = append(brokers, *be)
	}

	l.discovery = NewDiscovery(config.Node, brokers, l.eng.AddTransport)
	if err := l.discovery.Start(l.eng.runtime.ctx); err != nil {
		slog.Error("failed to start discovery, continuing without auto-discovery", "error", err)
		l.discovery = nil
	}
}

// readFromDriver is the scheduler's read callback: it resolves the driver
// from the registry and reads the requested tags, observing read latency.
func (l *lifecycleSupport) readFromDriver(ctx context.Context, driver string, tags []string) ([]core.TagValue, error) {
	ctx, span := trace.Start(ctx, "engine.readFromDriver")
	defer span.End()
	span.SetAttr("driver", driver)
	span.SetAttr("tag_count", len(tags))

	l.eng.mu.RLock()
	d, ok := l.eng.driverReg.drivers[driver]
	l.eng.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("driver not found: %s", driver)
	}
	if err := readBudgetError(ctx, "before driver I/O"); err != nil {
		return nil, err
	}
	start := time.Now()
	values, err := d.Read(ctx, tags)
	// Observe read latency in both the global aggregate histogram and
	// the per-driver labeled histogram.
	l.eng.stats.labeled.observeRead(driver, time.Since(start))
	return values, err
}

// onDriverData is the scheduler's data callback: it enriches each value
// with its tag group and pushes it into the data bus (high-priority
// channel for fast-interval tasks).
func (l *lifecycleSupport) onDriverData(driver string, values []core.TagValue, plan *triggerPlan, priority int) {
	// Enrich DataPoint.Group from the TagConfig.Group captured in AddDriver.
	// TagValue only carries the tag name, so the group must be looked up by
	// (driver, tag). We read the per-driver map once under RLock to avoid
	// per-point lock churn.
	//
	// DriverConfig and TagConfig have no Device field, so DataPoint.Device
	// is left empty here.
	l.eng.mu.RLock()
	tags := l.eng.driverReg.tagIndexes[driver]
	l.eng.mu.RUnlock()

	// Route to the high-priority channel when the task's priority is > 0
	// (fast-interval tasks). Dedicated high-priority workers process this
	// channel so a burst of low-frequency bulk reads cannot delay
	// high-frequency collection.
	highPriority := priority > 0

	// Suppressed detail points (trigger gating): republish the cached
	// last-known-good value as quality-uncertain. A point that was
	// suppressed but never collected has nothing to republish and stays
	// absent.
	if plan != nil {
		for _, tag := range plan.suppressed {
			last, ok := plan.lastReported(l.eng.processing.cache, driver, tag)
			if !ok {
				continue
			}
			v := core.TagValue{
				Tag:       tag,
				Value:     last.value,
				Type:      last.typ,
				Quality:   core.QualityUncertain,
				Timestamp: time.Now(),
			}
			l.eng.stats.recordRead(1)
			point := core.DataPoint{
				Driver:    driver,
				Tag:       v.Tag,
				Value:     v.Value,
				Type:      v.Type,
				Quality:   v.Quality,
				Timestamp: v.Timestamp,
			}
			point.Group = tags.group(v.Tag)
			if highPriority {
				l.eng.processing.dataBus.PushHighPriority(point)
			} else {
				l.eng.processing.dataBus.Push(point)
			}
		}
	}

	l.eng.stats.recordRead(len(values))
	for _, v := range values {
		point := core.DataPoint{
			Driver:    driver,
			Tag:       v.Tag,
			Value:     v.Value,
			Type:      v.Type,
			Quality:   v.Quality,
			Timestamp: v.Timestamp,
		}
		point.Group = tags.group(v.Tag)

		if highPriority {
			l.eng.processing.dataBus.PushHighPriority(point)
		} else {
			l.eng.processing.dataBus.Push(point)
		}
	}
}

// applyConfig covers the lifecycle role's timing knobs. Zero/unset
// values keep the defaults.
func (l *lifecycleSupport) applyConfig(cfg *core.EngineConfig) {
	if d, err := time.ParseDuration(cfg.ErrorThrottleWindow); err == nil && d > 0 {
		l.errorThrottleWin = d
	}
	if d, err := time.ParseDuration(cfg.DefaultTagInterval); err == nil && d > 0 {
		l.defaultTagInterval = d
	}
}
