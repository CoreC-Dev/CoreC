package route

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

// snapshotEngine implements the read-only roles the snapshot composes.
type snapshotEngine struct {
	core.Engine
	stats    core.EngineStats
	values   map[string]map[string]core.DataPoint
	alerts   []core.Alert
	events   []core.AlertEvent
	writes   []core.WriteAuditEntry
	dead     []core.DeadLetterEntry
	ingress  []core.DeadLetterEntry
	health   []core.TaskHealth
	rules    []core.RuleStat
	latency  core.LatencySnapshot
	dataAge  core.LatencySnapshot
	staleFor time.Duration
}

func (e *snapshotEngine) Stats() core.EngineStats                    { return e.stats }
func (e *snapshotEngine) StaleThreshold() time.Duration              { return e.staleFor }
func (e *snapshotEngine) DeadLetterEntries() []core.DeadLetterEntry  { return e.dead }
func (e *snapshotEngine) IngressDeadLetters() []core.DeadLetterEntry { return e.ingress }
func (e *snapshotEngine) LatestValues(driver string) map[string]core.DataPoint {
	return e.values[driver]
}
func (e *snapshotEngine) ActiveAlerts() []core.Alert           { return e.alerts }
func (e *snapshotEngine) AlertHistory() []core.AlertEvent      { return e.events }
func (e *snapshotEngine) AckAlert(key string) error            { return nil }
func (e *snapshotEngine) WriteHistory() []core.WriteAuditEntry { return e.writes }
func (e *snapshotEngine) SchedulerHealth() []core.TaskHealth   { return e.health }
func (e *snapshotEngine) GetRuleStats() []core.RuleStat        { return e.rules }
func (e *snapshotEngine) ReadLatencyHistogram() core.LatencySnapshot {
	return e.latency
}
func (e *snapshotEngine) PublishLatencyHistogram() core.LatencySnapshot {
	return e.latency
}
func (e *snapshotEngine) DataAgeHistogram() core.LatencySnapshot { return e.dataAge }

// bareEngine implements core.Engine (which carries StatsProvider,
// DataAccessor and EventSubscriber) but none of the optional roles, so the
// snapshot must report the missing ones instead of failing.
type bareEngine struct{ core.Engine }

func (e *bareEngine) Stats() core.EngineStats {
	return core.EngineStats{Status: core.EngineStatusRunning}
}
func (e *bareEngine) StaleThreshold() time.Duration                 { return 0 }
func (e *bareEngine) DeadLetterEntries() []core.DeadLetterEntry     { return nil }
func (e *bareEngine) LatestValues(string) map[string]core.DataPoint { return nil }
func (e *bareEngine) GetRuleStats() []core.RuleStat                 { return nil }

func newSnapshotEngine() *snapshotEngine {
	now := time.Now().UTC()
	return &snapshotEngine{
		stats: core.EngineStats{
			Status:     core.EngineStatusRunning,
			Uptime:     90 * time.Second,
			Drivers:    2,
			Transports: 1,
			Rules:      3,
			DriverStats: map[string]core.DriverStatus{
				"plc1": {
					Name: "plc1", Type: "modbus-tcp", State: core.StateConnected,
					LastRead: now.Add(-2 * time.Second), TagCount: 2,
				},
				"plc2": {
					Name: "plc2", Type: "opcua", State: core.StateError,
					LastError: "dial tcp timeout", ReconnectCount: 7, ErrorCount: 12,
					LastRead: now.Add(-15 * time.Minute),
				},
			},
			TransportStats: map[string]core.TransportStatus{
				"mqtt1": {Name: "mqtt1", Type: "mqtt", State: core.StateConnected, Published: 42},
			},
		},
		values: map[string]map[string]core.DataPoint{
			"plc2": {
				"temp": {
					Driver: "plc2", Tag: "temp", Value: 21.5, Type: core.TypeFloat32,
					Quality: core.QualityGood, Timestamp: now.Add(-10 * time.Minute),
				},
			},
		},
		alerts: []core.Alert{{
			Key: "r1|plc2|temp", Rule: "r1", Driver: "plc2", Tag: "temp",
			Quality: core.QualityGood, FirstFired: now.Add(-5 * time.Minute),
			LastFired: now.Add(-time.Minute), Count: 3,
		}},
		events: []core.AlertEvent{{
			Type:  "fired",
			Alert: core.Alert{Key: "r1|plc2|temp", Rule: "r1", Driver: "plc2", Tag: "temp"},
			At:    now.Add(-time.Minute),
		}},
		writes: []core.WriteAuditEntry{{
			Timestamp: now.Add(-30 * time.Second), Driver: "plc2", Tag: "temp",
			Value: 22.0, Type: core.TypeFloat32, Success: false, Error: "read-only",
			Source: "api",
		}},
		dead:   []core.DeadLetterEntry{{Command: core.WriteCommand{Driver: "plc2", Tag: "temp"}, Error: "exhausted", FailedAt: now.Add(-time.Minute), Attempts: 4}},
		health: []core.TaskHealth{{Driver: "plc2", Degraded: true, ConsecutiveErrors: 5}},
		rules: []core.RuleStat{{Index: 0, Name: "secret-rule", Match: "value == 'rule-secret'", Action: "drop",
			Priority: 10, HitCount: 4, MissCount: 2, EvalErrors: 1}},
		latency:  core.LatencySnapshot{Buckets: []float64{0.1, 1}, Counts: []uint64{2, 5}, Sum: 1.4, Count: 5},
		dataAge:  core.LatencySnapshot{Buckets: []float64{1, 10}, Counts: []uint64{2, 5}, Sum: 7, Count: 5},
		staleFor: 5 * time.Minute,
	}
}

