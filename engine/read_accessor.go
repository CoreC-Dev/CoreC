package engine

import (
	"context"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

// readAccessor groups the synchronous data-access API: on-demand tag
// reads (ReadTag), cached latest values (LatestValues), and the cached
// staleness threshold (StaleThreshold). CoreCEngine keeps thin
// forwarders to this role so
// the core.DataAccessor and core.StatsProvider method sets are
// unchanged.
type readAccessor struct {
	// staleThreshold is stored as nanoseconds in an atomic so that
	// StaleThreshold() can be read lock-free while applyEngineConfig
	// writes it during Reload/Start without a data race.
	staleThreshold atomic.Int64 // nanoseconds; 0 = disabled

	// eng is the owning engine: ReadTag reaches the driver registry and
	// the shared lock through it; LatestValues reaches the latest cache.
	eng *CoreCEngine
}

// ReadTag reads a single tag value synchronously from its driver.
func (a *readAccessor) ReadTag(ctx context.Context, driver, tag string) (*core.TagValue, error) {
	a.eng.mu.RLock()
	d, ok := a.eng.driverReg.drivers[driver]
	a.eng.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("driver not found: %s", driver)
	}

	values, err := d.Read(ctx, []string{tag})
	if err != nil {
		return nil, err
	}
	if len(values) == 0 {
		return nil, fmt.Errorf("no value returned for tag: %s", tag)
	}
	return &values[0], nil
}

// LatestValues returns the cached latest values for one driver, or for
// every driver when driver is empty (this backs the GET /tags endpoint).
func (a *readAccessor) LatestValues(driver string) map[string]core.DataPoint {
	if driver == "" {
		// Aggregate every driver; this backs the GET /tags endpoint.
		return a.eng.processing.cache.GetAll()
	}
	return a.eng.processing.cache.GetByDriver(driver)
}

func (a *readAccessor) LatestPoints(driver string) []core.DataPoint {
	return a.eng.processing.cache.latestPoints(driver)
}

// StaleThreshold returns the configured staleness threshold for cached
// values (0 if disabled).
func (a *readAccessor) StaleThreshold() time.Duration {
	// Read atomically: this is called from HTTP handlers concurrently
	// with applyEngineConfig writes during Reload/Start.
	return time.Duration(a.staleThreshold.Load())
}

// SetStaleThreshold applies a runtime staleness-threshold change
// (core.StaleThresholdPatcher): the atomic keeps the API
// read path lock-free; d <= 0 disables the annotation.
func (r *readAccessor) SetStaleThreshold(d time.Duration) {
	if d <= 0 {
		d = 0
	}
	r.staleThreshold.Store(int64(d))
	slog.Info("stale threshold patched", "threshold", d)
}

// applyConfig covers the read accessor's staleness threshold. Zero/unset
// keeps the default.
func (r *readAccessor) applyConfig(cfg *core.EngineConfig) {
	if d, err := time.ParseDuration(cfg.StaleThreshold); err == nil && d > 0 {
		r.staleThreshold.Store(int64(d))
	}
}

func (e *CoreCEngine) ReadTag(ctx context.Context, driver, tag string) (*core.TagValue, error) {
	return e.reads.ReadTag(ctx, driver, tag)
}

func (e *CoreCEngine) LatestValues(driver string) map[string]core.DataPoint {
	return e.reads.LatestValues(driver)
}

func (e *CoreCEngine) LatestPoints(driver string) []core.DataPoint {
	return e.reads.LatestPoints(driver)
}

func (e *CoreCEngine) LatestTagPoints(driver, tag string) []core.DataPoint {
	return e.processing.cache.latestTagPoints(driver, tag)
}

func (e *CoreCEngine) StaleThreshold() time.Duration {
	return e.reads.StaleThreshold()
}
