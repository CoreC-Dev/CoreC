package e2e

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/CoreC-Dev/CoreC/common/testutil"
	"github.com/CoreC-Dev/CoreC/core"
	"github.com/CoreC-Dev/CoreC/engine"
	"github.com/CoreC-Dev/CoreC/log"
	"github.com/eclipse/paho.mqtt.golang/packets"
)

type outagePoint struct {
	Tag   string `json:"tag"`
	Value int    `json:"value"`
}

// TestE2E_OutageReplay tracks wire attempts separately from accepted IDs.
// Both receivers reject before accepting; there is no lost ACK after a commit.
func TestE2E_OutageReplay(t *testing.T) {
	if testing.Short() {
		t.Skip("outage drill waits for the periodic disk replay")
	}
	log.Init(0, "text")
	plc := &modbusHandler{holding: map[uint16]uint16{0: 1}}
	server, port := startModbusServer(t, plc)
	defer server.Stop()
	setID := func(id uint16) {
		plc.mu.Lock()
		plc.holding[0] = id
		plc.mu.Unlock()
	}

	type receipt struct {
		to       string
		id       int
		accepted bool
	}
	var mu sync.Mutex
	var receipts []receipt
	down := make(map[string]bool)
	setDown := func(name string, offline bool) {
		mu.Lock()
		down[name] = offline
		mu.Unlock()
	}
	receive := func(name string, point outagePoint) bool {
		mu.Lock()
		defer mu.Unlock()
		if point.Tag != "id" {
			t.Errorf("%s: unexpected point %+v", name, point)
		}
		ok := !down[name]
		receipts = append(receipts, receipt{name, point.Value, ok})
		return ok
	}
	broker := startOutageMQTT(t, func(point outagePoint) bool { return receive("primary", point) })
	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var batch []outagePoint
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil || len(batch) != 1 {
			t.Errorf("invalid HTTP batch %+v: %v", batch, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if !receive("backup", batch[0]) {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer backup.Close()

	cfg := &core.Config{
		Global: core.GlobalConfig{Buffer: core.BufferConfig{Enabled: true, Path: t.TempDir()}},
		Drivers: []core.DriverConfig{{
			Name: "plc", Type: "modbus-tcp",
			Settings: map[string]any{"host": "127.0.0.1", "port": port, "slave-id": 1, "timeout": "2s"},
			// A stable register must not generate more points during retries.
			Tags: []core.TagConfig{{
				Name: "id", Address: "40001", Type: "uint16", DeadBand: 1,
				Interval: "100ms", ReadTimeout: "2s",
			}},
		}},
		Transports: []core.TransportConfig{
			{Name: "primary", Type: "mqtt", BatchSize: 1, RetryCount: 1, Fallback: "backup",
				Settings: map[string]any{
					"broker": broker, "qos": 1, "publish-timeout": "1s", "connect-timeout": "2s",
					"auto-reconnect": false, "connect-retry": false, "clean-session": true,
				}},
			{Name: "backup", Type: "http", BatchSize: 1, RetryCount: 2,
				Settings: map[string]any{"url": backup.URL, "timeout": "2s"}},
		},
		Rules: []core.RuleConfig{{Name: "forward", Match: "ALL", Action: "forward", Target: "primary"}},
	}

	start := func() *engine.CoreCEngine {
		t.Helper()
		eng := engine.New().(*engine.CoreCEngine)
		if err := eng.Start(t.Context(), cfg); err != nil {
			t.Fatalf("start: %v", err)
		}
		return eng
	}
	eng := start()
	stop := func() {
		t.Helper()
		if eng != nil {
			if err := eng.Stop(); err != nil {
				t.Errorf("stop: %v", err)
			}
			eng = nil
		}
	}
	defer stop()
	wait := func(phase string, timeout time.Duration, ready func() bool) {
		t.Helper()
		if !testutil.WaitFor(timeout, ready) {
			pending, drained, pushed := eng.OfflineBufferStats()
			stats := eng.Stats()
			mu.Lock()
			defer mu.Unlock()
			t.Fatalf("%s: receipts=%v pending=%d drained=%d pushed=%d published=%d delivery=%+v",
				phase, receipts, pending, drained, pushed, stats.TotalPublish, stats.TransportStats["primary"].Delivery)
		}
	}
	checkReceipts := func(want []receipt) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if !slices.Equal(receipts, want) {
			t.Fatalf("receipts (receiver, ID, accepted)=%v, want %v", receipts, want)
		}
	}

	wait("primary", 5*time.Second, func() bool { return eng.Stats().TotalPublish == 1 })
	setDown("primary", true)
	setID(2)
	wait("fallback", 5*time.Second, func() bool { return eng.Stats().TotalPublish == 2 })
	setDown("backup", true)
	for id := 3; id <= 4; id++ {
		setID(uint16(id))
		wait("buffer", 5*time.Second, func() bool {
			pending, _, pushed := eng.OfflineBufferStats()
			d := eng.Stats().TransportStats["primary"].Delivery
			return pending == id-2 && pushed == uint64(id-2) && d != nil && d.Buffered == pushed
		})
	}
	if eng.OfflineBufferBytes() == 0 {
		t.Fatal("no batches on disk")
	}
	want := []receipt{
		{"primary", 1, true},
		{"primary", 2, false}, {"primary", 2, false}, {"backup", 2, true},
		{"primary", 3, false}, {"primary", 3, false}, {"backup", 3, false},
		{"primary", 4, false}, {"primary", 4, false}, {"backup", 4, false},
	}
	checkReceipts(want)
	checkOutageDelivery(t, eng)
	stop()

	// A fresh engine with no PLC can only deliver IDs 3 and 4 from disk.
	cfg.Drivers = nil
	eng = start()
	if pending, _, _ := eng.OfflineBufferStats(); pending != 2 {
		t.Fatalf("restart: found %d batches, want 2", pending)
	}
	setDown("primary", false)
	wait("replay", 40*time.Second, func() bool {
		pending, drained, _ := eng.OfflineBufferStats()
		return pending == 0 && drained == 2 && eng.Stats().TotalPublish == 2
	})
	checkReplayDelivery(t, eng)
	stop()
	checkReceipts(append(want, receipt{"primary", 3, true}, receipt{"primary", 4, true}))
}

func checkOutageDelivery(t *testing.T, eng *engine.CoreCEngine) {
	t.Helper()
	d := eng.Stats().TransportStats["primary"].Delivery
	if d == nil || d.Fallback != "backup" || d.Enqueued != 4 || d.Primary != 1 ||
		d.FallbackAttempted != 3 || d.FallbackDelivered != 1 || d.Buffered != 2 || d.Replayed != 0 || d.Dropped != 0 {
		t.Fatalf("outage delivery: %+v", d)
	}
	if dir := os.Getenv("COREC_DELIVERY_FIXTURES"); dir != "" {
		exportDeliveryFixtures(t, eng, dir)
	}
}

func checkReplayDelivery(t *testing.T, eng *engine.CoreCEngine) {
	t.Helper()
	d := eng.Stats().TransportStats["primary"].Delivery
	if d == nil || d.Replayed != 2 || d.Buffered != 0 || d.Dropped != 0 || eng.OfflineBufferBytes() != 0 {
		t.Fatalf("replay delivery: %+v, bytes=%d", d, eng.OfflineBufferBytes())
	}
	if dir := os.Getenv("COREC_DELIVERY_FIXTURES"); dir != "" {
		exportDeliveryFixtures(t, eng, filepath.Join(dir, "replay"))
	}
}

// startOutageMQTT accepts sequential clean sessions from the two engines.
// During an outage it discards QoS 1 PUBLISH packets without a PUBACK.
func startOutageMQTT(t *testing.T, accept func(outagePoint) bool) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			cancel := context.AfterFunc(t.Context(), func() { conn.Close() })
			serveOutageMQTT(t, conn, accept)
			cancel()
			conn.Close()
		}
	})
	t.Cleanup(func() {
		ln.Close()
		wg.Wait()
	})
	return "tcp://" + ln.Addr().String()
}

func serveOutageMQTT(t *testing.T, conn net.Conn, accept func(outagePoint) bool) {
	for {
		packet, err := packets.ReadPacket(conn)
		if err != nil {
			return
		}
		var reply packets.ControlPacket
		switch p := packet.(type) {
		case *packets.ConnectPacket:
			reply = packets.NewControlPacket(packets.Connack)
		case *packets.PingreqPacket:
			reply = packets.NewControlPacket(packets.Pingresp)
		case *packets.PublishPacket:
			var point outagePoint
			if err := json.Unmarshal(p.Payload, &point); err != nil || p.Qos != 1 {
				t.Errorf("invalid MQTT publish: qos=%d payload=%s err=%v", p.Qos, p.Payload, err)
				return
			}
			if !accept(point) {
				continue
			}
			ack := packets.NewControlPacket(packets.Puback).(*packets.PubackPacket)
			ack.MessageID = p.MessageID
			reply = ack
		case *packets.DisconnectPacket:
			return
		default:
			t.Errorf("unexpected MQTT packet %T", packet)
			return
		}
		if err := reply.Write(conn); err != nil {
			t.Errorf("MQTT reply: %v", err)
			return
		}
	}
}