func snapshotFor(t *testing.T, engine core.Engine, query string) (snap diagnosticsSnapshot, status int) {
	t.Helper()
	SetEngine(engine)
	t.Cleanup(func() { SetEngine(nil) })
	ts := httptest.NewServer(router(context.Background(), "secret-123", nil, 0, false, false))
	t.Cleanup(ts.Close)

	var body string
	body, status = getAuthed(t, ts, "/diagnostics/snapshot"+query)
	if status == http.StatusOK {
		if err := json.Unmarshal([]byte(body), &snap); err != nil {
			t.Fatalf("decode snapshot: %v (%s)", err, body)
		}
	}
	return snap, status
}

func TestDiagnosticsSnapshotCollectsEvidence(t *testing.T) {
	snap, status := snapshotFor(t, newSnapshotEngine(), "?driver=plc2")
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	assertSnapshotMetadata(t, snap)
	assertSnapshotEvidenceKinds(t, snap)
	assertSnapshotHistograms(t, snap)
	assertSnapshotDriverFilter(t, snap)
	assertSnapshotTagStaleness(t, snap)
	assertSnapshotSubjectsAndLogGap(t, snap)
}

func assertSnapshotMetadata(t *testing.T, snap diagnosticsSnapshot) {
	t.Helper()
	if snap.SchemaVersion != diagnosticsSnapshotSchemaVersion {
		t.Errorf("schema version = %q", snap.SchemaVersion)
	}
	if snap.CapturedAt.IsZero() {
		t.Error("captured_at missing")
	}
}

func assertSnapshotEvidenceKinds(t *testing.T, snap diagnosticsSnapshot) {
	t.Helper()
	kinds := map[string]int{}
	for _, ev := range snap.Evidence {
		kinds[ev.Kind]++
		if ev.ID == "" || ev.CapturedAt.IsZero() {
			t.Errorf("evidence %s missing id/captured_at", ev.Kind)
		}
	}
	if kinds["transport_status"] != 0 {
		t.Fatal("unrelated transport included")
	}
	for _, want := range []string{"driver_status", "engine_stats", "tag_value", "alerts", "rules", "dead_letters", "write_history", "scheduler_health", "latency", "data_age"} {
		if kinds[want] == 0 {
			t.Errorf("no %s evidence; got %v", want, kinds)
		}
	}
}

func assertSnapshotHistograms(t *testing.T, snap diagnosticsSnapshot) {
	t.Helper()
	for _, ev := range snap.Evidence {
		switch ev.Kind {
		case "latency":
			if got, ok := ev.Values["read_bucket_upper_seconds"].([]any); !ok || len(got) != 2 {
				t.Errorf("read latency buckets were not preserved: %#v", ev.Values)
			}
			if got, ok := ev.Values["publish_cumulative_counts"].([]any); !ok || len(got) != 2 {
				t.Errorf("publish latency counts were not preserved: %#v", ev.Values)
			}
		case "data_age":
			if got, ok := ev.Values["bucket_upper_seconds"].([]any); !ok || len(got) != 2 {
				t.Errorf("data-age buckets were not preserved: %#v", ev.Values)
			}
		}
	}
}

func assertSnapshotDriverFilter(t *testing.T, snap diagnosticsSnapshot) {
	t.Helper()
	var drivers []string
	for _, ev := range snap.Evidence {
		if ev.Kind == "driver_status" {
			drivers = append(drivers, ev.Subject)
		}
	}
	if len(drivers) != 1 || drivers[0] != "plc2" {
		t.Errorf("driver_status subjects = %v, want only plc2", drivers)
	}
}

func assertSnapshotTagStaleness(t *testing.T, snap diagnosticsSnapshot) {
	t.Helper()
	for _, ev := range snap.Evidence {
		if ev.Kind == "tag_value" && ev.Values["stale"] != true {
			t.Errorf("tag_value should be stale: %v", ev.Values)
		}
	}
}

