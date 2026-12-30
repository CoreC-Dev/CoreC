package s7

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
	"github.com/robinson/gos7"
)

func TestS7ReadPlanPayload(t *testing.T) {
	// Two 220-byte runs and a 32-byte gap form one 472-byte logical
	// segment. gos7's default split at 222 would need three telegrams.
	var tags []core.TagConfig
	for _, start := range []int{0, 252} {
		for i := start; i < start+220; i += 4 {
			tags = append(tags, core.TagConfig{Name: fmt.Sprint(i), Address: fmt.Sprintf("DB3.DBD%d", i), Type: "uint32"})
		}
	}
	names := namesOf(tags)
	d, sim := newSimScenarioDriver(t, "payload", tags)
	d.handler = &gos7.TCPClientHandler{}
	d.handler.PDULength = 240
	values := readAllGood(t, d, names)
	for i, v := range values {
		start := i * 4
		if start >= 220 {
			start += 32
		}
		if v.Value != expectSimUint32(start) {
			t.Fatalf("slot %d = %+v", i, v)
		}
	}
	want := []simReadCall{{areaDB, 3, 0, 220}, {areaDB, 3, 252, 220}}
	if got := sim.recordedCalls(); !slices.Equal(got, want) {
		t.Fatalf("calls = %+v", got)
	}
	plan := d.last.Load()
	if plan == nil || d.plan(slices.Clone(names), 222) != plan {
		t.Fatal("plan not reused")
	}
	d.handler.PDULength = 480
	readAllGood(t, d, names)
	want = append(want, simReadCall{areaDB, 3, 0, 460}, simReadCall{areaDB, 3, 460, 12})
	if got := sim.recordedCalls(); !slices.Equal(got, want) || d.last.Load() == plan {
		t.Fatalf("renegotiated calls = %+v", got)
	}
}

func TestS7ReadPlanDenseTraffic(t *testing.T) {
	scen := contigScenario(500)
	for _, tc := range []struct{ pdu, pairs int }{{240, 12}, {480, 7}} {
		d, sim := newSimScenarioDriver(t, "dense", scen.tags)
		d.handler = &gos7.TCPClientHandler{}
		d.handler.PDULength = tc.pdu
		readAllGood(t, d, scen.names)
		dataBytes := 0
		for _, call := range sim.recordedCalls() {
			if call.size > tc.pdu-18 || call.start != dataBytes || call.size%4 != 0 {
				t.Fatalf("PDU %d: invalid read at %d: %+v", tc.pdu, dataBytes, call)
			}
			dataBytes += call.size
		}
		if dataBytes != 2000 || sim.tripCount() != tc.pairs {
			t.Fatalf("PDU %d: data=%d calls=%+v", tc.pdu, dataBytes, sim.recordedCalls())
		}
	}
}

func TestS7ReadPlanPartialSegmentFailure(t *testing.T) {
	scen := contigScenario(121)
	d, sim := newSimScenarioDriver(t, "failure", scen.tags)
	d.handler = &gos7.TCPClientHandler{}
	d.handler.PDULength = 480
	sim.fail = func(call simReadCall) error {
		if call.start == 460 {
			return errSimSegmentRejected
		}
		return nil
	}
	values, err := d.Read(t.Context(), scen.names)
	if err != nil || len(values) != 121 || d.ErrorCount() != 1 || sim.tripCount() != 3 {
		t.Fatalf("err=%v status=%+v calls=%+v", err, d.Status(), sim.recordedCalls())
	}
	for i, v := range values[:120] {
		if v.Value != nil || v.Quality != core.QualityBad || !errors.Is(v.Error, errSimSegmentRejected) {
			t.Fatalf("partial segment leaked at %d: %+v", i, v)
		}
	}
	if v := values[120]; v.Quality != core.QualityGood || v.Value != expectSimFloat32(480) {
		t.Fatalf("unrelated segment = %+v", v)
	}
}

