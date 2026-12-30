package modbus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/CoreC-Dev/CoreC/common/testutil"
	"github.com/CoreC-Dev/CoreC/core"
	mb "github.com/simonvetter/modbus"
)

type holdingCall struct {
	unit       uint8
	start, qty uint16
}

type planHandler struct {
	*testModbusHandler
	mu       sync.Mutex
	calls    []holdingCall
	reject   func(holdingCall) error
	short    bool
	writes   []uint16
	writeErr error
}

type planClient struct {
	modbusClient
	unit uint8
	*planHandler
}

func (c *planClient) Close() error { return nil }

func (c *planClient) WriteRegister(addr, value uint16) error {
	c.writes = append(c.writes, value)
	return c.writeErr
}

func (c *planClient) ReadCoils(start, qty uint16) ([]bool, error) {
	return c.HandleCoils(&mb.CoilsRequest{UnitId: c.unit, Addr: start, Quantity: qty})
}

func (c *planClient) ReadDiscreteInputs(start, qty uint16) ([]bool, error) {
	return c.HandleDiscreteInputs(&mb.DiscreteInputsRequest{UnitId: c.unit, Addr: start, Quantity: qty})
}

func (c *planClient) ReadRegisters(start, qty uint16, kind mb.RegType) ([]uint16, error) {
	if kind == mb.INPUT_REGISTER {
		return c.HandleInputRegisters(&mb.InputRegistersRequest{UnitId: c.unit, Addr: start, Quantity: qty})
	}
	if kind != mb.HOLDING_REGISTER {
		return nil, mb.ErrUnexpectedParameters
	}
	call := holdingCall{c.unit, start, qty}
	c.mu.Lock()
	c.calls = append(c.calls, call)
	c.mu.Unlock()
	if c.reject != nil {
		if err := c.reject(call); err != nil {
			return nil, err
		}
	}
	if c.short {
		qty--
	}
	return c.HandleHoldingRegisters(&mb.HoldingRegistersRequest{UnitId: c.unit, Addr: start, Quantity: qty})
}

// Exercise the public lifecycle and exchange path without opening a transport.
func startPlanClient(t *testing.T, b *modbusBase, h *planHandler) {
	t.Helper()
	b.SetConnectFunc(func() error {
		b.Lock()
		defer b.Unlock()
		b.client = &planClient{unit: b.slaveID, planHandler: h}
		b.SetStateLocked(core.StateConnected)
		return nil
	})
	if err := b.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Stop() })
}

