package route

import (
	"math"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

func (b *snapshotBuilder) collectRules() {
	if !b.req.include["rules"] {
		return
	}
	eng := b.eng
	if eng == nil {
		b.gap("rules", "engine is unavailable")
		return
	}
	stats := eng.GetRuleStats()
	for i := range stats {
		stat := &stats[i]
		// Names, match expressions and targets are caller-authored strings and
		// can contain arbitrary values. The snapshot includes only bounded
		// operational counters and a synthetic index subject.
		relation := ""
		if b.req.transport != "" {
			targeted := slices.Contains(stat.Targets, b.req.transport) || len(stat.Targets) == 0 && stat.Target == b.req.transport
			if stat.Action == "drop" || !targeted {
				continue
			}
			relation = "rule_target"
		}
		if !b.addBounded("rules", "rule-"+strconv.Itoa(stat.Index), relation, map[string]any{
			"index":       stat.Index,
			"priority":    stat.Priority,
			"disabled":    stat.Disabled,
			"hit_count":   stat.HitCount,
			"miss_count":  stat.MissCount,
			"eval_errors": stat.EvalErrors,
		}) {
			break
		}
	}
}

func (b *snapshotBuilder) collectLatency() {
	if !b.req.include["latency"] {
		return
	}
	provider, ok := b.eng.(core.LatencyProvider)
	if !ok {
		b.gap("latency", "engine does not implement LatencyProvider")
		return
	}
	read, readTruncated := boundedLatencySnapshot(provider.ReadLatencyHistogram())
	publish, publishTruncated := boundedLatencySnapshot(provider.PublishLatencyHistogram())
	if readTruncated || publishTruncated {
		b.truncate("latency: histogram data was bounded or contained invalid values")
	}
	values := make(map[string]any, len(read)+len(publish))
	for key, value := range read {
		values["read_"+key] = value
	}
	for key, value := range publish {
		values["publish_"+key] = value
	}
	b.add("latency", "", values)
}

func (b *snapshotBuilder) collectDataAge() {
	if !b.req.include["data_age"] {
		return
	}
	provider, ok := b.eng.(core.DataAgeProvider)
	if !ok {
		b.gap("data_age", "engine does not implement DataAgeProvider")
		return
	}
	values, truncated := boundedLatencySnapshot(provider.DataAgeHistogram())
	if truncated {
		b.truncate("data_age: histogram data was bounded or contained invalid values")
	}
	b.add("data_age", "", values)
}

func (b *snapshotBuilder) collectLogs() {
	if b.req.include["logs"] {
		// The log package exposes a live subscription, not a retained bounded
		// history; a snapshot must not claim to contain historical log rows.
		b.gap("logs", "log events provide a live stream but no retained historical snapshot")
	}
}

const maxDiagnosticHistogramBuckets = 32

func boundedLatencySnapshot(snapshot core.LatencySnapshot) (map[string]any, bool) {
	limit := min(len(snapshot.Buckets), len(snapshot.Counts), maxDiagnosticHistogramBuckets)
	buckets := make([]float64, 0, limit)
	counts := make([]uint64, 0, limit)
	truncated := len(snapshot.Buckets) != len(snapshot.Counts) || len(snapshot.Buckets) > limit
	for i := range limit {
		bucket := snapshot.Buckets[i]
		if math.IsNaN(bucket) || math.IsInf(bucket, 0) {
			truncated = true
			continue
		}
		buckets = append(buckets, bucket)
		counts = append(counts, snapshot.Counts[i])
	}
	var sum any = snapshot.Sum
	if math.IsNaN(snapshot.Sum) || math.IsInf(snapshot.Sum, 0) {
		sum = nil
		truncated = true
	}
	return map[string]any{
		"bucket_upper_seconds": buckets,
		"cumulative_counts":    counts,
		"sum_seconds":          sum,
		"count":                snapshot.Count,
	}, truncated
}

func (b *snapshotBuilder) collectScheduler() {
	if !b.req.include["scheduler_health"] {
		return
	}
	provider, ok := b.eng.(core.SchedulerHealthProvider)
	if !ok {
		b.gap("scheduler_health", "engine does not implement SchedulerHealthProvider")
		return
	}
	for _, h := range provider.SchedulerHealth() {
		if b.req.driver != "" && h.Driver != b.req.driver {
			continue
		}
		if !b.add("scheduler_health", h.Driver, map[string]any{
			"degraded":           h.Degraded,
			"consecutive_errors": h.ConsecutiveErrors,
			"overruns_total":     h.OverrunsTotal,
			"heartbeats_total":   h.HeartbeatsTotal,
			"trigger_skips":      h.TriggerSkipsTotal,
		}) {
			break
		}
	}
}

func (b *snapshotBuilder) collectTagValues() {
	if !b.req.include["tag_value"] {
		return
	}
	provider, complete := b.eng.(core.PointSnapshotProvider)
	b.snap.TagValuesComplete = &complete
	if b.eng == nil {
		b.gap("tag_value", "engine unavailable")
		return
	}
	threshold := b.eng.StaleThreshold()
	var points []core.DataPoint
	if exact, ok := provider.(core.TagSnapshotProvider); ok && b.req.tag != "" {
		points = exact.LatestTagPoints(b.req.driver, b.req.tag)
	} else if complete {
		points = provider.LatestPoints(b.req.driver)
		if b.req.tag != "" {
			matches := points[:0]
			for i := range points {
				if points[i].Tag == b.req.tag {
					matches = append(matches, points[i])
				}
			}
			points = matches
		}
	} else {
		b.gap("tag_value", "legacy name-indexed cache: device coverage unknown")
		for _, driver := range b.selectedDrivers() {
			values := b.eng.LatestValues(driver)
			for name := range values {
				if b.req.tag != "" && name != b.req.tag {
					continue
				}
				p := values[name]
				p.Driver = driver
				p.Tag = name
				points = append(points, p)
			}
		}
	}
	sort.Slice(points, func(i, j int) bool {
		a, c := &points[i], &points[j]
		if a.Driver != c.Driver {
			return a.Driver < c.Driver
		}
		if a.Device != c.Device {
			return a.Device < c.Device
		}
		return a.Tag < c.Tag
	})
	for i := range points {
		if !b.recordPoint(&points[i], threshold) {
			complete = false
			break
		}
	}
	if b.req.tag != "" && b.counts["tag_value"] == 0 {
		b.gap("tag_value", "no sample for requested tag")
	}
}

func (b *snapshotBuilder) collectAlerts() {
	if !b.req.include["alerts"] {
		return
	}
	provider, ok := b.eng.(core.AlertProvider)
	if !ok {
		b.gap("alerts", "engine does not implement AlertProvider")
		return
	}
	active := make(map[string]bool)
	activeAlerts := provider.ActiveAlerts()
	for i := range activeAlerts {
		a := &activeAlerts[i]
		if b.req.driver != "" && a.Driver != b.req.driver {
			continue
		}
		if b.req.tag != "" && a.Tag != b.req.tag {
			continue
		}
		active[a.Key] = true
		if !b.add("alerts", a.Key, map[string]any{
			"rule":           a.Rule,
			"driver":         a.Driver,
			"tag":            a.Tag,
			"value":          diagnosticValue(a.Value),
			"value_redacted": !publicDiagnosticValue(a.Value),
			"quality":        a.Quality.String(),
			"first_fired":    a.FirstFired,
			"last_fired":     a.LastFired,
			"count":          a.Count,
			"acked":          a.Acked,
			"active":         true,
		}) {
			break
		}
	}
	// Bounded history: newest-first from the engine, then the request's window.
	alertEvents := provider.AlertHistory()
	for i := range alertEvents {
		ev := &alertEvents[i]
		if !b.inWindow(ev.At) {
			continue
		}
		if b.req.driver != "" && ev.Alert.Driver != b.req.driver {
			continue
		}
		if b.req.tag != "" && ev.Alert.Tag != b.req.tag {
			continue
		}
		if !b.add("alerts", ev.Alert.Key, map[string]any{
			"event":      string(ev.Type),
			"rule":       ev.Alert.Rule,
			"driver":     ev.Alert.Driver,
			"tag":        ev.Alert.Tag,
			"at":         ev.At,
			"count":      ev.Alert.Count,
			"acked":      ev.Alert.Acked,
			"active":     false,
			"active_now": active[ev.Alert.Key],
		}) {
			break
		}
	}
}

func (b *snapshotBuilder) collectDeadLetters() {
	if !b.req.include["dead_letters"] {
		return
	}
	var entries []core.DeadLetterEntry
	if sp, ok := b.eng.(core.StatsProvider); ok {
		entries = append(entries, sp.DeadLetterEntries()...)
	} else {
		b.gap("dead_letters", "engine does not implement StatsProvider")
		return
	}
	if ip, ok := b.eng.(core.IngressDeadLetterProvider); ok {
		entries = append(entries, ip.IngressDeadLetters()...)
	}
	for i := range entries {
		e := &entries[i]
		if b.req.driver != "" && e.Command.Driver != b.req.driver {
			continue
		}
		if b.req.tag != "" && e.Command.Tag != b.req.tag {
			continue
		}
		if b.req.transport != "" && e.Transport != b.req.transport {
			continue
		}
		if !b.inWindow(e.FailedAt) {
			continue
		}
		if !b.add("dead_letters", e.Command.Driver+"/"+e.Command.Tag, map[string]any{
			"driver":         e.Command.Driver,
			"tag":            e.Command.Tag,
			"value":          diagnosticValue(e.Command.Value),
			"value_redacted": !publicDiagnosticValue(e.Command.Value),
			"has_error":      e.Error != "",
			"failed_at":      e.FailedAt,
			"attempts":       e.Attempts,
			"transport":      e.Transport,
		}) {
			break
		}
	}
}

func (b *snapshotBuilder) collectWriteHistory() {
	if !b.req.include["write_history"] {
		return
	}
	auditor, ok := b.eng.(core.WriteAuditor)
	if !ok {
		b.gap("write_history", "engine does not implement WriteAuditor")
		return
	}
	history := auditor.WriteHistory()
	for i := range history {
		e := &history[i]
		if b.req.driver != "" && e.Driver != b.req.driver {
			continue
		}
		if b.req.tag != "" && e.Tag != b.req.tag {
			continue
		}
		if !b.inWindow(e.Timestamp) {
			continue
		}
		if !b.add("write_history", e.Driver+"/"+e.Tag, map[string]any{
			"driver":         e.Driver,
			"tag":            e.Tag,
			"value":          diagnosticValue(e.Value),
			"value_redacted": !publicDiagnosticValue(e.Value),
			"type":           e.Type.String(),
			"device":         e.Device, "request_id": e.RequestID, "outcome_unknown": e.OutcomeUnknown,
			"success":   e.Success,
			"has_error": e.Error != "",
			"timestamp": e.Timestamp,
			"source":    e.Source,
			"raw":       e.Raw,
		}) {
			break
		}
	}
}

// selectedDrivers returns the drivers to read tag values for: the requested
// one, or every driver the engine reports.
func (b *snapshotBuilder) selectedDrivers() []string {
	if b.req.driver != "" {
		return []string{b.req.driver}
	}
	sp, ok := b.eng.(core.StatsProvider)
	if !ok {
		return nil
	}
	return sortedKeys(sp.Stats().DriverStats)
}

func (b *snapshotBuilder) inWindow(at time.Time) bool {
	if b.req.since != nil && at.Before(*b.req.since) {
		return false
	}
	if b.req.until != nil && at.After(*b.req.until) {
		return false
	}
	return true
}
