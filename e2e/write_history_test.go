package e2e

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
	"github.com/CoreC-Dev/CoreC/engine"
)

// TestWriteHistoryContract records failed HTTP attempts without connecting to
// any device. The Dashboard reads the unmodified authenticated GET response.
func TestWriteHistoryContract(t *testing.T) {
	api := startAPIListener(t, engine.New())
	defer api.close(t)
	client := &http.Client{Timeout: 3 * time.Second}
	for _, tc := range []struct {
		path, body string
		status     int
	}{
		{
			path:   "/write",
			body:   `{"driver":"unconfigured","tag":"single","type":"string","value":"private-single","source":"command","remote":"spoofed"}`,
			status: http.StatusBadRequest,
		},
		{
			path:   "/write/batch",
			body:   `{"writes":[{"driver":"unconfigured","tag":"batch","type":"string","value":"private-batch","source":"api","remote":"spoofed"}]}`,
			status: http.StatusUnprocessableEntity,
		},
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+api.addr+tc.path, strings.NewReader(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+api.secret)
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != tc.status {
			t.Fatalf("POST %s: got %d, want %d", tc.path, res.StatusCode, tc.status)
		}
	}

	raw := api.get(t, "/write/history?limit=100")
	var history struct {
		Writes []core.WriteAuditEntry `json:"writes"`
		Count  int                    `json:"count"`
	}
	if err := json.Unmarshal(raw, &history); err != nil {
		t.Fatal(err)
	}
	if history.Count != 2 || len(history.Writes) != 2 {
		t.Fatalf("expected both attempts in history: %s", raw)
	}
	for i, want := range []struct{ tag, source string }{{"batch", "api-batch"}, {"single", "api"}} {
		got := &history.Writes[i]
		host, _, err := net.SplitHostPort(got.Remote)
		if err != nil || host != "127.0.0.1" || got.Tag != want.tag || got.Source != want.source ||
			got.Timestamp.IsZero() || got.Success || got.Error == "" || got.Value != "private-"+want.tag {
			t.Fatalf("writes[%d]: want failed %s attempt from %s, got %+v", i, want.tag, want.source, got)
		}
	}
	writeFixture(t, os.Getenv("COREC_DELIVERY_FIXTURES"), "write-history.json", raw)
}
