package route

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

func TestTransportDeliveryEvidence(t *testing.T) {
	e := newSnapshotEngine()
	tr := e.stats.TransportStats["mqtt1"]
	now := time.Now().UTC()
	tr.Endpoint = "endpoint-not-for-diagnostics"
	tr.Delivery = &core.DeliveryStats{
		Since: now.Add(-time.Hour), Fallback: "backup", Enqueued: 6, Primary: 2,
		FallbackAttempted: 4, FallbackDelivered: 3, Buffered: 1,
		Events: []core.DeliveryEvent{
			{At: now.Add(-time.Minute), Kind: core.DeliveryPrimaryFailed, Points: 4},
			{At: now, Kind: core.DeliveryBuffered, Points: 1},
		},
	}
	e.stats.TransportStats["mqtt1"] = tr
	query := "?include=transport_status&since=" + url.QueryEscape(now.Add(-time.Second).Format(time.RFC3339Nano))
	snap, status := snapshotFor(t, e, query)
	if status != http.StatusOK || len(snap.Evidence) != 1 || snap.Truncated {
		t.Fatalf("snapshot: %+v", snap)
	}
	data, err := json.Marshal(snap.Evidence[0].Values["delivery"])
	if err != nil {
		t.Fatal(err)
	}
	var got core.DeliveryStats
	if err := json.Unmarshal(data, &got); err != nil || got.FallbackDelivered != 3 || got.Buffered != 1 ||
		len(got.Events) != 1 || got.Events[0].Kind != core.DeliveryBuffered || !got.Since.Equal(tr.Delivery.Since) {
		t.Fatalf("delivery evidence: %s (%v)", data, err)
	}
	tr.Delivery.Events = append(tr.Delivery.Events, core.DeliveryEvent{At: now, Kind: "untrusted-error-string"})
	tr.Delivery.Fallback = strings.Repeat("x", maxEvidenceStringBytes+1)
	snap, _ = snapshotFor(t, e, query)
	raw, err := json.Marshal(snap)
	if err != nil || !snap.Truncated || len(snap.Evidence) != 1 || strings.Contains(string(raw), "untrusted-error-string") ||
		strings.Contains(string(raw), tr.Endpoint) || strings.Contains(string(raw), tr.Delivery.Fallback) {
		t.Fatalf("unbounded or unfiltered evidence: %s", raw)
	}
}

func TestDeliveryPrometheusStages(t *testing.T) {
	var out strings.Builder
	writeTransportMetrics(&out, map[string]core.TransportStatus{
		`cloud"mqtt`: {Delivery: &core.DeliveryStats{Enqueued: 5, Primary: 1, FallbackAttempted: 4, FallbackDelivered: 2, Buffered: 2, Replayed: 1}},
		"other":      {},
	})
	text := out.String()
	if strings.Count(text, "corec_transport_delivery_points_total{") != 7 {
		t.Fatalf("unexpected stage count: %s", text)
	}
	for _, sample := range []string{`primary"} 1`, `fallback_attempted"} 4`, `fallback_delivered"} 2`, `buffered"} 2`, `dropped"} 0`} {
		if !strings.Contains(text, `corec_transport_delivery_points_total{transport="cloud\"mqtt",stage="`+sample+"\n") {
			t.Errorf("missing %s in %s", sample, text)
		}
	}
}
