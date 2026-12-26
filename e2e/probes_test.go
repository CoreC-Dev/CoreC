package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
	"github.com/CoreC-Dev/CoreC/engine"
	"github.com/CoreC-Dev/CoreC/log"
)

type probeResponse struct {
	OK        bool   `json:"ok"`
	Connected bool   `json:"connected"`
	State     string `json:"state"`
	Error     string `json:"error"`
	Outcome   string `json:"outcome"`
	Message   string `json:"message"`
}

func (api fixtureAPI) probe(t *testing.T, path, body string, wantStatus int) probeResponse {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+api.addr+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+api.secret)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 8 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var result probeResponse
	if err := json.NewDecoder(res.Body).Decode(&result); err != nil || res.StatusCode != wantStatus {
		t.Fatalf("%s: status=%s body=%+v err=%v", path, res.Status, result, err)
	}
	return result
}

func TestE2E_DriverProbeRequiresConnection(t *testing.T) {
	log.Init(0, "text")
	eng := engine.New()
	api := startAPIListener(t, eng)
	defer api.close(t)
	plc := &modbusHandler{holding: map[uint16]uint16{0: 123}, reads: map[uint16]uint64{}}
	server, port := startModbusServer(t, plc)
	body := fmt.Sprintf(`{"type":"modbus-tcp","settings":{"host":"127.0.0.1","port":%d,"timeout":"1s"}}`, port)
	up := api.probe(t, "/drivers/test", body, http.StatusOK)
	server.Stop()
	if !up.OK || !up.Connected || up.State != "connected" {
		t.Fatalf("listening PLC: %+v", up)
	}
	down := api.probe(t, "/drivers/test", body, http.StatusOK)
	if down.OK || down.Connected || down.State != "connecting" || down.Error == "" {
		t.Fatalf("closed port: %+v", down)
	}
	plc.mu.Lock()
	defer plc.mu.Unlock()
	if len(plc.reads) != 0 || len(plc.holding) != 1 || plc.holding[0] != 123 {
		t.Fatal("connection test must not read or write registers")
	}
}

func TestE2E_TransportProbeReceipts(t *testing.T) {
	log.Init(0, "text")
	var hits atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer receiver.Close()
	eng := engine.New()
	if err := eng.Start(t.Context(), &core.Config{
		Global: core.GlobalConfig{LogLevel: "error"},
		Transports: []core.TransportConfig{
			{Name: "alerts", Type: "notify", Settings: map[string]any{
				"channel": "webhook", "url": receiver.URL + "/private-token?key=secret", "cooldown": "5m",
			}},
			{Name: "data", Type: "http", Settings: map[string]any{"url": receiver.URL}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	defer eng.Stop()
	api := startAPIListener(t, eng)
	defer api.close(t)
	var detail struct {
		Target string `json:"test_target"`
		ID     string `json:"test_target_id"`
	}
	if err := json.Unmarshal(api.get(t, "/transports/alerts"), &detail); err != nil || detail.ID == "" || detail.Target != receiver.Listener.Addr().String() {
		t.Fatalf("expected public receiver host and instance ID: %+v err=%v", detail, err)
	}
	path := "/transports/alerts/test?target_id="
	api.probe(t, path+"outdated", "", http.StatusConflict)
	if hits.Load() != 0 {
		t.Fatal("sent after target changed")
	}
	for _, want := range []struct {
		path, outcome string
		ok            bool
		hits          int32
	}{
		{path + detail.ID, "rejected", false, 1},
		{path + detail.ID, "sent", true, 2},
		{path + detail.ID, "suppressed", false, 2},
		{"/transports/alerts/test", "suppressed", false, 2},
		{"/transports/data/test", "accepted", true, 3},
	} {
		got := api.probe(t, want.path, "", http.StatusOK)
		if got.Outcome != want.outcome || got.OK != want.ok || hits.Load() != want.hits || got.Message == "" {
			t.Fatalf("want %+v, got %+v, hits %d", want, got, hits.Load())
		}
	}
}
