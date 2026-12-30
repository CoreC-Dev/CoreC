package route

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

// annotateStaleness copies non-empty snapshots when annotation is enabled.
// The cache may share a snapshot across concurrent requests.
func annotateStaleness(tags map[string]core.DataPoint, threshold time.Duration) map[string]core.DataPoint {
	if threshold <= 0 || len(tags) == 0 {
		return tags
	}
	cutoff := time.Now().Add(-threshold)
	result := make(map[string]core.DataPoint, len(tags))
	for k := range tags {
		dp := tags[k]
		if dp.Timestamp.Before(cutoff) {
			dp.IsStale = true
		}
		result[k] = dp
	}
	return result
}

// getAllTags reads values and the staleness threshold from the same engine instance.
func getAllTags(w http.ResponseWriter, r *http.Request) {
	e := getEngine()
	var da core.DataAccessor = e
	var sp core.StatsProvider = e
	q := r.URL.Query()
	tags := annotateStaleness(da.LatestValues(q.Get("driver")), sp.StaleThreshold())
	if p := q.Get("prefix"); p != "" {
		filtered := make(map[string]core.DataPoint, len(tags))
		for k := range tags {
			if strings.HasPrefix(k, p) {
				filtered[k] = tags[k]
			}
		}
		tags = filtered
	}
	if t := q.Get("tag"); t != "" {
		filtered := make(map[string]core.DataPoint, len(tags))
		for k := range tags {
			if strings.Contains(k, t) {
				filtered[k] = tags[k]
			}
		}
		tags = filtered
	}
	render(w, r, http.StatusOK, map[string]any{"tags": tags, "complete": false})
}

func writeTag(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(limitedBody(r).Body)
	if err != nil {
		renderInternalError(w, r, err)
		return
	}
	var cmd core.WriteCommand
	if err := json.Unmarshal(body, &cmd); err != nil {
		slog.Info("tag write rejected",
			"method", r.Method,
			"path", r.URL.Path,
			"remote", r.RemoteAddr,
			"error", err)
		renderError(w, r, http.StatusBadRequest, err.Error())
		return
	}

	// Stamp the audit provenance at the trust boundary: this write came
	// from the control-plane API, and the caller's address is recorded
	// for the write audit history (GET /write/history). Both fields are
	// set after decoding, so a client cannot mislabel the audit trail by
	// sending source/remote in the request body.
	cmd.Source = "api"
	cmd.Remote = r.RemoteAddr

	var da core.DataAccessor = getEngine()
	res, err := da.WriteTag(r.Context(), cmd)
	if err != nil {
		// Distinguish client errors (wrong driver/tag name, write-protected
		// tag, pacing refusal) from server errors (internal processing
		// failure). Pacing is identified by the sentinel — a stable,
		// non-string signal — and answers 429 + Retry-After: the command is
		// valid, the device just will not take another write yet. "not found",
		// "not connected" and "read-only" are client-actionable (400) with the
		// reason; other errors are 500 with a generic message to avoid leaking
		// internals.
		errMsg := err.Error()
		slog.Error("tag write failed",
			"method", r.Method,
			"path", r.URL.Path,
			"driver", cmd.Driver,
			"tag", cmd.Tag,
			"remote", r.RemoteAddr,
			"error", err)
		switch {
		case res != nil && res.OutcomeUnknown:
			renderInternalError(w, r, err)
		case errors.Is(err, core.ErrWriteRouteChanged):
			renderError(w, r, http.StatusPreconditionFailed, core.ErrWriteRouteChanged.Error())
		case errors.Is(err, core.ErrWritePaced):
			// The command is valid; the device is busy. Tell the client to
			// back off rather than treating it as a malformed request.
			w.Header().Set("Retry-After", "1")
			renderError(w, r, http.StatusTooManyRequests, errMsg)
		case errors.Is(err, core.ErrInvalidWrite), strings.Contains(errMsg, "not found"), strings.Contains(errMsg, "not connected"),
			strings.Contains(errMsg, "read-only"):
			renderError(w, r, http.StatusBadRequest, errMsg)
		default:
			renderInternalError(w, r, err)
		}
		return
	}

	if res == nil {
		renderInternalError(w, r, errors.New("write returned no result"))
		return
	}
	// The driver can refuse an individual write without returning a Go
	// error. Report its outcome, never the process-sensitive value.
	message := "tag written"
	if res.OutcomeUnknown {
		message = "tag write outcome unknown"
	} else if !res.Success {
		message = "tag write refused"
	}
	slog.Info(message,
		"method", r.Method,
		"path", r.URL.Path,
		"driver", cmd.Driver,
		"tag", cmd.Tag,
		"success", res.Success,
		"remote", r.RemoteAddr)

	result := *res
	result.RequestID = cmd.RequestID
	render(w, r, http.StatusOK, result)
}

