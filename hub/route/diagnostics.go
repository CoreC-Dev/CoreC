package route

import (
	"net/http"
	"net/url"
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
	SchemaVersion     string             `json:"schema_version"`
	CapturedAt        time.Time          `json:"captured_at"`
	Window            *snapshotWindow    `json:"window,omitempty"`
	Subjects          []snapshotSubject  `json:"subjects"`
	Evidence          []snapshotEvidence `json:"evidence"`
	Unavailable       []snapshotGap      `json:"unavailable"`
	TagValuesComplete *bool              `json:"tag_values_complete,omitempty"`
	Truncated         bool               `json:"truncated"`
	TruncatedNote     string             `json:"truncated_note,omitempty"`
	TruncatedReasons  []string           `json:"truncated_reasons,omitempty"`
}

type snapshotWindow struct {
	Since *time.Time `json:"since,omitempty"`
	Until *time.Time `json:"until,omitempty"`
}

type snapshotSubject struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Device string `json:"device,omitempty"`
	State  string `json:"state,omitempty"`
}

// snapshotEvidence is one observation. Values is deliberately generic: the
// caller decides which evidence kinds it can interpret, and a new kind does not
// change this envelope.
type snapshotEvidence struct {
	ID         string         `json:"id"`
	Kind       string         `json:"kind"`
	Subject    string         `json:"subject,omitempty"`
	Scope      string         `json:"scope"`
	Relation   string         `json:"relation,omitempty"`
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

	b := &snapshotBuilder{req: req, snap: &snap, eng: getEngine()}
	b.collect()
	w.Header().Set("Cache-Control", "no-store")
	render(w, r, http.StatusOK, snap)
}

func snapshotSelectors(q url.Values) error {
	for _, key := range []string{"driver", "transport", "tag"} {
		if q.Has(key) && (len(q[key]) != 1 || strings.TrimSpace(q.Get(key)) == "") {
			return snapshotError("expected a single nonempty " + key)
		}
	}
	return nil
}

func parseSnapshotRequest(r *http.Request) (snapshotRequest, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return snapshotRequest{}, snapshotError("invalid diagnostics query")
	}
	if err = snapshotSelectors(q); err != nil {
		return snapshotRequest{}, err
	}
	req := snapshotRequest{
		driver:    q.Get("driver"),
		transport: q.Get("transport"),
		tag:       q.Get("tag"),
		include:   map[string]bool{},
		limit:     defaultEvidenceLimit,
	}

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
	eng    core.Engine
	stats  *core.EngineStats
	added  int
	counts map[string]int
	bytes  int
}

func (b *snapshotBuilder) collect() {
	b.collectStatuses()
	if b.req.driver != "" || !b.req.filtered() {
		b.collectScheduler()
	}
	// A transport is not a source driver. Only an explicit point selector
	// can also request point evidence in a transport-scoped snapshot.
	if b.req.transport == "" || b.req.driver != "" || b.req.tag != "" {
		b.collectTagValues()
		b.collectAlerts()
		b.collectWriteHistory()
	}
	b.collectDeadLetters()
	b.collectRules()
	b.collectEngineStats()
	b.collectLatency()
	b.collectDataAge()
	b.collectLogs()

	b.finishBounds()
}

// add appends one evidence entry within the limits, reporting whether it fit.
func (b *snapshotBuilder) add(kind, subject string, values map[string]any) bool {
	return b.addBounded(kind, subject, "", values)
}

func (b *snapshotBuilder) gap(kind, reason string) {
	b.snap.Unavailable = append(b.snap.Unavailable, snapshotGap{Kind: kind, Reason: reason})
}

func (req *snapshotRequest) filtered() bool {
	return req.driver != "" || req.transport != "" || req.tag != ""
}

func (req *snapshotRequest) matchesPoint(driver, tag string) bool {
	return (req.driver == "" || req.driver == driver) && (req.tag == "" || req.tag == tag)
}

func (req *snapshotRequest) scope(kind, relation string) string {
	if relation != "" {
		return "related"
	}
	if !req.filtered() || kind == "rules" || kind == "engine_stats" || kind == "latency" || kind == "data_age" {
		return "instance"
	}
	return "target"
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
