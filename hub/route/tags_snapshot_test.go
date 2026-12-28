package route

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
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

type listingEngine struct {
	pointEngine
	points []core.DataPoint
}

func (e *listingEngine) LatestPoints(string) []core.DataPoint { return slices.Clone(e.points) }

func listingResponse(t *testing.T) pointList {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/tags/snapshot?driver=d", http.NoBody)
	req.Header.Set("Accept", pointListProfile)
	rr := httptest.NewRecorder()
	getTagSnapshot(rr, req)
	var res pointList
	var full tagSnapshot
	if rr.Code != 200 || rr.Header().Get("Cache-Control") != "no-store" || rr.Header().Get("Vary") != "Accept" || json.Unmarshal(rr.Body.Bytes(), &res) != nil || json.Unmarshal(rr.Body.Bytes(), &full) != nil || full.Points != nil || full.Complete {
		t.Fatalf("unsafe or malformed listing: %s", rr.Body)
	}
	return res
}

func TestPointListIsAnOrderedPrefixNotAFullSnapshot(t *testing.T) {
	defer SetEngine(getEngine())
	e := &listingEngine{}
	SetEngine(e)
	for _, n := range []int{0, 1, 49, 50, 51, 1000} {
		e.points = make([]core.DataPoint, n)
		for i := range e.points {
			e.points[i] = core.DataPoint{Driver: "d", Device: fmt.Sprint((n - i) % 4), Tag: fmt.Sprintf("%03d", n-i), Timestamp: time.Unix(1, 0).UTC()}
		}
		res := listingResponse(t)
		if res.Items == nil || len(res.Items) != min(n, 50) || res.Matched != n || res.Truncated != (n > 50) || res.Scope.Driver != "d" {
			t.Fatal(res)
		}
		sort.Slice(e.points, func(i, j int) bool {
			a, b := &e.points[i], &e.points[j]
			return a.Device < b.Device || a.Device == b.Device && a.Tag < b.Tag
		})
		for i, p := range res.Items {
			if p.Device != e.points[i].Device || p.Tag != e.points[i].Tag || !p.IsStale {
				t.Fatalf("n=%d index=%d: %+v", n, i, p)
			}
		}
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
