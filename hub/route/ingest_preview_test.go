package route

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/CoreC-Dev/CoreC/core"
)

type ingestPreviewMock struct {
	calls    int
	settings map[string]any
	payload  string
	topic    string
	point    core.DataPoint
	err      error
}

func (m *ingestPreviewMock) PreviewIngest(settings map[string]any, payload []byte, topic string) (core.DataPoint, error) {
	m.calls++
	m.settings, m.payload, m.topic = settings, string(payload), topic
	return m.point, m.err
}

func withIngestPreviewer(t *testing.T, previewer core.IngestPreviewer) {
	t.Helper()
	previous := getIngestPreviewer()
	SetIngestPreviewer(previewer)
	t.Cleanup(func() { SetIngestPreviewer(previous) })
}

func ingestRequest(body string) *http.Request {
	return httptest.NewRequest(http.MethodPost, "/ingest/preview", strings.NewReader(body))
}

func TestIngestPreviewUsesPurePortWithoutEngine(t *testing.T) {
	previewer := &ingestPreviewMock{point: core.DataPoint{Driver: "gw", Tag: "counter", Type: core.TypeInt64, Value: int64(9007199254740993)}}
	withIngestPreviewer(t, previewer)
	previous := getEngine()
	SetEngine(nil)
	t.Cleanup(func() { SetEngine(previous) })

	router := router(context.Background(), "", nil, 0, false, false)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, ingestRequest(`{"parser":{"type":"raw","driver":"gw","data-type":"int64"},"payload":"9007199254740993","topic":"plant/counter"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if previewer.calls != 1 || previewer.payload != "9007199254740993" || previewer.topic != "plant/counter" || !reflect.DeepEqual(previewer.settings, map[string]any{"type": "raw", "driver": "gw", "data-type": "int64"}) {
		t.Fatalf("port request = %+v", previewer)
	}
	var response struct {
		Point core.DataPoint `json:"point"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if value, ok := response.Point.Value.(int64); !ok || value != 9007199254740993 {
		t.Fatalf("response lost exact integer: %#v", response.Point)
	}
}

func TestIngestPreviewAuthentication(t *testing.T) {
	previewer := &ingestPreviewMock{}
	withIngestPreviewer(t, previewer)
	router := router(context.Background(), "api-secret", nil, 0, false, false)
	for _, token := range []string{"", "wrong", "api-secret"} {
		req := ingestRequest(`{"payload":"{}"}`)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		want := http.StatusUnauthorized
		if token == "api-secret" {
			want = http.StatusOK
		}
		if rec.Code != want {
			t.Errorf("token %q: status = %d, want %d", token, rec.Code, want)
		}
	}
	if previewer.calls != 1 {
		t.Fatalf("unauthenticated calls reached adapter: %d calls", previewer.calls)
	}
}

func TestIngestPreviewRejectsInvalidRequests(t *testing.T) {
	previewer := &ingestPreviewMock{}
	withIngestPreviewer(t, previewer)
	tests := []struct {
		name string
		body string
		code int
	}{
		{"malformed", `{`, http.StatusBadRequest},
		{"null", `null`, http.StatusBadRequest},
		{"missing payload", `{"parser":{"type":"raw"}}`, http.StatusBadRequest},
		{"null payload", `{"payload":null}`, http.StatusBadRequest},
		{"object payload", `{"payload":{}}`, http.StatusBadRequest},
		{"invalid parser", `{"payload":"1","parser":[]}`, http.StatusBadRequest},
		{"unknown field", `{"payload":"1","url":"http://device.invalid"}`, http.StatusBadRequest},
		{"multiple objects", `{"payload":"1"} {"payload":"2"}`, http.StatusBadRequest},
		{"trailing garbage", `{"payload":"1"} not JSON`, http.StatusBadRequest},
		{"large payload", `{"payload":"` + strings.Repeat("x", maxIngestPreviewPayload+1) + `"}`, http.StatusRequestEntityTooLarge},
		{"large topic", `{"payload":"1","topic":"` + strings.Repeat("x", maxIngestPreviewTopic+1) + `"}`, http.StatusRequestEntityTooLarge},
		{"large body", `{"payload":"1","parser":{"padding":"` + strings.Repeat("x", maxRequestBody) + `"}}`, http.StatusRequestEntityTooLarge},
		{"large trailing whitespace", `{"payload":"1"}` + strings.Repeat(" ", maxRequestBody), http.StatusRequestEntityTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			previewIngest(rec, ingestRequest(tt.body))
			if rec.Code != tt.code {
				t.Fatalf("status = %d, want %d, body = %s", rec.Code, tt.code, rec.Body.String())
			}
		})
	}
	if previewer.calls != 0 {
		t.Fatalf("invalid requests reached adapter: %d calls", previewer.calls)
	}
}

func TestIngestPreviewAllowsEmptyRawSampleAndBoundarySizes(t *testing.T) {
	previewer := &ingestPreviewMock{}
	withIngestPreviewer(t, previewer)
	for _, payload := range []string{"", strings.Repeat("x", maxIngestPreviewPayload)} {
		body, err := json.Marshal(map[string]any{"payload": payload, "topic": strings.Repeat("x", maxIngestPreviewTopic)})
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		previewIngest(rec, ingestRequest(string(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("boundary request status = %d, body = %s", rec.Code, rec.Body.String())
		}
	}
	if previewer.calls != 2 {
		t.Fatalf("adapter called %d times, want 2", previewer.calls)
	}
}

func TestIngestPreviewUnavailableAndParseErrors(t *testing.T) {
	withIngestPreviewer(t, nil)
	rec := httptest.NewRecorder()
	previewIngest(rec, ingestRequest(`{"payload":"sample"}`))
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("unwired preview status = %d", rec.Code)
	}

	SetIngestPreviewer(&ingestPreviewMock{err: errors.New("jsonpath parser: invalid JSON")})
	rec = httptest.NewRecorder()
	previewIngest(rec, ingestRequest(`{"payload":"sample"}`))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "jsonpath parser: invalid JSON") {
		t.Fatalf("parser error status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestIngestPreviewRejectsNonFiniteValuesBeforeSuccess(t *testing.T) {
	for _, value := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		withIngestPreviewer(t, &ingestPreviewMock{point: core.DataPoint{Type: core.TypeFloat64, Value: value}})
		rec := httptest.NewRecorder()
		previewIngest(rec, ingestRequest(`{"payload":"NaN"}`))
		if rec.Code != http.StatusBadRequest || !json.Valid(rec.Body.Bytes()) {
			t.Fatalf("non-finite result: status = %d, body = %s", rec.Code, rec.Body.String())
		}
	}
}
