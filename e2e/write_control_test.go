package e2e

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
	"github.com/CoreC-Dev/CoreC/engine"
)

func TestWriteCorrelationToLoopbackRegister(t *testing.T) {
	handler := &modbusHandler{holding: map[uint16]uint16{0: 1}}
	server, port := startModbusServer(t, handler)
	defer server.Stop()
	eng := engine.New()
	cfg := &core.Config{Drivers: []core.DriverConfig{{
		Name: "plc", Type: "modbus-tcp",
		Settings: map[string]any{"host": "127.0.0.1", "port": port, "slave-id": 1, "timeout": "2s"},
		Tags:     []core.TagConfig{{Name: "val", Type: "uint16", Address: "40001", Scale: 0.1, Protect: "write-only"}},
	}}}
	if err := eng.Start(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	defer eng.Stop()
	api := startAPIListener(t, eng)
	defer api.close(t)
	client := &http.Client{Timeout: 3 * time.Second}
	post := func(payload string, status int, want bool, register uint16) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+api.addr+"/write", strings.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+api.secret)
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var got core.WriteResult
		if err := json.NewDecoder(res.Body).Decode(&got); err != nil || res.StatusCode != status || got.Success != want || (status == 200 && got.RequestID != "id") || (!want && got.Error == "") {
			t.Fatalf("status %d: %+v err=%v", res.StatusCode, got, err)
		}
		handler.mu.Lock()
		defer handler.mu.Unlock()
		if handler.holding[0] != register {
			t.Fatalf("register=%d want %d", handler.holding[0], register)
		}
	}
	const base = `{"driver":"plc","tag":"val","type":"uint16","value":120,"request_id":"id","source":"command","remote":"spoofed"`
	post(base+`,"device":"other"}`, 400, false, 1)
	post(strings.Replace(base, `"val"`, `"missing"`, 1)+`}`, 200, false, 1)
	post(base+`,"raw":true}`, 200, true, 120)
	post(base+`}`, 200, true, 1200)
	if len(eng.DeadLetterEntries()) != 0 {
		t.Fatal("HTTP commands must not be dead-lettered")
	}
	checkLoopbackHistory(t, api)
	var list struct{ Drivers []core.DriverStatus }
	if err := json.Unmarshal(api.get(t, "/drivers"), &list); err != nil || len(list.Drivers) != 1 || list.Drivers[0].WriteRevision == "" {
		t.Fatalf("driver revision missing: %+v, %v", list, err)
	}
	reviewed := base + `,"raw":true,"write_revision":"` + list.Drivers[0].WriteRevision + `"}`
	if err := eng.AddDriver(cfg.Drivers[0]); err != nil {
		t.Fatal(err)
	}
	post(reviewed, http.StatusPreconditionFailed, false, 1200)
	if err := json.Unmarshal(api.get(t, "/drivers"), &list); err != nil || len(list.Drivers) != 1 {
		t.Fatalf("replaced driver unavailable: %v", err)
	}
	post(base+`,"raw":true,"write_revision":"`+list.Drivers[0].WriteRevision+`"}`, http.StatusOK, true, 120)
}

func checkLoopbackHistory(t *testing.T, api fixtureAPI) {
	t.Helper()
	var history struct {
		Writes       []core.WriteAuditEntry
		Total, Count int
		HasMore      bool `json:"has_more"`
	}
	data := api.get(t, "/write/history?request_id=id&limit=3")
	if err := json.Unmarshal(data, &history); err != nil || history.Total != 4 || history.Count != 3 || !history.HasMore || len(history.Writes) != 3 {
		t.Fatalf("history: %s err=%v", data, err)
	}
	for i := range history.Writes {
		e := &history.Writes[i]
		if e.RequestID != "id" || e.Source != "api" || !strings.HasPrefix(e.Remote, "127.0.0.1:") || e.Value != uint16(120) || e.Raw != (i == 1) || e.Success != (i < 2) {
			t.Fatalf("attempt %d: %+v", i, e)
		}
	}
}
