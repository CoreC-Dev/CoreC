package route

import (
	"net/http"
	"slices"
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
	SchemaVersion    string             `json:"schema_version"`
	CapturedAt       time.Time          `json:"captured_at"`
	Window           *snapshotWindow    `json:"window,omitempty"`
	Subjects         []snapshotSubject  `json:"subjects"`
	Evidence         []snapshotEvidence `json:"evidence"`
	Unavailable      []snapshotGap      `json:"unavailable"`
	Truncated        bool               `json:"truncated"`
	TruncatedNote    string             `json:"truncated_note,omitempty"`
	TruncatedReasons []string           `json:"truncated_reasons,omitempty"`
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
	"rules",
	"dead_letters",
	"write_history",
	"logs",
	"latency",
	"data_age",
}

var snapshotKindAliases = map[string]string{
	"stats": "engine_stats",
	"dlq":   "dead_letters",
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
			canonical, ok := canonicalSnapshotKind(kind)
			if !ok {
				return req, unknownSnapshotKindError(kind)
			}
			req.include[canonical] = true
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

func canonicalSnapshotKind(kind string) (string, bool) {
	if canonical, ok := snapshotKindAliases[kind]; ok {
		return canonical, true
	}
	if slices.Contains(snapshotKinds, kind) {
		return kind, true
	}
	return "", false
}

// snapshotBuilder keeps the collection logic out of the handler and applies
// the size bounds in one place.
type snapshotBuilder struct {
	req    snapshotRequest
	snap   *diagnosticsSnapshot
	added  int
	counts map[string]int
	bytes  int
}

func (b *snapshotBuilder) collect() {
	b.collectStatuses()
	b.collectRules()
	b.collectLatency()
	b.collectDataAge()
	b.collectLogs()
	b.collectScheduler()
	b.collectTagValues()
	b.collectAlerts()
	b.collectDeadLetters()
	b.collectWriteHistory()

	b.finishBounds()
}

// add appends one evidence entry within the limits, reporting whether it fit.
func (b *snapshotBuilder) add(kind, subject string, values map[string]any) bool {
	return b.addBounded(kind, subject, values)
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
				if !b.add("driver_status", d.Name, map[string]any{
					"type":            d.Type,
					"state":           d.State.String(),
					"last_read":       d.LastRead,
					"has_error":       d.LastError != "",
					"tag_count":       d.TagCount,
					"read_count":      d.ReadCount,
					"error_count":     d.ErrorCount,
					"reconnect_count": d.ReconnectCount,
				}) {
					break
				}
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
				values := map[string]any{
					"type":             t.Type,
					"state":            t.State.String(),
					"published":        t.Published,
					"failed":           t.Failed,
					"received":         t.Received,
					"last_publish":     t.LastPublish,
					"queue_size":       t.QueueSize,
					"dropped_commands": t.DroppedCommands,
				}
				if t.Delivery != nil {
					values["delivery"] = b.deliveryEvidence(t.Delivery)
				}
				if !b.add("transport_status", t.Name, values) {
					break
				}
			}
		} else {
			b.gap("transport_status", "engine does not implement StatsProvider")
		}
	}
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
