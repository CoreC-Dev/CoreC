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
	if threshold := e.StaleThreshold(); threshold > 0 {
		cutoff := time.Now().Add(-threshold)
		for i := range points {
			if points[i].Timestamp.Before(cutoff) {
				points[i].IsStale = true
			}
		}
	}
	sort.Slice(points, func(i, j int) bool {
		a, b := &points[i], &points[j]
		if a.Driver != b.Driver {
			return a.Driver < b.Driver
		}
		if a.Device != b.Device {
			return a.Device < b.Device
		}
		return a.Tag < b.Tag
	})
	w.Header().Set("Cache-Control", "no-store")
	render(w, r, http.StatusOK, tagSnapshot{Scope: tagSnapshotScope{Driver: driver}, Complete: true, Points: points})
}
