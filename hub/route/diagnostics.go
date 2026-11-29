package route

import (
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

// diagnosticsSnapshotSchemaVersion identifies the snapshot payload shape.
const diagnosticsSnapshotSchemaVersion = "1"

const (
	// Bounds on one snapshot. They keep a model's input predictable and make
	// "there is more" an explicit fact (truncated) instead of a silent cut.
	defaultEvidenceLimit = 50
	maxEvidenceLimit     = 200
	maxSnapshotEvidence  = 400
)

// diagnosticsSnapshot is the bounded, secret-free evidence bundle a diagnosis
// is built from. Every entry carries an id the reader can cite.
type diagnosticsSnapshot struct {
	SchemaVersion string             `json:"schema_version"`
	CapturedAt    time.Time          `json:"captured_at"`
	Window        *snapshotWindow    `json:"window,omitempty"`
	Subjects      []snapshotSubject  `json:"subjects"`
	Evidence      []snapshotEvidence `json:"evidence"`
	Unavailable   []snapshotGap      `json:"unavailable"`
	Truncated     bool               `json:"truncated"`
	TruncatedNote string             `json:"truncated_note,omitempty"`
}

type snapshotWindow struct {
	Since *time.Time `json:"since,omitempty"`
	Until *time.Time `json:"until,omitempty"`
}

type snapshotSubject struct {
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	State string `json:"state,omitempty"`
}

// snapshotEvidence is one observation. Values is deliberately generic: the
// caller decides which evidence kinds it can interpret, and a new kind does not
// change this envelope.
type snapshotEvidence struct {
	ID         string         `json:"id"`
	Kind       string         `json:"kind"`
	Subject    string         `json:"subject,omitempty"`
	CapturedAt time.Time      `json:"captured_at"`
	Values     map[string]any `json:"values"`
	Truncated  bool           `json:"truncated,omitempty"`
}

// snapshotGap records a piece of evidence that could not be collected, so a
// reader never has to guess whether "missing" means "absent" or "unavailable".
type snapshotGap struct {
	Kind   string `json:"kind"`
	Reason string `json:"reason"`
}

// snapshotRequest is the parsed query.
type snapshotRequest struct {
	driver    string
	transport string
	tag       string
	since     *time.Time
	until     *time.Time
	include   map[string]bool
	limit     int
}

var snapshotKinds = []string{
	"driver_status",
	"transport_status",
	"engine_stats",
	"scheduler_health",
	"tag_value",
	"alerts",
	"dead_letters",
	"write_history",
}

// getDiagnosticsSnapshot serves GET /diagnostics/snapshot. It composes the
// engine's read-only roles into one bounded bundle; a role the engine does not
// implement is reported in unavailable rather than failing the request.
func getDiagnosticsSnapshot(w http.ResponseWriter, r *http.Request) {
	req, err := parseSnapshotRequest(r)
	if err != nil {
		renderError(w, r, http.StatusBadRequest, err.Error())
		return
	}

	snap := diagnosticsSnapshot{
		SchemaVersion: diagnosticsSnapshotSchemaVersion,
		CapturedAt:    time.Now().UTC(),
		Subjects:      []snapshotSubject{},
		Evidence:      []snapshotEvidence{},
		Unavailable:   []snapshotGap{},
	}
	if req.since != nil || req.until != nil {
		snap.Window = &snapshotWindow{Since: req.since, Until: req.until}
	}

	b := &snapshotBuilder{req: req, snap: &snap}
	b.collect()
	render(w, r, http.StatusOK, snap)
}

func parseSnapshotRequest(r *http.Request) (snapshotRequest, error) {
	q := r.URL.Query()
	req := snapshotRequest{
		driver:    strings.TrimSpace(q.Get("driver")),
		transport: strings.TrimSpace(q.Get("transport")),
		tag:       strings.TrimSpace(q.Get("tag")),
		include:   map[string]bool{},
		limit:     defaultEvidenceLimit,
	}

	var err error
	if raw := strings.TrimSpace(q.Get("since")); raw != "" {
		if req.since, err = parseSnapshotTime(raw); err != nil {
			return req, err
		}
	}
	if raw := strings.TrimSpace(q.Get("until")); raw != "" {
		if req.until, err = parseSnapshotTime(raw); err != nil {
			return req, err
		}
	}
	if req.since != nil && req.until != nil && req.until.Before(*req.since) {
		return req, errBadWindow
	}

	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		n, convErr := strconv.Atoi(raw)
		if convErr != nil || n <= 0 {
			return req, errBadLimit
		}
		req.limit = min(n, maxEvidenceLimit)
	}

	if raw := strings.TrimSpace(q.Get("include")); raw != "" {
		for kind := range strings.SplitSeq(raw, ",") {
			kind = strings.TrimSpace(kind)
			if kind == "" {
				continue
			}
			if !knownSnapshotKind(kind) {
				return req, unknownSnapshotKindError(kind)
			}
			req.include[kind] = true
		}
	} else {
		for _, kind := range snapshotKinds {
			req.include[kind] = true
		}
	}
	return req, nil
}