func assertSnapshotSubjectsAndLogGap(t *testing.T, snap diagnosticsSnapshot) {
	t.Helper()
	if len(snap.Subjects) == 0 {
		t.Error("subjects missing")
	}
	for _, g := range snap.Unavailable {
		if g.Kind == "logs" && strings.Contains(g.Reason, "no retained historical snapshot") {
			return
		}
	}
	t.Errorf("log-history limitation was not reported: %v", snap.Unavailable)
}

func TestDiagnosticsSnapshotIncludeNarrowsKinds(t *testing.T) {
	snap, status := snapshotFor(t, newSnapshotEngine(), "?include=driver_status,transport_status")
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	for _, ev := range snap.Evidence {
		if ev.Kind != "driver_status" && ev.Kind != "transport_status" {
			t.Errorf("unexpected evidence kind %q with include narrowed", ev.Kind)
		}
	}
	if len(snap.Evidence) == 0 {
		t.Fatal("no evidence collected")
	}
}

func TestDiagnosticsSnapshotAliasesRulesAndUnavailableLogs(t *testing.T) {
	snap, status := snapshotFor(t, newSnapshotEngine(), "?include=stats,alerts,rules,dlq,write_history,logs")
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	kinds := map[string]bool{}
	for _, ev := range snap.Evidence {
		kinds[ev.Kind] = true
		if ev.Kind == "rules" {
			if ev.Subject != "rule-0" || ev.Values["eval_errors"] != float64(1) {
				t.Errorf("rule evidence = %+v", ev)
			}
		}
	}
	for _, kind := range []string{"engine_stats", "alerts", "rules", "dead_letters", "write_history"} {
		if !kinds[kind] {
			t.Errorf("alias request omitted %q evidence: %+v", kind, kinds)
		}
	}
	if kinds["driver_status"] || kinds["latency"] || kinds["data_age"] {
		t.Errorf("alias request collected unrequested categories: %+v", kinds)
	}
	if len(snap.Unavailable) != 1 || snap.Unavailable[0].Kind != "logs" {
		t.Fatalf("logs availability = %+v, want one real gap", snap.Unavailable)
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "rule-secret") || strings.Contains(string(raw), "secret-rule") {
		t.Fatalf("rule expression/name leaked in diagnostics: %s", raw)
	}
}

func TestDiagnosticsSnapshotReportsMissingRoles(t *testing.T) {
	snap, status := snapshotFor(t, &bareEngine{}, "")
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200 (missing roles are gaps, not errors)", status)
	}
	// Engine carries required rule and stats roles; these optional providers
	// and the historical log snapshot are not available on this fixture.
	want := map[string]bool{
		"alerts": false, "write_history": false, "scheduler_health": false,
		"latency": false, "data_age": false, "logs": false,
	}
	for _, gap := range snap.Unavailable {
		if _, ok := want[gap.Kind]; ok {
			want[gap.Kind] = true
		}
		if gap.Reason == "" {
			t.Errorf("gap %s has no reason", gap.Kind)
		}
	}
	for kind, seen := range want {
		if !seen {
			t.Errorf("missing role for %s not reported in unavailable", kind)
		}
	}
}

func TestDiagnosticsSnapshotRejectsBadQueries(t *testing.T) {
	for _, query := range []string{
		"?since=yesterday",
		"?until=2026-01-01T00:00:00Z&since=2026-02-01T00:00:00Z",
		"?limit=0",
		"?limit=abc",
		"?include=everything",
	} {
		SetEngine(newSnapshotEngine())
		ts := httptest.NewServer(router(context.Background(), "secret-123", nil, 0, false, false))
		_, status := getAuthed(t, ts, "/diagnostics/snapshot"+query)
		ts.Close()
		SetEngine(nil)
		if status != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", query, status)
		}
	}
}

func TestDiagnosticsSnapshotWindowFiltersHistory(t *testing.T) {
	now := time.Now().UTC()
	// Window excludes the write (-30s) and the alert event (-1m) by starting now.
	since := now.Format(time.RFC3339)
	snap, status := snapshotFor(t, newSnapshotEngine(), "?since="+since+"&include=write_history,alerts")
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	for _, ev := range snap.Evidence {
		if ev.Kind == "write_history" {
			t.Errorf("write history from before the window leaked in: %v", ev.Values)
		}
	}
	if snap.Window == nil || snap.Window.Since == nil {
		t.Error("window not echoed")
	}
}

