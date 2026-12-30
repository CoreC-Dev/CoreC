package route

import (
	"net/http"

	"github.com/CoreC-Dev/CoreC/core"
	"github.com/go-chi/chi/v5"
)

func getDrivers(w http.ResponseWriter, r *http.Request) {
	var dm core.DriverManager = getEngine()
	render(w, r, http.StatusOK, map[string]any{"drivers": dm.ListDrivers()})
}

func getDriver(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	var dm core.DriverManager = getEngine()
	statuses := dm.ListDrivers()
	for i := range statuses {
		if statuses[i].Name == name {
			render(w, r, http.StatusOK, statuses[i])
			return
		}
	}
	renderError(w, r, http.StatusNotFound, "driver not found")
}

// getDriverTags snapshots the engine once so both reads observe the
// same engine instance.
func getDriverTags(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	e := getEngine()
	var da core.DataAccessor = e
	var sp core.StatsProvider = e
	tags := annotateStaleness(da.LatestValues(name), sp.StaleThreshold())
	render(w, r, http.StatusOK, map[string]any{"tags": tags, "complete": false})
}
