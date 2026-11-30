package route

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"

	"github.com/CoreC-Dev/CoreC/core"
)

const (
	maxIngestPreviewPayload = 64 << 10
	maxIngestPreviewTopic   = 4 << 10
)

var ingestPreviewState struct {
	sync.RWMutex
	previewer core.IngestPreviewer
}

// SetIngestPreviewer injects a pure parser adapter at the composition root.
// It is independent of the engine and does not create a transport instance.
func SetIngestPreviewer(previewer core.IngestPreviewer) {
	ingestPreviewState.Lock()
	defer ingestPreviewState.Unlock()
	ingestPreviewState.previewer = previewer
}

func getIngestPreviewer() core.IngestPreviewer {
	ingestPreviewState.RLock()
	defer ingestPreviewState.RUnlock()
	return ingestPreviewState.previewer
}

type ingestPreviewRequest struct {
	Parser  map[string]any `json:"parser"`
	Payload *string        `json:"payload"`
	Topic   string         `json:"topic"`
}

func previewIngest(w http.ResponseWriter, r *http.Request) {
	var req ingestPreviewRequest
	decoder := json.NewDecoder(limitedBody(r).Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		renderIngestDecodeError(w, r, err)
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		if err == nil {
			err = errors.New("request must contain one JSON object")
		}
		renderIngestDecodeError(w, r, err)
		return
	}
	if req.Payload == nil {
		renderError(w, r, http.StatusBadRequest, "payload is required and must be a string")
		return
	}
	if len(*req.Payload) > maxIngestPreviewPayload || len(req.Topic) > maxIngestPreviewTopic {
		renderError(w, r, http.StatusRequestEntityTooLarge, "payload or topic exceeds ingest preview limit")
		return
	}

	previewer := getIngestPreviewer()
	if previewer == nil {
		renderError(w, r, http.StatusNotImplemented, "ingest preview is not configured")
		return
	}
	point, err := previewer.PreviewIngest(req.Parser, []byte(*req.Payload), req.Topic)
	if err != nil {
		renderError(w, r, http.StatusBadRequest, err.Error())
		return
	}
	// Raw parsers can produce non-finite floats. Reject before writing the
	// response status rather than emitting a successful but invalid JSON body.
	encoded, err := json.Marshal(point)
	if err != nil {
		renderError(w, r, http.StatusBadRequest, "parsed point cannot be represented as JSON")
		return
	}
	render(w, r, http.StatusOK, map[string]json.RawMessage{"point": encoded})
}

func renderIngestDecodeError(w http.ResponseWriter, r *http.Request, err error) {
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		renderError(w, r, http.StatusRequestEntityTooLarge, "ingest preview request exceeds body limit")
		return
	}
	renderError(w, r, http.StatusBadRequest, "invalid ingest preview request")
}