func newPlanDriver(t *testing.T, h *planHandler, tags []core.TagConfig) *ModbusTCPDriver {
	t.Helper()
	cfg := core.DriverConfig{Name: "batch-plc", Type: "modbus-tcp", Settings: map[string]any{"host": "fixture", "retry": 0, "reconnect-interval": "1h"}, Tags: tags}
	driver, err := core.CreateDriver(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := driver.Init(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	d := driver.(*ModbusTCPDriver)
	startPlanClient(t, &d.modbusBase, h)
	return d
}

func (h *planHandler) check(t *testing.T, want []holdingCall) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if !slices.Equal(h.calls, want) {
		t.Fatalf("requests = %+v, want %+v", h.calls, want)
	}
}

func TestModbusReadPlanMixedAreas(t *testing.T) {
	h := &planHandler{testModbusHandler: &testModbusHandler{
		coils: map[uint16]bool{0: true}, discreteInputs: map[uint16]bool{1: true},
		inputRegs: map[uint16]uint16{0: 0x3f80}, holding: map[uint16]uint16{0: 0x3ff0},
	}}
	d := newPlanDriver(t, h, []core.TagConfig{
		{Name: "a", Address: "1", Type: "bool"}, {Name: "b", Address: "2", Type: "bool"},
		{Name: "c", Address: "10001", Type: "bool"}, {Name: "d", Address: "10002", Type: "bool"},
		{Name: "e", Address: "30001", Type: "float32"}, {Name: "f", Address: "40001", Type: "float64"},
		{Name: "bad", Address: "1", Type: "uint16"},
	})
	got, err := d.Read(t.Context(), []string{"e", "b", "c", "d", "a", "f", "bad"})
	if err != nil || len(got) != 7 || got[6].Quality != core.QualityBad || got[6].Error == nil {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	for i, want := range []any{float32(1), false, false, true, true, float64(1)} {
		if got[i].Quality != core.QualityGood || got[i].Value != want {
			t.Fatalf("slot %d: got=%+v want=%v", i, got[i], want)
		}
	}
	h.check(t, []holdingCall{{1, 0, 4}})
}

func TestModbusReadPlanEndAndAliases(t *testing.T) {
	h := &planHandler{testModbusHandler: &testModbusHandler{holding: map[uint16]uint16{65533: 1, 65534: 2, 65535: 3}}}
	d := newPlanDriver(t, h, []core.TagConfig{
		{Name: "end", Address: "65535", Type: "uint16", Scale: 2, Offset: 1},
		{Name: "pair", Address: "65534", Type: "uint32"},
		{Name: "head", Address: "65533", Type: "uint16"},
		{Name: "timeout", Address: "65535", Type: "float32"},
		{Name: "alias", Address: "65535", Type: "uint16"},
	})
	names := []string{"end", "timeout", "head", "pair", "alias", "end", "missing"}
	got, err := d.Read(t.Context(), names)
	if err != nil || len(got) != len(names) {
		t.Fatalf("values=%+v err=%v", got, err)
	}
	for i, want := range []any{7.0, nil, uint16(1), uint32(0x20003), uint16(3), 7.0, nil} {
		if got[i].Tag != names[i] || got[i].Value != want || (got[i].Quality == core.QualityBad) != (want == nil) || (got[i].Error != nil) != (want == nil) {
			t.Fatalf("slot %d: %+v want=%v", i, got[i], want)
		}
	}
	h.check(t, []holdingCall{{1, 65533, 3}})
	if s := d.Status(); s.ErrorCount != 1 || s.ReadCount != uint64(len(names)) || s.State != core.StateConnected {
		t.Fatalf("unexpected status: %+v", s)
	}
}

func TestModbusReadPlanPartialAndFallbackOrder(t *testing.T) {
	h := &planHandler{testModbusHandler: &testModbusHandler{holding: map[uint16]uint16{0: 4, 2: 7, 5: 8}}}
	h.reject = func(call holdingCall) error {
		if call.qty > 1 || call.start == 1 || call.start == 9 {
			return mb.ErrIllegalDataAddress
		}
		return nil
	}
	d := newPlanDriver(t, h, []core.TagConfig{
		{Name: "a", Address: "40001", Type: "uint16", Offset: 1},
		{Name: "b", Address: "40002", Type: "uint16"},
		{Name: "c", Address: "40003", Type: "uint16"},
		{Name: "solo", Address: "40006", Type: "uint16"},
		{Name: "bad", Address: "40010", Type: "uint16"},
	})
	metrics := testutil.NewCaptureMetrics()
	d.SetMetrics(metrics)
	values, err := d.Read(t.Context(), []string{"c", "solo", "b", "a", "bad"})
	if err != nil || len(values) != 5 || values[0].Value != uint16(7) || values[1].Value != uint16(8) || values[3].Value != 5.0 {
		t.Fatalf("values=%+v err=%v", values, err)
	}
	for _, i := range []int{2, 4} {
		if v := values[i]; v.Quality != core.QualityBad || !errors.Is(v.Error, mb.ErrIllegalDataAddress) || v.Value != nil {
			t.Fatalf("invalid result at slot %d: %+v", i, v)
		}
	}
	metrics.AssertCounter(t, "modbus_exception_total", map[string]string{"driver": "batch-plc", "code": "illegal-data-address"}, 3)
	h.check(t, []holdingCall{{1, 0, 3}, {1, 5, 1}, {1, 9, 1}, {1, 2, 1}, {1, 1, 1}, {1, 0, 1}})
}

func TestModbusReadPlanCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	h := &planHandler{testModbusHandler: &testModbusHandler{}}
	h.reject = func(holdingCall) error { cancel(); return mb.ErrIllegalDataAddress }
	d := newPlanDriver(t, h, []core.TagConfig{{Name: "x", Address: "40001", Type: "uint16"}, {Name: "y", Address: "40002", Type: "uint16"}, {Name: "z", Address: "40010", Type: "uint16"}})
	got, err := d.Read(ctx, []string{"x", "y", "z"})
	if !errors.Is(err, context.Canceled) || got != nil || d.Status().ReadCount != 0 {
		t.Fatalf("values=%v err=%v status=%+v", got, err, d.Status())
	}
	h.check(t, []holdingCall{{1, 0, 2}})
}

func TestModbusReadPlanLimits(t *testing.T) {
	for _, start := range []int{1, 10001, 30001, 40001} {
		var tags []core.TagConfig
		var names []string
		typ := "bool"
		if start > 20000 {
			typ = "uint16"
		}
		for i := range 2000 {
			name := strconv.Itoa(i)
			names = append(names, name)
			tags = append(tags, core.TagConfig{Name: name, Address: strconv.Itoa(start + i), Type: typ})
		}
		index, err := newModbusReadIndex(tags)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range []int{125, 126, 2000} {
			p := index.plan(names[:n])
			if len(p.batches) != (n+124)/125 {
				t.Fatalf("start=%d n=%d batches=%d", start, n, len(p.batches))
			}
			for i, batch := range p.batches {
				if int(batch.start) != i*125 || int(batch.qty) != min(n-i*125, 125) {
					t.Fatalf("invalid batch at %d: %+v", i, batch)
				}
			}
		}
	}
	for _, ex := range []mb.Error{mb.ErrBadUnitId, mb.ErrRequestTimedOut, mb.ErrProtocolError, mb.ErrBadCRC, mb.ErrBadTransactionId} {
		if canRescueTag(ex, true) {
			t.Fatalf("invalid fallback for %v", ex)
		}
	}
}

func TestModbusReadPlanRetryBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name     string
		first    error
		retries  int
		wantGood bool
		calls    int
	}{
		{"MBAP timeout leaves client usable", mb.ErrRequestTimedOut, 1, false, 1},
		{"transport error recovered", errors.New("connection reset by peer"), 1, true, 2},
		{"temporary refusal", mb.ErrServerDeviceBusy, 0, true, 2},
		{"invalid address", mb.ErrIllegalDataAddress, 1, false, 1},
		{"bad transaction", mb.ErrBadTransactionId, 1, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &planHandler{testModbusHandler: &testModbusHandler{holding: map[uint16]uint16{0: 42}}}
			h.reject = func(holdingCall) error {
				if len(h.calls) == 1 {
					return fmt.Errorf("read: %w", tc.first)
				}
				return nil
			}
			d := newPlanDriver(t, h, []core.TagConfig{{Name: "x", Address: "40001", Type: "uint16"}})
			d.index.maxRetry, d.index.backoff = tc.retries, 0
			values, err := d.Read(t.Context(), []string{"x"})
			if err != nil || len(values) != 1 || len(h.calls) != tc.calls || (values[0].Quality == core.QualityGood) != tc.wantGood {
				t.Fatalf("calls=%v values=%+v err=%v", h.calls, values, err)
			}
			if !tc.wantGood && !errors.Is(values[0].Error, tc.first) {
				t.Fatalf("missing cause: %+v", values[0])
			}
		})
	}
}

