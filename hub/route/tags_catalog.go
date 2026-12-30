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

	// Count every matching driver, but project only the requested page.
	resp := catalogResponse{Tags: make([]catalogTag, 0, min(limit, 64))}
	for i := range cfg.Drivers {
		d := &cfg.Drivers[i]
		if driverFilter != "" && d.Name != driverFilter {
			continue
		}
		start := max(offset-resp.Total, 0)
		resp.Total += len(d.Tags)
		if start >= len(d.Tags) || len(resp.Tags) == limit {
			continue
		}
		count := min(len(d.Tags)-start, limit-len(resp.Tags))
		for j := range count {
			t := &d.Tags[start+j]
			resp.Tags = append(resp.Tags, catalogTag{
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

	if end := offset + len(resp.Tags); end < resp.Total {
		resp.NextCursor = strconv.Itoa(end)
	}
	render(w, r, http.StatusOK, resp)
}
