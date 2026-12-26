package route

import (
	"context"
	"net/http"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
	"github.com/go-chi/chi/v5"
)

func getTransports(w http.ResponseWriter, r *http.Request) {
	var tm core.TransportManager = getEngine()
	render(w, r, http.StatusOK, map[string]any{"transports": tm.ListTransports()})
}

// Notification transports can distinguish a channel acknowledgement from a
// successful no-op. A target ID binds a confirmation to the running instance.
type notificationPublisher interface {
	TestTarget() (label, id string)
	PublishWithOutcome(context.Context, core.DataPoint) (string, error)
}

type transportDetail struct {
	core.TransportStatus
	TestTarget   string `json:"test_target,omitempty"`
	TestTargetID string `json:"test_target_id,omitempty"`
}

func getTransport(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	var tm core.TransportManager = getEngine()
	statuses := tm.ListTransports()
	for i := range statuses {
		if statuses[i].Name == name {
			detail := transportDetail{TransportStatus: statuses[i]}
			if detail.Type == "notify" {
				transport, _ := tm.GetTransport(name)
				if publisher, ok := transport.(notificationPublisher); ok {
					detail.TestTarget, detail.TestTargetID = publisher.TestTarget()
				}
			}
			render(w, r, http.StatusOK, detail)
			return
		}
	}
	renderError(w, r, http.StatusNotFound, "transport not found")
}

// testTransport publishes one real synthetic point. A generic Publish
// acknowledgement does not prove that an external receiver accepted it.
func testTransport(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	var tm core.TransportManager = getEngine()
	transport, ok := tm.GetTransport(name)
	if !ok {
		renderError(w, r, http.StatusNotFound, "transport not found")
		return
	}
	publisher, notify := transport.(notificationPublisher)
	if r.URL.Query().Has("target_id") {
		var id string
		if notify {
			_, id = publisher.TestTarget()
		}
		if id == "" || r.URL.Query().Get("target_id") != id {
			renderError(w, r, http.StatusConflict, "test target changed; review the receiver again")
			return
		}
	}
	testPoint := core.DataPoint{
		Driver:    "test",
		Device:    "test",
		Tag:       "test-notification",
		Value:     1,
		Type:      core.TypeInt16,
		Quality:   core.QualityGood,
		Timestamp: time.Now(),
		Metadata:  map[string]string{"rule": "test"},
	}
	outcome := "unknown"
	if notify {
		outcome, _ = publisher.PublishWithOutcome(r.Context(), testPoint)
	} else if err := transport.Publish(r.Context(), testPoint); err == nil {
		outcome = "accepted"
	}
	// Network errors may contain credentials or private webhook URLs.
	message := map[string]string{
		"sent":       "notification accepted by the channel",
		"accepted":   "test point accepted by the transport; external delivery unverified",
		"suppressed": "test notification suppressed by cooldown",
		"rejected":   "notification rejected by the receiver",
		"unknown":    "delivery unconfirmed; check the receiver before retrying",
	}
	render(w, r, http.StatusOK, map[string]any{
		"ok": outcome == "sent" || outcome == "accepted", "outcome": outcome, "message": message[outcome],
	})
}
