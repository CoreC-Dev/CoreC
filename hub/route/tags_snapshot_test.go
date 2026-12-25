package route

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

type pointEngine struct{ mockEngine }

func (*pointEngine) StaleThreshold() time.Duration { return time.Hour }
func (*pointEngine) LatestPoints(driver string) []core.DataPoint {
	points := []core.DataPoint{
		{Driver: "pump +1", Tag: "temp", Device: "b", Timestamp: time.Now()},
		{Driver: "pump +1", Tag: "temp", Device: "a", Timestamp: time.Now().Add(-2 * time.Hour)},
		{Driver: "meter", Tag: "temp", Timestamp: time.Now()},
	}
	switch driver {
	case "":
		return points
	case "pump +1":
		return points[:2]
	default:
		return nil
	}
}

func TestTagSnapshotScope(t *testing.T) {
	defer SetEngine(getEngine())
	h := router(t.Context(), "secret", nil, 0, false, false)
	get := func(query string, want int) tagSnapshot {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/tags/snapshot"+query, http.NoBody)
		if want != http.StatusUnauthorized {
			req.Header.Set("Authorization", "Bearer secret")
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != want {
			t.Fatalf("%s: got %d, want %d: %s", query, rr.Code, want, rr.Body)
		}
		var body tagSnapshot
		if want == http.StatusOK {
			if rr.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("a point snapshot must not be cached")
			}
			if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil || !body.Complete || body.Points == nil {
				t.Fatalf("invalid snapshot: %s (%v)", rr.Body, err)
			}
		}
		return body
	}
	SetEngine(&mockEngine{})
	get("", http.StatusUnauthorized)
	get("", http.StatusNotImplemented)
	SetEngine(&pointEngine{})
	for _, q := range []string{"?driver=", "?driver=a&driver=b", "?tag=temp", "?driver=pump&prefix=t", "?driver=%zz"} {
		get(q, http.StatusBadRequest)
	}
	all := get("", http.StatusOK)
	if all.Scope.Driver != "" || len(all.Points) != 3 || all.Points[0].Driver != "meter" {
		t.Fatalf("all: %+v", all)
	}
	one := get("?driver=pump+%2B1", http.StatusOK)
	if one.Scope.Driver != "pump +1" || len(one.Points) != 2 || one.Points[0].Device != "a" || !one.Points[0].IsStale || one.Points[1].IsStale {
		t.Fatalf("filtered: %+v", one)
	}
	if empty := get("?driver=empty", http.StatusOK); empty.Scope.Driver != "empty" || len(empty.Points) != 0 {
		t.Fatalf("empty driver: %+v", empty)
	}
}