func TestS7ReadPlanNoExtraPayloadRequests(t *testing.T) {
	for _, offsets := range [][]int{{0, 3, 6}, {0, 4, 8}} {
		var tags []s7ReadTag
		for _, start := range offsets {
			tags = append(tags, s7ReadTag{addr: s7Address{start: start, size: 4}})
		}
		seg := planS7ReadSegments(tags)[0]
		if parts := seg.payloadParts(6); parts != nil {
			t.Fatalf("offsets=%v: would reread bytes or add requests: %+v", offsets, parts)
		}
	}
}

func TestS7ReadPlanIdentity(t *testing.T) {
	tags := []core.TagConfig{{Name: "x", Address: "DB2.DBW0", Type: "uint16"}, {Name: "y", Address: "MW4", Type: "uint16"}}
	d, sim := newSimScenarioDriver(t, "identity", tags)
	names := []string{"y", "x"}
	readAllGood(t, d, names)
	first := d.last.Load()
	names[0] = "x"
	readAllGood(t, d, names)
	if next := d.last.Load(); next == first || first.names[0] != "y" || len(next.batches[0].segments) != 1 {
		t.Fatal("caller slice or duplicate slots used as cache identity")
	}
	before := d.last.Load()
	d.plan([]string{"missing"}, 0)
	d.plan([]string{"x", "x", "x"}, 0)
	if d.last.Load() != before {
		t.Fatal("unknown or oversized layout was cached")
	}
	cfg := core.DriverConfig{Name: "identity", Settings: map[string]any{"host": "localhost"}, Tags: []core.TagConfig{{Name: "x", Address: "DB9.DBB4", Type: "uint8", Offset: 2}}}
	if err := d.Init(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	values, err := d.Read(t.Context(), []string{"y", "x"})
	if err != nil || len(values) != 2 || values[0].Quality != core.QualityBad || values[1].Value != float64(expectSimUint8(4))+2 || d.Status().TagCount != 1 {
		t.Fatalf("reloaded values: %+v err=%v", values, err)
	}
	calls := sim.recordedCalls()
	if calls[len(calls)-1] != (simReadCall{areaDB, 9, 4, 1}) {
		t.Fatalf("stale DB after reinit: %+v", calls)
	}
}

func TestS7ReadPlanCanceledBetweenParts(t *testing.T) {
	scen := contigScenario(121)
	d, sim := newSimScenarioDriver(t, "cancel", scen.tags)
	d.handler = &gos7.TCPClientHandler{}
	d.handler.PDULength = 240
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sim.fail = func(simReadCall) error { cancel(); return nil }
	values, err := d.Read(ctx, scen.names)
	if values != nil || !errors.Is(err, context.Canceled) || sim.tripCount() != 1 || d.ReadCount() != 0 {
		t.Fatalf("values=%v err=%v calls=%v", values, err, sim.recordedCalls())
	}
}

func TestS7ReadPlanCanceledOnLastReply(t *testing.T) {
	scen := contigScenario(1)
	d, sim := newSimScenarioDriver(t, "last", scen.tags)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sim.fail = func(simReadCall) error { cancel(); return nil }
	got, err := d.Read(ctx, scen.names)
	if got != nil || !errors.Is(err, context.Canceled) || sim.tripCount() != 1 || d.ReadCount() != 0 || !d.Status().LastRead.IsZero() {
		t.Fatalf("values=%v err=%v status=%+v", got, err, d.Status())
	}
	if d.Status().State != core.StateConnected {
		t.Fatalf("plain cancellation disconnected the reader: %+v", d.Status())
	}
}

type deadlineS7Reader struct {
	gos7.Client
	done        <-chan struct{}
	beforeError func()
}

func (r *deadlineS7Reader) AGReadDB(int, int, int, []byte) error {
	<-r.done
	if r.beforeError != nil {
		r.beforeError()
	}
	return &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}
}

