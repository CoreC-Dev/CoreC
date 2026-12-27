package route

import (
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/CoreC-Dev/CoreC/core"
)

const (
	maxSnapshotBytes        = 256 << 10
	maxEvidenceBytes        = 4 << 10
	maxEvidenceStringBytes  = 256
	snapshotEnvelopeReserve = 4 << 10
)

// Diagnostics never exports free-form device strings, binary values, maps or
// errors. Those can contain credentials even when the surrounding key is safe.
func publicDiagnosticValue(value any) bool {
	switch v := value.(type) {
	case nil, bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return true
	case float32:
		return !math.IsNaN(float64(v)) && !math.IsInf(float64(v), 0)
	case float64:
		return !math.IsNaN(v) && !math.IsInf(v, 0)
	default:
		return false
	}
}

func diagnosticValue(value any) any {
	if publicDiagnosticValue(value) {
		return value
	}
	return secretSetPlaceholder
}

func boundedEvidenceString(s string) string {
	if len(s) <= maxEvidenceStringBytes {
		return strings.ToValidUTF8(s, "")
	}
	s = s[:maxEvidenceStringBytes]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

func (b *snapshotBuilder) truncate(reason string) {
	b.snap.Truncated = true
	if !slices.Contains(b.snap.TruncatedReasons, reason) {
		b.snap.TruncatedReasons = append(b.snap.TruncatedReasons, reason)
	}
}

func (b *snapshotBuilder) addBounded(kind, subject, relation string, values map[string]any) bool {
	if !b.canAddEvidence(kind) {
		return false
	}
	ev := b.newBoundedEvidence(kind, subject, values)
	ev.Scope = b.req.scope(kind, relation)
	ev.Relation = relation
	if ev.Truncated {
		if kind == "tag_value" && b.snap.TagValuesComplete != nil {
			*b.snap.TagValuesComplete = false
		}
		b.truncate(kind + ": field size or shape limit")
	}
	return b.appendBoundedEvidence(kind, ev)
}

func (b *snapshotBuilder) canAddEvidence(kind string) bool {
	if b.counts == nil {
		b.counts = map[string]int{}
	}
	if b.counts[kind] >= b.req.limit {
		b.truncate(kind + ": per-kind limit")
		return false
	}
	if b.added >= maxSnapshotEvidence {
		b.truncate("total evidence limit")
		return false
	}
	return true
}

func (b *snapshotBuilder) newBoundedEvidence(kind, subject string, values map[string]any) snapshotEvidence {
	ev := snapshotEvidence{
		ID: "ev-" + strconv.Itoa(b.added+1), Kind: kind,
		Subject: boundedEvidenceString(subject), CapturedAt: b.snap.CapturedAt,
		Values: make(map[string]any, len(values)),
	}
	ev.Truncated = ev.Subject != subject
	for key, value := range values {
		boundEvidenceValue(&ev, key, value)
	}
	return ev
}

func boundEvidenceValue(ev *snapshotEvidence, key string, value any) {
	switch v := value.(type) {
	case string:
		ev.Values[key] = boundedEvidenceString(v)
		ev.Truncated = ev.Truncated || ev.Values[key] != v
	case int64:
		if v > 1<<53-1 || v < -(1<<53-1) {
			ev.Values[key] = strconv.FormatInt(v, 10)
			ev.Values[key+"_encoding"] = "decimal"
		} else {
			ev.Values[key] = v
		}
	case uint64:
		if v > 1<<53-1 {
			ev.Values[key] = strconv.FormatUint(v, 10)
			ev.Values[key+"_encoding"] = "decimal"
		} else {
			ev.Values[key] = v
		}
	case time.Time:
		ev.Values[key] = v
	case deliveryEvidence:
		ev.Values[key] = v.stats
		ev.Truncated = ev.Truncated || v.truncated
	case []float64:
		bounded, truncated := boundedFloatValues(v)
		ev.Values[key] = bounded
		ev.Truncated = ev.Truncated || truncated
	case []uint64:
		if len(v) > maxDiagnosticHistogramBuckets {
			ev.Truncated = true
		}
		ev.Values[key] = slices.Clone(v[:min(len(v), maxDiagnosticHistogramBuckets)])
	default:
		ev.Values[key] = diagnosticValue(v)
		ev.Truncated = ev.Truncated || !publicDiagnosticValue(v)
	}
}

// Only the allowlisted delivery projection can cross the nested-value
// boundary. The request window filters events, never cumulative counters.
type deliveryEvidence struct {
	stats     core.DeliveryStats
	truncated bool
}

func (b *snapshotBuilder) deliveryEvidence(d *core.DeliveryStats) deliveryEvidence {
	out := deliveryEvidence{stats: core.DeliveryStats{
		Since: d.Since, Fallback: boundedEvidenceString(d.Fallback), Enqueued: d.Enqueued,
		Primary: d.Primary, FallbackAttempted: d.FallbackAttempted, FallbackDelivered: d.FallbackDelivered,
		Buffered: d.Buffered, Replayed: d.Replayed, Dropped: d.Dropped,
	}}
	out.truncated = out.stats.Fallback != d.Fallback
	const maxEvents = 16
	if len(d.Events) > maxEvents {
		out.truncated = true
	}
	for _, e := range d.Events[max(0, len(d.Events)-maxEvents):] {
		if !b.inWindow(e.At) {
			continue
		}
		switch e.Kind {
		case core.DeliveryPrimaryFailed, core.DeliveryPrimaryRecovered, core.DeliveryFallbackFailed,
			core.DeliveryFallbackDelivered, core.DeliveryBuffered, core.DeliveryReplayed, core.DeliveryDropped:
			out.stats.Events = append(out.stats.Events, core.DeliveryEvent{Kind: e.Kind, At: e.At, Points: e.Points})
		default:
			out.truncated = true
		}
	}
	return out
}

func boundedFloatValues(values []float64) ([]float64, bool) {
	limit := min(len(values), maxDiagnosticHistogramBuckets)
	bounded := make([]float64, 0, limit)
	truncated := len(values) > limit
	for _, value := range values[:limit] {
		if math.IsNaN(value) || math.IsInf(value, 0) {
			truncated = true
			continue
		}
		bounded = append(bounded, value)
	}
	return bounded, truncated
}

func (b *snapshotBuilder) appendBoundedEvidence(kind string, ev snapshotEvidence) bool {
	data, err := json.Marshal(ev)
	if err != nil || len(data) > maxEvidenceBytes {
		b.truncate(kind + ": evidence byte limit")
		return false
	}
	subjectEntry := evidenceSubject(ev)
	subjectData, _ := json.Marshal(subjectEntry)
	needed := len(data) + len(subjectData) + 2
	if b.bytes+needed > maxSnapshotBytes-snapshotEnvelopeReserve {
		b.truncate("total response byte limit")
		return false
	}
	b.bytes += needed
	b.added++
	b.counts[kind]++
	b.snap.Evidence = append(b.snap.Evidence, ev)
	if subjectEntry.Kind != "" {
		b.snap.Subjects = append(b.snap.Subjects, subjectEntry)
	}
	return true
}

func evidenceSubject(ev snapshotEvidence) snapshotSubject {
	subject := snapshotSubject{Name: ev.Subject}
	switch ev.Kind {
	case "driver_status":
		subject.Kind = "driver"
	case "transport_status":
		subject.Kind = "transport"
	case "tag_value":
		subject.Kind = "tag"
		subject.Device, _ = ev.Values["device"].(string)
	default:
		return snapshotSubject{}
	}
	if state, ok := ev.Values["state"].(string); ok {
		subject.State = state
	}
	return subject
}

func (b *snapshotBuilder) finishBounds() {
	b.snap.TruncatedNote = strings.Join(b.snap.TruncatedReasons, "; ")
	// Keep the bound on the complete JSON envelope, not just its evidence array.
	for {
		raw, err := json.Marshal(b.snap)
		if err == nil && len(raw)+1 <= maxSnapshotBytes {
			return
		}
		b.truncate("total response byte limit")
		b.snap.TruncatedNote = strings.Join(b.snap.TruncatedReasons, "; ")
		if len(b.snap.Evidence) == 0 {
			b.snap.Subjects = nil
			return
		}
		if b.snap.Evidence[len(b.snap.Evidence)-1].Kind == "tag_value" && b.snap.TagValuesComplete != nil {
			*b.snap.TagValuesComplete = false
		}
		b.snap.Evidence = b.snap.Evidence[:len(b.snap.Evidence)-1]
		b.snap.Subjects = b.snap.Subjects[:0]
		for _, ev := range b.snap.Evidence {
			if subject := evidenceSubject(ev); subject.Kind != "" {
				b.snap.Subjects = append(b.snap.Subjects, subject)
			}
		}
	}
}