func TestModbusReadPlanMBAPTimeoutFallback(t *testing.T) {
	h := &planHandler{testModbusHandler: &testModbusHandler{holding: map[uint16]uint16{0: 11, 1: 22}}}
	h.reject = func(call holdingCall) error {
		if call.qty == 2 {
			return fmt.Errorf("read: %w", mb.ErrRequestTimedOut)
		}
		return nil
	}
	d := newPlanDriver(t, h, []core.TagConfig{{Name: "x", Address: "40001", Type: "uint16"}, {Name: "y", Address: "40002", Type: "uint16"}})
	values, err := d.Read(t.Context(), []string{"y", "x"})
	if err != nil || len(values) != 2 || values[0].Value != uint16(22) || values[1].Value != uint16(11) {
		t.Fatalf("values=%+v err=%v", values, err)
	}
	if status := d.Status(); status.State != core.StateConnected || status.ErrorCount != 0 {
		t.Fatalf("timeout retired a healthy MBAP connection: %+v", status)
	}
	h.check(t, []holdingCall{{1, 0, 2}, {1, 1, 1}, {1, 0, 1}})
}

func TestModbusReadPlanTimeoutFallbackRequiresBudget(t *testing.T) {
	h := &planHandler{reject: func(holdingCall) error { return mb.ErrRequestTimedOut }}
	d := newPlanDriver(t, h, []core.TagConfig{{Name: "x", Address: "40001", Type: "uint16"}, {Name: "y", Address: "40002", Type: "uint16"}})
	d.timeout = time.Hour
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	values, err := d.Read(ctx, []string{"x", "y"})
	if err != nil || len(values) != 2 || d.Status().State != core.StateConnected {
		t.Fatalf("values=%+v err=%v status=%+v", values, err, d.Status())
	}
	for _, value := range values {
		if value.Quality != core.QualityBad || !errors.Is(value.Error, mb.ErrRequestTimedOut) {
			t.Fatalf("fallback without caller budget: %+v", value)
		}
	}
	h.check(t, []holdingCall{{1, 0, 2}})
}

func TestModbusReadPlanTimeoutCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	h := &planHandler{reject: func(holdingCall) error {
		cancel()
		return mb.ErrRequestTimedOut
	}}
	d := newPlanDriver(t, h, []core.TagConfig{{Name: "x", Address: "40001", Type: "uint16"}, {Name: "y", Address: "40002", Type: "uint16"}})
	values, err := d.Read(ctx, []string{"x", "y"})
	if values != nil || !errors.Is(err, context.Canceled) || d.Status().State != core.StateConnected {
		t.Fatalf("values=%v err=%v status=%+v", values, err, d.Status())
	}
	h.check(t, []holdingCall{{1, 0, 2}})
}

func TestModbusReadPlanNoFramingFanout(t *testing.T) {
	h := &planHandler{reject: func(holdingCall) error { return mb.ErrProtocolError }}
	d := newPlanDriver(t, h, []core.TagConfig{{Name: "x", Address: "40001", Type: "uint16"}, {Name: "y", Address: "40002", Type: "uint16"}})
	got, err := d.Read(t.Context(), []string{"x", "y"})
	if err != nil || len(got) != 2 || d.Status().State != core.StateConnected || d.ErrorCount() != 2 {
		t.Fatalf("values=%+v err=%v status=%+v", got, err, d.Status())
	}
	for _, v := range got {
		if v.Quality != core.QualityBad || v.Value != nil || v.Error == nil {
			t.Fatalf("unexpected success: %+v", v)
		}
	}
	h.check(t, []holdingCall{{1, 0, 2}})
}

func TestModbusReadPlanIdentity(t *testing.T) {
	h := &planHandler{testModbusHandler: &testModbusHandler{holding: map[uint16]uint16{0: 10, 1: 11, 5: 12}}}
	d := newPlanDriver(t, h, []core.TagConfig{{Name: "x", Address: "40001", Type: "uint16"}, {Name: "y", Address: "40002", Type: "uint16"}})
	names := []string{"x", "y"}
	first := d.index.plan(names)
	if d.index.plan(slices.Clone(names)) != first {
		t.Fatal("layout not reused")
	}
	names[0] = "y"
	if next := d.index.plan(names); next == first || first.tags[0].name != "x" || next.tags[0].name != "y" {
		t.Fatal("retained caller slice or used wrong order")
	}
	before := d.index.last.Load()
	d.index.plan([]string{"y", "y", "y"})
	d.index.plan([]string{"missing"})
	if before != d.index.last.Load() {
		t.Fatal("retained unresolved or oversized request")
	}
	cfg := core.DriverConfig{Name: "batch-plc", Type: "modbus-tcp", Settings: map[string]any{"host": "fixture", "slave-id": 17}, Tags: []core.TagConfig{{Name: "y", Address: "40006", Type: "int16", Offset: 9}}}
	if err := d.Restart(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	values, err := d.Read(t.Context(), []string{"y", "x"})
	if err != nil || len(values) != 2 || values[0].Value != 21.0 || values[0].Type != core.TypeInt16 || values[1].Quality != core.QualityBad || d.Status().TagCount != 1 {
		t.Fatalf("values=%+v err=%v", values, err)
	}
	h.check(t, []holdingCall{{17, 5, 1}})
}

func TestModbusReadPlanIncompleteReply(t *testing.T) {
	h := &planHandler{testModbusHandler: &testModbusHandler{holding: map[uint16]uint16{0: 1}}, short: true}
	d := newPlanDriver(t, h, []core.TagConfig{{Name: "x", Address: "40001", Type: "uint16"}, {Name: "y", Address: "40002", Type: "uint16"}})
	got, err := d.Read(t.Context(), []string{"x", "y"})
	if err != nil || len(got) != 2 || d.ErrorCount() != 2 {
		t.Fatalf("got=%+v err=%v status=%+v", got, err, d.Status())
	}
	for _, v := range got {
		if v.Value != nil || v.Quality != core.QualityBad || !errors.Is(v.Error, mb.ErrShortFrame) {
			t.Fatalf("partial reply leaked: %+v", v)
		}
	}
	h.check(t, []holdingCall{{1, 0, 2}})
}

func TestModbusReadPlanConcurrentPolls(t *testing.T) {
	h := &planHandler{testModbusHandler: &testModbusHandler{holding: map[uint16]uint16{0: 10, 1: 20}}}
	d := newPlanDriver(t, h, []core.TagConfig{{Name: "x", Address: "40001", Type: "uint16"}, {Name: "y", Address: "40002", Type: "uint16"}})
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			names := []string{"x", "y"}
			if i%2 != 0 {
				slices.Reverse(names)
			}
			values, err := d.Read(t.Context(), names)
			if err != nil || len(values) != 2 || values[0].Tag != names[0] || values[0].Value != uint16(10+10*(i%2)) {
				t.Errorf("names=%v values=%+v err=%v", names, values, err)
			}
		})
	}
	wg.Wait()
}