func TestS7ReadTimeoutAtDeadlineInvalidatesOnlyCurrentClient(t *testing.T) {
	for _, replaceCurrent := range []bool{false, true} {
		name := "current"
		if replaceCurrent {
			name = "replaced"
		}
		t.Run(name, func(t *testing.T) {
			cfg := core.DriverConfig{
				Name: "deadline-reader", Type: "s7",
				Settings: map[string]any{"host": "fixture", "reconnect-interval": "1h"},
				Tags:     []core.TagConfig{{Name: "x", Address: "DB1.DBW0", Type: "uint16"}},
			}
			driver, err := NewS7Driver(cfg)
			if err != nil {
				t.Fatal(err)
			}
			d := driver.(*S7Driver)
			if err := d.Init(t.Context(), cfg); err != nil {
				t.Fatal(err)
			}
			d.SetConnectFunc(func() error { return errors.New("test reconnect disabled") })
			if err := d.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := d.Stop(); err != nil {
					t.Errorf("Stop: %v", err)
				}
			})
			var invalidations atomic.Int32
			d.SetCloseConnFunc(func() {
				invalidations.Add(1)
				d.client = nil
				d.handler = nil
			})
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
			defer cancel()
			fresh := &mockS7Client{readData: []byte{0, 7}}
			reader := &deadlineS7Reader{done: ctx.Done()}
			if replaceCurrent {
				reader.beforeError = func() {
					d.Lock()
					d.client = fresh
					d.SetStateLocked(core.StateConnected)
					d.Unlock()
				}
			}
			d.Lock()
			d.client = reader
			d.SetStateLocked(core.StateConnected)
			d.Unlock()
			values, err := d.Read(ctx, []string{"x"})
			if values != nil || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("values=%v err=%v", values, err)
			}
			d.RLock()
			current := d.client
			state := d.GetStateLocked()
			d.RUnlock()
			if replaceCurrent {
				if current != fresh || state != core.StateConnected || invalidations.Load() != 0 {
					t.Fatalf("stale timeout invalidated replacement: client=%T state=%v closes=%d", current, state, invalidations.Load())
				}
			} else if current != nil || state != core.StateError || invalidations.Load() != 1 {
				t.Fatalf("current timeout did not invalidate connection: client=%T state=%v closes=%d", current, state, invalidations.Load())
			}
		})
	}
}

func TestS7ReadPlanAddressAndStringBounds(t *testing.T) {
	for _, addr := range []string{"DB65536.DBX0.1", "DB1.DBW2097151", "MD2097150", "IB2097152", "QB99999999999999999999999"} {
		if _, err := parseS7Address(addr, core.TypeUint8); err == nil {
			t.Fatalf("accepted overflowing address %s", addr)
		}
	}
	if _, err := parseS7Address("DB65535.DBB2097151", core.TypeUint8); err != nil {
		t.Fatal(err)
	}
	d := initConnectedMockDriver(t, []core.TagConfig{{Name: "bad", Address: "DB1.DBW0", Type: "string"}, {Name: "next", Address: "DB1.DBW2", Type: "uint16"}}, &mockS7Client{readData: []byte{2, 2, 1, 2}})
	values, err := d.Read(t.Context(), []string{"bad", "next"})
	if err != nil || len(values) != 2 || values[0].Quality != core.QualityBad || values[1].Value != uint16(258) || d.ErrorCount() != 1 {
		t.Fatalf("string crossed a slot: %+v err=%v", values, err)
	}
}

func TestS7ReadPlanConcurrentPolls(t *testing.T) {
	scen := contigScenario(20)
	d, _ := newSimScenarioDriver(t, "concurrent", scen.tags)
	var wg sync.WaitGroup
	for i := range scen.names {
		wg.Go(func() {
			values, err := d.Read(t.Context(), []string{scen.names[i], scen.names[0]})
			if err != nil || len(values) != 2 || values[0].Tag != scen.names[i] || values[0].Value != expectSimFloat32(4*i) {
				t.Errorf("slot %d: %+v err=%v", i, values, err)
			}
		})
	}
	wg.Wait()
}