// getFailedWrites returns dead-lettered transport commands. The default
// source is the engine queue. With ?source=ingress it instead serves
// commands dropped at transport ingress (e.g. an MQTT command arriving
// while the command channel was full), which the transports keep in
// their own bounded stores (a drop counter alone gives no queryable
// detail of what was dropped and why).
func getFailedWrites(w http.ResponseWriter, r *http.Request) {
	eng := getEngine()
	entries, err := deadLetterEntriesForSource(eng, r)
	if err != nil {
		renderError(w, r, http.StatusBadRequest, err.Error())
		return
	}

	q := r.URL.Query()
	driver, tag := q.Get("driver"), q.Get("tag")
	filtered := make([]core.DeadLetterEntry, 0, len(entries))
	for i := range entries {
		cmd := &entries[i].Command
		if (driver == "" || cmd.Driver == driver) && (tag == "" || cmd.Tag == tag) {
			filtered = append(filtered, entries[i])
		}
	}
	response := map[string]any{"failed_writes": filtered, "count": len(filtered)}
	if p, ok := eng.(core.CommandRetryProvider); ok {
		response["command_retry_count"] = p.CommandRetryCount()
	}
	render(w, r, http.StatusOK, response)
}

// batchWrite executes a list of write commands one by one. The response
// mirrors the request order; per-command errors are verbatim
// (driver-not-found etc.).
func batchWrite(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(limitedBody(r).Body)
	if err != nil {
		renderInternalError(w, r, err)
		return
	}
	// Decode every element before dispatch. A malformed command must not
	// trigger a partially executed batch.
	var req struct {
		Writes []json.RawMessage `json:"writes"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		renderError(w, r, http.StatusBadRequest, err.Error())
		return
	}
	if len(req.Writes) == 0 {
		renderError(w, r, http.StatusBadRequest, "writes is required and must not be empty")
		return
	}
	const maxBatchWrites = 128
	if len(req.Writes) > maxBatchWrites {
		renderError(w, r, http.StatusBadRequest,
			fmt.Sprintf("batch too large: %d writes (max %d); split into multiple requests", len(req.Writes), maxBatchWrites))
		return
	}

	commands := make([]core.WriteCommand, len(req.Writes))
	for i, raw := range req.Writes {
		if err := json.Unmarshal(raw, &commands[i]); err != nil {
			renderError(w, r, http.StatusBadRequest, fmt.Sprintf("writes[%d]: %s", i, err))
			return
		}
	}
	var da core.DataAccessor = getEngine()
	results := make([]core.WriteResult, len(commands))
	succeeded := 0
	for i := range commands {
		cmd := commands[i]
		// Neither provenance field may come from the decoded batch item.
		cmd.Source = "api-batch"
		cmd.Remote = r.RemoteAddr
		res, err := da.WriteTag(r.Context(), cmd)
		switch {
		case err != nil:
			results[i] = core.WriteResult{Error: err.Error(), OutcomeUnknown: res != nil && res.OutcomeUnknown}
		case res != nil:
			results[i] = *res
			if res.Success {
				succeeded++
			}
		default:
			results[i] = core.WriteResult{Error: "no result returned", OutcomeUnknown: true}
		}
		results[i].RequestID = cmd.RequestID
	}

	status := http.StatusOK
	if succeeded == 0 {
		// No confirmed item. Each result distinguishes a refusal from a missing ACK.
		status = http.StatusUnprocessableEntity
	}
	render(w, r, status, map[string]any{
		"results":   results,
		"succeeded": succeeded,
		"failed":    len(req.Writes) - succeeded,
	})
}

// deadLetterEntriesForSource resolves the ?source= query parameter to
// the right dead-letter store. The default (engine) path uses the
// StatsProvider role; source=ingress type-asserts the optional
// IngressDeadLetterProvider role. Unknown source values are rejected
// rather than silently falling back to the engine queue.
func deadLetterEntriesForSource(eng core.Engine, r *http.Request) ([]core.DeadLetterEntry, error) {
	switch source := r.URL.Query().Get("source"); source {
	case "", "engine":
		var sp core.StatsProvider = eng
		return sp.DeadLetterEntries(), nil
	case "ingress":
		if provider, ok := eng.(core.IngressDeadLetterProvider); ok && provider != nil {
			return provider.IngressDeadLetters(), nil
		}
		// Engine without ingress dead-letter support: an empty list,
		// indistinguishable from "no drops" (same shape as the mock
		// engines in tests).
		return nil, nil
	default:
		return nil, fmt.Errorf("unknown source %q (valid: engine, ingress)", source)
	}
}
