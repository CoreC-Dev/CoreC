package engine

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

const deliveryHistorySize = 16

// A route lives as long as its primary registration. A retiring batcher
// retains its own counters and fallback name even during replacement.
type deliveryRoute struct {
	manager *transportManager
	primary string

	mu       sync.Mutex
	degraded bool
	stats    core.DeliveryStats
}

func (m *transportManager) newRoute(cfg core.TransportConfig) *deliveryRoute {
	return &deliveryRoute{
		manager: m, primary: cfg.Name,
		stats: core.DeliveryStats{Since: time.Now(), Fallback: cfg.Fallback},
	}
}

func (d *deliveryRoute) snapshot() *core.DeliveryStats {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.stats
	s.Events = slices.Clone(s.Events)
	return &s
}

func (d *deliveryRoute) enqueued() {
	if d != nil {
		d.mu.Lock()
		d.stats.Enqueued++
		d.mu.Unlock()
	}
}

// Called under d.mu. A run of the same outcome carries its last timestamp.
func (d *deliveryRoute) event(kind string, points int) {
	events := d.stats.Events
	if n := len(events); n > 0 && events[n-1].Kind == kind {
		events[n-1].Points += uint64(points)
		events[n-1].At = time.Now()
		return
	}
	if len(events) == deliveryHistorySize {
		copy(events, events[1:])
		events = events[:len(events)-1]
	}
	events = append(events, core.DeliveryEvent{At: time.Now(), Kind: kind, Points: uint64(points)})
	d.stats.Events = events
}

func (d *deliveryRoute) record(kind string, n int) {
	if d == nil || n <= 0 {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	switch kind {
	case core.DeliveryBuffered:
		d.stats.Buffered += uint64(n)
	case core.DeliveryDropped:
		d.stats.Dropped += uint64(n)
	case core.DeliveryReplayed:
		d.stats.Replayed += uint64(n)
	case core.DeliveryFallbackDelivered:
		d.stats.FallbackDelivered += uint64(n)
	}
	d.event(kind, n)
}

// finish marks the primary outcome after retries and returns only points
// still unconfirmed after one direct fallback attempt. Never enqueue on a
// secondary batcher: acceptance is not delivery and would change disk owner.
func (d *deliveryRoute) finish(ctx context.Context, delivered int, pending []core.DataPoint) []core.DataPoint {
	if d == nil {
		return pending
	}
	d.mu.Lock()
	d.stats.Primary += uint64(delivered)
	if failed := len(pending) > 0; failed != d.degraded {
		d.degraded = failed
		if failed {
			d.event(core.DeliveryPrimaryFailed, len(pending))
		} else {
			d.event(core.DeliveryPrimaryRecovered, delivered)
		}
	}
	fallback := d.stats.Fallback
	d.mu.Unlock()
	if len(pending) == 0 {
		return nil
	}
	s := d.manager.eng.stats
	s.totalErrors.Add(1)
	if fallback == "" || ctx.Err() != nil {
		return pending
	}
	// Resolve on failure, not registration: the backup may start later or
	// be replaced. GetTransport releases the engine lock before any I/O.
	backup, ok := d.manager.GetTransport(fallback)
	if !ok || fallback == d.primary {
		d.record(core.DeliveryFallbackFailed, len(pending))
		slog.Warn("fallback unavailable", "primary", d.primary, "fallback", fallback)
		return pending
	}
	d.mu.Lock()
	d.stats.FallbackAttempted += uint64(len(pending))
	d.mu.Unlock()
	start := time.Now()
	for i := range pending {
		s.labeled.observeAge(fallback, start.Sub(pending[i].Timestamp))
	}
	attempt, cancel := context.WithTimeout(ctx, defaultPublishTimeout)
	err := backup.PublishBatch(attempt, pending)
	cancel()
	s.labeled.observePublish(fallback, time.Since(start))
	remaining := failedPoints(pending, err)
	d.record(core.DeliveryFallbackDelivered, len(pending)-len(remaining))
	if len(remaining) > 0 {
		s.totalErrors.Add(1)
		d.record(core.DeliveryFallbackFailed, len(remaining))
		slog.Warn("fallback publish failed", "primary", d.primary, "fallback", fallback, "points", len(remaining), "error", err)
	}
	return remaining
}
