package route

import (
	"net/http"
	"net/url"
	"sort"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

type tagSnapshot struct {
	Scope    tagSnapshotScope `json:"scope"`
	Complete bool             `json:"complete"`
	Points   []core.DataPoint `json:"points"`
}

type tagSnapshotScope struct {
	Driver string `json:"driver"`
}

const (
	pointListProfile = "application/json; profile=corec-point-list"
	pointListLimit   = 50
)

// A bounded listing has no points or complete field. It cannot be consumed
// as an authoritative snapshot by reconciliation or control preflight.
type pointList struct {
	Scope     tagSnapshotScope `json:"scope"`
	Matched   int              `json:"matched"`
	Truncated bool             `json:"truncated"`
	Items     []core.DataPoint `json:"items"`
}

func pointLess(a, b *core.DataPoint) bool {
	if a.Driver != b.Driver {
		return a.Driver < b.Driver
	}
	if a.Device != b.Device {
		return a.Device < b.Device
	}
	return a.Tag < b.Tag
}

// Keep the same prefix as the full snapshot without sorting the remaining rows.
func orderedPoints(points []core.DataPoint, limit int) []core.DataPoint {
	first := points[:min(limit, len(points))]
	sort.Slice(first, func(i, j int) bool { return pointLess(&first[i], &first[j]) })
	if len(first) == 0 {
		return first
	}
	last := &first[len(first)-1]
	for i := len(first); i < len(points); i++ {
		if !pointLess(&points[i], last) {
			continue
		}
		idx := sort.Search(len(first), func(j int) bool { return !pointLess(&first[j], &points[i]) })
		copy(first[idx+1:], first[idx:])
		first[idx] = points[i]
	}
	return first
}

func getTagSnapshot(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	driver := query.Get("driver")
	if err != nil || (len(query) != 0 && (len(query) != 1 || len(query["driver"]) != 1 || driver == "")) {
		renderError(w, r, http.StatusBadRequest, "expected no query or a single nonempty driver")
		return
	}
	e := getEngine()
	provider, ok := e.(core.PointSnapshotProvider)
	if !ok {
		renderError(w, r, http.StatusNotImplemented, "point snapshots unavailable")
		return
	}
	points := provider.LatestPoints(driver)
	if points == nil {
		points = []core.DataPoint{}
	}
	total := len(points)
	// Both representations classify freshness at snapshot acquisition, not
	// after a potentially much longer sort of the complete response.
	threshold := e.StaleThreshold()
	cutoff := time.Now().Add(-threshold)
	list := r.Header.Get("Accept") == pointListProfile
	if list {
		points = orderedPoints(points, pointListLimit)
	} else {
		points = orderedPoints(points, total)
	}
	if threshold > 0 {
		for i := range points {
			if points[i].Timestamp.Before(cutoff) {
				points[i].IsStale = true
			}
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Add("Vary", "Accept")
	scope := tagSnapshotScope{Driver: driver}
	if list {
		render(w, r, http.StatusOK, pointList{Scope: scope, Matched: total, Truncated: total > len(points), Items: points})
		return
	}
	render(w, r, http.StatusOK, tagSnapshot{Scope: scope, Complete: true, Points: points})
}
