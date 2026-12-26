package route

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

// getWriteHistory counts matching retained attempts before limiting the
// newest-first window. Neither count is a lifetime total.
func getWriteHistory(w http.ResponseWriter, r *http.Request) {
	auditor, ok := getEngine().(core.WriteAuditor)
	if !ok {
		renderError(w, r, http.StatusNotImplemented, "write history not supported by this engine")
		return
	}
	q := r.URL.Query()
	driver, tag, id := q.Get("driver"), q.Get("tag"), q.Get("request_id")
	if q.Has("request_id") && (len(q["request_id"]) != 1 || !core.ValidWriteRequestID(id)) {
		renderError(w, r, http.StatusBadRequest, "expected one valid request_id")
		return
	}
	var since time.Time
	if sv := q.Get("since"); sv != "" {
		var err error
		since, err = time.Parse(time.RFC3339, sv)
		if err != nil {
			renderError(w, r, http.StatusBadRequest, "since must be RFC 3339 (e.g. 2026-10-20T12:00:00Z)")
			return
		}
	}
	entries := auditor.WriteHistory()
	response := make(map[string]any)
	limit := len(entries)
	if n, err := strconv.Atoi(q.Get("limit")); err == nil && n >= 0 {
		response["limit"] = n
		limit = min(n, limit)
	}
	writes := make([]core.WriteAuditEntry, 0, limit)
	total := 0
	for i := range entries {
		e := &entries[i]
		if (id != "" && e.RequestID != id) || (driver != "" && e.Driver != driver) ||
			!strings.Contains(e.Tag, tag) || e.Timestamp.Before(since) {
			continue
		}
		total++
		if len(writes) < limit {
			writes = append(writes, *e)
		}
	}
	response["writes"] = writes
	response["count"] = len(writes)
	response["total"] = total
	response["has_more"] = total > len(writes)
	if provider, ok := auditor.(core.WriteHistoryRetentionProvider); ok {
		response["capacity"], response["persistence_configured"] = provider.WriteHistoryRetention()
	}
	render(w, r, http.StatusOK, response)
}
