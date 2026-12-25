package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/CoreC-Dev/CoreC/common/testutil"
	"github.com/CoreC-Dev/CoreC/core"
	"github.com/CoreC-Dev/CoreC/engine"
	"github.com/CoreC-Dev/CoreC/log"
	"github.com/coder/websocket"
)

func TestE2E_PointSnapshot(t *testing.T) {
	log.Init(0, "text")
	driverA, _ := startPointPLC(t, "plc-a", 111)
	driverB, plcB := startPointPLC(t, "plc-b", 222)
	eng := engine.New()
	if err := eng.Start(t.Context(), &core.Config{
		Global:  core.GlobalConfig{LogLevel: "error"},
		Drivers: []core.DriverConfig{driverA, driverB},
	}); err != nil {
		t.Fatal(err)
	}
	defer eng.Stop()
	if !testutil.WaitFor(5*time.Second, func() bool {
		return eng.LatestValues("plc-a")["temp"].Value == uint16(111) &&
			eng.LatestValues("plc-b")["temp"].Value == uint16(222)
	}) {
		t.Fatalf("missing initial PLC readings: a=%v b=%v", eng.LatestValues("plc-a"), eng.LatestValues("plc-b"))
	}

	api := startAPIListener(t, eng)
	defer api.close(t)
	var legacy struct {
		Tags map[string]core.DataPoint `json:"tags"`
	}
	if err := json.Unmarshal(api.get(t, "/tags"), &legacy); err != nil {
		t.Fatal(err)
	}
	values := map[string]uint16{"plc-a": 111, "plc-b": 222}
	winner := legacy.Tags["temp"]
	if want, ok := values[winner.Driver]; !ok || len(legacy.Tags) != 1 || winner.Value != want {
		t.Fatalf("expected a single surviving temp value, got %v", legacy.Tags)
	}

	dir := os.Getenv("COREC_DELIVERY_FIXTURES")
	writeFixture(t, dir, "points.json", api.snapshot(t, values))
	writeFixture(t, dir, "point-update.json", api.updatePoint(t, plcB, 333))
	if err := eng.RemoveDriver("plc-b"); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, dir, "points-removed.json", api.snapshot(t, map[string]uint16{"plc-a": 111}))
}

func startPointPLC(t *testing.T, name string, value uint16) (core.DriverConfig, *modbusHandler) {
	t.Helper()
	plc := &modbusHandler{holding: map[uint16]uint16{0: value}}
	server, port := startModbusServer(t, plc)
	t.Cleanup(func() { server.Stop() })
	return core.DriverConfig{
		Name: name,
		Type: "modbus-tcp",
		Settings: map[string]any{
			"host": "127.0.0.1", "port": port, "slave-id": 1, "timeout": "2s",
		},
		Tags: []core.TagConfig{{Name: "temp", Address: "40001", Type: "uint16", Interval: "50ms"}},
	}, plc
}

func (api fixtureAPI) snapshot(t *testing.T, want map[string]uint16) []byte {
	t.Helper()
	raw := api.get(t, "/tags/snapshot")
	var snapshot struct {
		Scope    map[string]string `json:"scope"`
		Complete bool              `json:"complete"`
		Points   []core.DataPoint  `json:"points"`
	}
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	if driver, ok := snapshot.Scope["driver"]; !ok || driver != "" || !snapshot.Complete || len(snapshot.Points) != len(want) {
		t.Fatalf("expected a complete global snapshot of %v, got %s", want, raw)
	}
	seen := make(map[string]bool)
	for i := range snapshot.Points {
		p := &snapshot.Points[i]
		value, ok := want[p.Driver]
		if !ok || seen[p.Driver] || p.Device != "" || p.Tag != "temp" || p.Value != value {
			t.Fatalf("expected one temp value per PLC %v, got %s", want, raw)
		}
		seen[p.Driver] = true
	}
	return raw
}

func (api fixtureAPI) updatePoint(t *testing.T, plc *modbusHandler, value uint16) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stream, res, err := websocket.Dial(ctx, "ws://"+api.addr+"/tags/stream?driver=plc-b", &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + api.secret}},
	})
	if res != nil && res.Body != nil {
		defer res.Body.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close(websocket.StatusNormalClosure, "")
	plc.mu.Lock()
	plc.holding[0] = value
	plc.mu.Unlock()
	for {
		kind, message, err := stream.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var point core.DataPoint
		if err := json.Unmarshal(message, &point); err != nil {
			t.Fatal(err)
		}
		if kind != websocket.MessageText || point.Driver != "plc-b" || point.Tag != "temp" || point.Device != "" {
			t.Fatalf("unexpected frame for plc-b: %s", message)
		}
		if point.Value == value {
			return message
		}
	}
}