func parseSnapshotTime(raw string) (*time.Time, error) {
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return nil, badSnapshotTimeError(raw)
	}
	utc := t.UTC()
	return &utc, nil
}

func knownSnapshotKind(kind string) bool {
	return slices.Contains(snapshotKinds, kind)
}

// snapshotBuilder keeps the collection logic out of the handler and applies
// the size bounds in one place.
type snapshotBuilder struct {
	req     snapshotRequest
	snap    *diagnosticsSnapshot
	added   int
	dropped int
}

func (b *snapshotBuilder) collect() {
	b.collectStatuses()
	b.collectScheduler()
	b.collectTagValues()
	b.collectAlerts()
	b.collectDeadLetters()
	b.collectWriteHistory()

	if b.dropped > 0 {
		b.snap.Truncated = true
		b.snap.TruncatedNote = "evidence capped at " + strconv.Itoa(maxSnapshotEvidence) +
			" entries; narrow by driver, tag or window"
	}
}

// add appends one evidence entry within the limits, reporting whether it fit.
func (b *snapshotBuilder) add(kind, subject string, values map[string]any) bool {
	if b.added >= maxSnapshotEvidence {
		b.dropped++
		return false
	}
	b.added++
	b.snap.Evidence = append(b.snap.Evidence, snapshotEvidence{
		ID:         "ev-" + strconv.Itoa(b.added),
		Kind:       kind,
		Subject:    subject,
		CapturedAt: b.snap.CapturedAt,
		Values:     values,
	})
	return true
}

func (b *snapshotBuilder) gap(kind, reason string) {
	b.snap.Unavailable = append(b.snap.Unavailable, snapshotGap{Kind: kind, Reason: reason})
}

// collectStatuses reports engine totals plus the selected drivers/transports.
func (b *snapshotBuilder) collectStatuses() {
	if b.req.include["engine_stats"] {
		if sp, ok := getEngine().(core.StatsProvider); ok {
			stats := sp.Stats()
			b.add("engine_stats", "", map[string]any{
				"status":         string(stats.Status),
				"uptime_sec":     int64(stats.Uptime.Seconds()),
				"drivers":        stats.Drivers,
				"transports":     stats.Transports,
				"rules":          stats.Rules,
				"total_read":     stats.TotalRead,
				"total_publish":  stats.TotalPublish,
				"total_errors":   stats.TotalErrors,
				"total_dropped":  stats.TotalDropped,
				"points_per_sec": stats.PointsPerSec,
			})
		} else {
			b.gap("engine_stats", "engine does not implement StatsProvider")
		}
	}

	if b.req.include["driver_status"] {
		if sp, ok := getEngine().(core.StatsProvider); ok {
			stats := sp.Stats()
			names := sortedKeys(stats.DriverStats)
			for _, name := range names {
				if b.req.driver != "" && name != b.req.driver {
					continue
				}
				d := stats.DriverStats[name]
				b.snap.Subjects = append(b.snap.Subjects, snapshotSubject{
					Kind: "driver", Name: d.Name, State: d.State.String(),
				})
				b.add("driver_status", d.Name, map[string]any{
					"type":            d.Type,
					"state":           d.State.String(),
					"last_read":       d.LastRead,
					"last_error":      d.LastError,
					"tag_count":       d.TagCount,
					"read_count":      d.ReadCount,
					"error_count":     d.ErrorCount,
					"reconnect_count": d.ReconnectCount,
					"endpoint":        d.Endpoint,
				})
			}
		} else {
			b.gap("driver_status", "engine does not implement StatsProvider")
		}
	}

	if b.req.include["transport_status"] {
		if sp, ok := getEngine().(core.StatsProvider); ok {
			stats := sp.Stats()
			for _, name := range sortedKeys(stats.TransportStats) {
				if b.req.transport != "" && name != b.req.transport {
					continue
				}
				t := stats.TransportStats[name]
				b.snap.Subjects = append(b.snap.Subjects, snapshotSubject{
					Kind: "transport", Name: t.Name, State: t.State.String(),
				})
				b.add("transport_status", t.Name, map[string]any{
					"type":             t.Type,
					"state":            t.State.String(),
					"published":        t.Published,
					"failed":           t.Failed,
					"received":         t.Received,
					"last_publish":     t.LastPublish,
					"queue_size":       t.QueueSize,
					"dropped_commands": t.DroppedCommands,
					"endpoint":         t.Endpoint,
				})
			}
		} else {
			b.gap("transport_status", "engine does not implement StatsProvider")
		}
	}
}

