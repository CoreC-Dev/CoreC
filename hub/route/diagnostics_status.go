package route

import (
	"slices"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

func (b *snapshotBuilder) collectStatuses() {
	if b.eng == nil {
		for _, k := range []string{"driver_status", "transport_status", "engine_stats"} {
			if b.req.include[k] {
				b.gap(k, "engine unavailable")
			}
		}
		return
	}
	if !b.req.include["driver_status"] && !b.req.include["transport_status"] && !b.req.include["engine_stats"] {
		return
	}
	stats := b.eng.Stats()
	b.stats = &stats
	if b.req.include["driver_status"] && (b.req.driver != "" || !b.req.filtered()) {
		b.driverStatuses()
	}
	if b.req.include["transport_status"] && (b.req.transport != "" || !b.req.filtered()) {
		b.transportStatuses()
	}
}

func (b *snapshotBuilder) driverStatuses() {
	var paused []string
	provider, known := b.eng.(interface{ PausedDrivers() []string })
	if known {
		paused = provider.PausedDrivers()
	} else {
		b.gap("driver_status", "collection pause state unavailable")
	}
	for _, name := range sortedKeys(b.stats.DriverStats) {
		if b.req.driver != "" && name != b.req.driver {
			continue
		}
		d := b.stats.DriverStats[name]
		values := map[string]any{"type": d.Type, "state": d.State.String(), "last_read": d.LastRead, "has_error": d.LastError != "", "tag_count": d.TagCount, "read_count": d.ReadCount, "error_count": d.ErrorCount, "reconnect_count": d.ReconnectCount}
		if known {
			values["paused"] = slices.Contains(paused, name)
		}
		if !b.add("driver_status", name, values) {
			break
		}
	}
	if b.req.driver != "" && b.counts["driver_status"] == 0 {
		b.gap("driver_status", "no status for the requested driver")
	}
}

func (b *snapshotBuilder) transportStatuses() {
	for _, name := range sortedKeys(b.stats.TransportStats) {
		if b.req.transport != "" && name != b.req.transport {
			continue
		}
		t := b.stats.TransportStats[name]
		v := map[string]any{"type": t.Type, "state": t.State.String(), "published": t.Published, "failed": t.Failed, "received": t.Received, "last_publish": t.LastPublish, "queue_size": t.QueueSize, "dropped_commands": t.DroppedCommands}
		if t.Delivery != nil {
			v["delivery"] = b.deliveryEvidence(t.Delivery)
		}
		if !b.add("transport_status", name, v) {
			break
		}
	}
	if b.req.transport != "" && b.counts["transport_status"] == 0 {
		b.gap("transport_status", "no status for the requested transport")
	}
}

func (b *snapshotBuilder) collectEngineStats() {
	if !b.req.include["engine_stats"] || b.stats == nil {
		return
	}
	s := b.stats
	b.add("engine_stats", "", map[string]any{"status": string(s.Status), "uptime_sec": int64(s.Uptime.Seconds()), "drivers": s.Drivers, "transports": s.Transports, "rules": s.Rules, "total_read": s.TotalRead, "total_publish": s.TotalPublish, "total_errors": s.TotalErrors, "total_dropped": s.TotalDropped, "points_per_sec": s.PointsPerSec})
}

func (b *snapshotBuilder) recordPoint(dp *core.DataPoint, threshold time.Duration) bool {
	if !b.req.matchesPoint(dp.Driver, dp.Tag) {
		return true
	}
	v := map[string]any{"driver": dp.Driver, "device": dp.Device, "tag": dp.Tag, "value": diagnosticValue(dp.Value), "value_redacted": !publicDiagnosticValue(dp.Value), "type": dp.Type.String(), "quality": dp.Quality.String(), "timestamp": dp.Timestamp}
	if !dp.Timestamp.IsZero() {
		age := b.snap.CapturedAt.Sub(dp.Timestamp)
		v["age_sec"] = age.Seconds()
		if dp.IsStale || threshold > 0 {
			v["stale"] = dp.IsStale || age > threshold
		}
	}
	return b.add("tag_value", dp.Driver+"/"+dp.Tag, v)
}
