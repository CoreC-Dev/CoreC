package route

import (
	"net/http"
	"strconv"
	"strings"
)

const (
	defaultCatalogLimit = 200
	maxCatalogLimit     = 500
)

// catalogTag is one configured point, as an operator or an assistant needs to
// see it while wiring a device: where it lives, how it is read, and whether it
// may be written. Values are deliberately absent; those come from /tags.
type catalogTag struct {
	Driver   string  `json:"driver"`
	Name     string  `json:"name"`
	Address  string  `json:"address"`
	Type     string  `json:"type"`
	Group    string  `json:"group,omitempty"`
	Interval string  `json:"interval,omitempty"`
	Scale    float64 `json:"scale,omitempty"`
	Offset   float64 `json:"offset,omitempty"`
	DeadBand float64 `json:"deadband,omitempty"`
	Protect  string  `json:"protect,omitempty"`
}

type catalogResponse struct {
	Tags       []catalogTag `json:"tags"`
	Total      int          `json:"total"`
	NextCursor string       `json:"next_cursor,omitempty"`
}

// getTagsCatalog serves GET /tags/catalog: the configured point inventory,
// paginated, without values and without driver/transport settings. It is the
// read-only counterpart of the config projection for point-level questions.
func getTagsCatalog(w http.ResponseWriter, r *http.Request) {
	if GetConfigFunc == nil {
		renderError(w, r, http.StatusServiceUnavailable, "no active configuration")
		return
	}
	cfg := GetConfigFunc()
	if cfg == nil {
		renderError(w, r, http.StatusServiceUnavailable, "no active configuration")
		return
	}

	q := r.URL.Query()
	driverFilter := strings.TrimSpace(q.Get("driver"))
	limit := defaultCatalogLimit
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			renderError(w, r, http.StatusBadRequest, "limit must be a positive integer")
			return
		}
		limit = min(n, maxCatalogLimit)
	}
	offset := 0
	if raw := strings.TrimSpace(q.Get("cursor")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			renderError(w, r, http.StatusBadRequest, "cursor must be a non-negative integer")
			return
		}
		offset = n
	}

	// Flatten in config order so a cursor stays meaningful across pages of one
	// configuration.
	all := make([]catalogTag, 0, 64)
	for i := range cfg.Drivers {
		d := &cfg.Drivers[i]
		if driverFilter != "" && d.Name != driverFilter {
			continue
		}
		for j := range d.Tags {
			t := &d.Tags[j]
			all = append(all, catalogTag{
				Driver:   d.Name,
				Name:     t.Name,
				Address:  t.Address,
				Type:     t.Type,
				Group:    t.Group,
				Interval: t.Interval,
				Scale:    t.Scale,
				Offset:   t.Offset,
				DeadBand: t.DeadBand,
				Protect:  t.Protect,
			})
		}
	}

	if offset > len(all) {
		offset = len(all)
	}
	end := min(offset+limit, len(all))
	resp := catalogResponse{Tags: all[offset:end], Total: len(all)}
	if end < len(all) {
		resp.NextCursor = strconv.Itoa(end)
	}
	render(w, r, http.StatusOK, resp)
}