func (b *snapshotBuilder) collectScheduler() {
	if !b.req.include["scheduler_health"] {
		return
	}
	provider, ok := getEngine().(core.SchedulerHealthProvider)
	if !ok {
		b.gap("scheduler_health", "engine does not implement SchedulerHealthProvider")
		return
	}
	for _, h := range provider.SchedulerHealth() {
		if b.req.driver != "" && h.Driver != b.req.driver {
			continue
		}
		b.add("scheduler_health", h.Driver, map[string]any{
			"degraded":           h.Degraded,
			"consecutive_errors": h.ConsecutiveErrors,
			"overruns_total":     h.OverrunsTotal,
			"heartbeats_total":   h.HeartbeatsTotal,
			"trigger_skips":      h.TriggerSkipsTotal,
		})
	}
}

func (b *snapshotBuilder) collectTagValues() {
	if !b.req.include["tag_value"] {
		return
	}
	accessor, ok := getEngine().(core.DataAccessor)
	if !ok {
		b.gap("tag_value", "engine does not implement DataAccessor")
		return
	}
	drivers := b.selectedDrivers()
	if len(drivers) == 0 {
		return
	}
	var staleAfter time.Duration
	if sp, ok := getEngine().(core.StatsProvider); ok {
		staleAfter = sp.StaleThreshold()
	}
	for _, driver := range drivers {
		values := accessor.LatestValues(driver)
		names := make([]string, 0, len(values))
		for name := range values {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if b.req.tag != "" && name != b.req.tag {
				continue
			}
			dp := values[name]
			point := map[string]any{
				"value":     dp.Value,
				"type":      dp.Type.String(),
				"quality":   dp.Quality.String(),
				"timestamp": dp.Timestamp,
			}
			if staleAfter > 0 && time.Since(dp.Timestamp) > staleAfter {
				point["stale"] = true
				point["age_sec"] = int64(time.Since(dp.Timestamp).Seconds())
			}
			b.snap.Subjects = append(b.snap.Subjects, snapshotSubject{
				Kind: "tag", Name: driver + "/" + name,
			})
			if !b.add("tag_value", driver+"/"+name, point) {
				return
			}
		}
	}
}

func (b *snapshotBuilder) collectAlerts() {
	if !b.req.include["alerts"] {
		return
	}
	provider, ok := getEngine().(core.AlertProvider)
	if !ok {
		b.gap("alerts", "engine does not implement AlertProvider")
		return
	}
	active := 0
	activeAlerts := provider.ActiveAlerts()
	for i := range activeAlerts {
		a := &activeAlerts[i]
		if b.req.driver != "" && a.Driver != b.req.driver {
			continue
		}
		if b.req.tag != "" && a.Tag != b.req.tag {
			continue
		}
		active++
		b.add("alerts", a.Key, map[string]any{
			"rule":        a.Rule,
			"driver":      a.Driver,
			"tag":         a.Tag,
			"value":       a.Value,
			"quality":     a.Quality.String(),
			"first_fired": a.FirstFired,
			"last_fired":  a.LastFired,
			"count":       a.Count,
			"acked":       a.Acked,
			"active":      true,
		})
	}
	// Bounded history: newest-first from the engine, then the request's window.
	kept := 0
	alertEvents := provider.AlertHistory()
	for i := range alertEvents {
		ev := &alertEvents[i]
		if kept >= b.req.limit {
			b.snap.Truncated = true
			b.snap.TruncatedNote = "alert history capped at " + strconv.Itoa(b.req.limit) + " events"
			break
		}
		if !b.inWindow(ev.At) {
			continue
		}
		if b.req.driver != "" && ev.Alert.Driver != b.req.driver {
			continue
		}
		if b.req.tag != "" && ev.Alert.Tag != b.req.tag {
			continue
		}
		kept++
		b.add("alerts", ev.Alert.Key, map[string]any{
			"event":      string(ev.Type),
			"rule":       ev.Alert.Rule,
			"driver":     ev.Alert.Driver,
			"tag":        ev.Alert.Tag,
			"at":         ev.At,
			"count":      ev.Alert.Count,
			"acked":      ev.Alert.Acked,
			"active":     false,
			"active_now": active > 0,
		})
	}
}