func TestDiagnosticsSnapshotDoesNotExportCredentialBearingFields(t *testing.T) {
	e := newSnapshotEngine()
	d := e.stats.DriverStats["plc2"]
	d.Endpoint = "opc.tcp://user:endpoint-credential@host/private"
	d.LastError = "error containing error-credential"
	e.stats.DriverStats["plc2"] = d
	tr := e.stats.TransportStats["mqtt1"]
	tr.Endpoint = "mqtt://user:transport-credential@host"
	e.stats.TransportStats["mqtt1"] = tr
	point := e.values["plc2"]["temp"]
	point.Value = map[string]any{"nested": "point-credential"}
	e.values["plc2"]["temp"] = point
	e.alerts[0].Value = "alert-credential"
	e.writes[0].Value = []byte("write-credential")
	e.writes[0].Error = "audit-credential"
	e.dead[0].Command.Value = "dlq-credential"
	e.dead[0].Error = "dead-error-credential"
	snap, status := snapshotFor(t, e, "")
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "credential") || strings.Contains(string(raw), "endpoint\"") || strings.Contains(string(raw), "last_error\"") {
		t.Fatalf("snapshot exported sensitive fields: %s", raw)
	}
	redacted := 0
	for _, ev := range snap.Evidence {
		if ev.Values["value_redacted"] == true {
			redacted++
		}
	}
	if redacted != 4 {
		t.Fatalf("value redactions = %d, want 4", redacted)
	}
}

func TestDiagnosticsSnapshotBoundsAllKindsAndCompleteResponse(t *testing.T) {
	e := newSnapshotEngine()
	e.stats.DriverStats = map[string]core.DriverStatus{}
	for i := range 800 {
		name := fmt.Sprintf("plc-%04d-", i) + strings.Repeat("测", 200)
		e.stats.DriverStats[name] = core.DriverStatus{Name: name, Type: strings.Repeat("x", 800), State: core.StateError}
	}
	snap, status := snapshotFor(t, e, "?include=driver_status&limit=200")
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	if !snap.Truncated || len(snap.TruncatedReasons) == 0 {
		t.Fatal("bounds must report truncation")
	}
	if len(snap.Evidence) > 200 || len(snap.Subjects) != len(snap.Evidence) {
		t.Fatalf("unbounded arrays: evidence=%d subjects=%d", len(snap.Evidence), len(snap.Subjects))
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw)+1 > maxSnapshotBytes {
		t.Fatalf("response bytes = %d", len(raw))
	}
	for _, ev := range snap.Evidence {
		data, err := json.Marshal(ev)
		if err != nil || len(data) > maxEvidenceBytes {
			t.Fatalf("oversized evidence: %d, %v", len(data), err)
		}
		if len(ev.Subject) > maxEvidenceStringBytes || !ev.Truncated {
			t.Fatal("individual field bound not recorded")
		}
	}
}

func TestDiagnosticsSnapshotBoundsHistogramFields(t *testing.T) {
	buckets := make([]float64, maxDiagnosticHistogramBuckets+8)
	counts := make([]uint64, len(buckets))
	for i := range buckets {
		buckets[i] = float64(i)
		counts[i] = uint64(i)
	}
	buckets[0] = math.NaN()
	values, truncated := boundedLatencySnapshot(core.LatencySnapshot{Buckets: buckets, Counts: counts, Sum: math.Inf(1), Count: 99})
	if !truncated {
		t.Fatal("oversized/invalid histogram was not marked truncated")
	}
	gotBuckets := values["bucket_upper_seconds"].([]float64)
	gotCounts := values["cumulative_counts"].([]uint64)
	if len(gotBuckets) != maxDiagnosticHistogramBuckets-1 || len(gotCounts) != len(gotBuckets) {
		t.Fatalf("histogram arrays = %d/%d, want bounded aligned arrays", len(gotBuckets), len(gotCounts))
	}
	if values["sum_seconds"] != nil || values["count"] != uint64(99) {
		t.Fatalf("invalid sum/count projection = %v", values)
	}
}

func TestDiagnosticsSnapshotPerKindLimitOnlyCountsFilteredEvidence(t *testing.T) {
	e := newSnapshotEngine()
	e.writes = append(e.writes, e.writes[0])
	e.dead = append(e.dead, e.dead[0])
	snap, status := snapshotFor(t, e, "?limit=1&include=write_history,dead_letters")
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	if len(snap.Evidence) != 2 || !snap.Truncated || len(snap.TruncatedReasons) != 2 {
		t.Fatalf("snapshot limits = %+v", snap)
	}
	_, status = snapshotFor(t, e, "?include=write_history&driver=missing&limit=1")
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
}

func TestDiagnosticsSnapshotTruncatesAtLimit(t *testing.T) {
	engine := newSnapshotEngine()
	snap, status := snapshotFor(t, engine, "?limit=1&include=write_history,dead_letters")
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	if snap.Truncated {
		t.Fatal("exactly one item of each kind must not claim truncation")
	}
	if snap.Truncated && snap.TruncatedNote == "" {
		t.Error("truncated without a note")
	}
}