func (b *snapshotBuilder) collectDeadLetters() {
	if !b.req.include["dead_letters"] {
		return
	}
	var entries []core.DeadLetterEntry
	if sp, ok := getEngine().(core.StatsProvider); ok {
		entries = append(entries, sp.DeadLetterEntries()...)
	} else {
		b.gap("dead_letters", "engine does not implement StatsProvider")
		return
	}
	if ip, ok := getEngine().(core.IngressDeadLetterProvider); ok {
		entries = append(entries, ip.IngressDeadLetters()...)
	}
	shown := 0
	for i := range entries {
		e := &entries[i]
		if shown >= b.req.limit {
			b.snap.Truncated = true
			b.snap.TruncatedNote = "dead letters capped at " + strconv.Itoa(b.req.limit) + " entries"
			break
		}
		if b.req.driver != "" && e.Command.Driver != b.req.driver {
			continue
		}
		if b.req.tag != "" && e.Command.Tag != b.req.tag {
			continue
		}
		if !b.inWindow(e.FailedAt) {
			continue
		}
		shown++
		b.add("dead_letters", e.Command.Driver+"/"+e.Command.Tag, map[string]any{
			"driver":    e.Command.Driver,
			"tag":       e.Command.Tag,
			"value":     e.Command.Value,
			"error":     e.Error,
			"failed_at": e.FailedAt,
			"attempts":  e.Attempts,
			"transport": e.Transport,
		})
	}
}

func (b *snapshotBuilder) collectWriteHistory() {
	if !b.req.include["write_history"] {
		return
	}
	auditor, ok := getEngine().(core.WriteAuditor)
	if !ok {
		b.gap("write_history", "engine does not implement WriteAuditor")
		return
	}
	shown := 0
	history := auditor.WriteHistory()
	for i := range history {
		e := &history[i]
		if shown >= b.req.limit {
			b.snap.Truncated = true
			b.snap.TruncatedNote = "write history capped at " + strconv.Itoa(b.req.limit) + " entries"
			break
		}
		if b.req.driver != "" && e.Driver != b.req.driver {
			continue
		}
		if b.req.tag != "" && e.Tag != b.req.tag {
			continue
		}
		if !b.inWindow(e.Timestamp) {
			continue
		}
		shown++
		b.add("write_history", e.Driver+"/"+e.Tag, map[string]any{
			"driver":    e.Driver,
			"tag":       e.Tag,
			"value":     e.Value,
			"type":      e.Type.String(),
			"success":   e.Success,
			"error":     e.Error,
			"timestamp": e.Timestamp,
			"source":    e.Source,
			"raw":       e.Raw,
		})
	}
}

// selectedDrivers returns the drivers to read tag values for: the requested
// one, or every driver the engine reports.
func (b *snapshotBuilder) selectedDrivers() []string {
	if b.req.driver != "" {
		return []string{b.req.driver}
	}
	sp, ok := getEngine().(core.StatsProvider)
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

type snapshotError string

func (e snapshotError) Error() string { return string(e) }

const (
	errBadWindow snapshotError = "until must not precede since"
	errBadLimit  snapshotError = "limit must be a positive integer"
)

func badSnapshotTimeError(raw string) error {
	return snapshotError("time must be RFC 3339, got " + strconv.Quote(raw))
}

func unknownSnapshotKindError(kind string) error {
	return snapshotError("unknown include kind " + strconv.Quote(kind) + "; allowed: " + strings.Join(snapshotKinds, ", "))
}
