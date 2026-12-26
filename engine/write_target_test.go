package engine

import (
	"errors"
	"math"
	"path/filepath"
	"testing"

	"github.com/CoreC-Dev/CoreC/core"
)

type routedWriteDriver struct {
	*recordingDriver
	caps core.DriverCapabilities
}

func (d *routedWriteDriver) Capabilities() core.DriverCapabilities { return d.caps }

func TestWriteRevisionRejectsReplacementBeforeDriverDispatch(t *testing.T) {
	e := New().(*CoreCEngine)
	t.Cleanup(func() { _ = e.Stop() })
	cfg := core.DriverConfig{Name: "plc", Tags: []core.TagConfig{{Name: "t", Type: "bool", Address: "1"}}}
	original, replacement := newRecordingDriver("plc"), newRecordingDriver("plc")
	e.driverReg.installDriver(original, cfg)
	cmd := core.WriteCommand{Driver: "plc", Tag: "t", Type: core.TypeBool, Value: true, WriteRevision: e.ListDrivers()[0].WriteRevision}
	if cmd.WriteRevision == "" || e.ListDrivers()[0].WriteRevision != cmd.WriteRevision {
		t.Fatal("missing or unstable driver revision")
	}
	e.driverReg.installDriver(replacement, cfg)
	if _, err := e.WriteTag(t.Context(), cmd); !errors.Is(err, core.ErrWriteRouteChanged) {
		t.Fatalf("replacement accepted stale write: %v", err)
	}
	if len(replacement.GetWritten()) != 0 || len(original.GetWritten()) != 0 || e.WriteHistory()[0].Success {
		t.Fatal("stale approval reached a device or was logged as success")
	}
	cmd.WriteRevision = e.ListDrivers()[0].WriteRevision
	if _, err := e.WriteTag(t.Context(), cmd); err != nil || len(replacement.GetWritten()) != 1 {
		t.Fatalf("reapproved write: %v", err)
	}
}

func TestWriteRouteMatchesDeclaredAndObservedIdentity(t *testing.T) {
	e := newTestEngine(t)
	e.processing.cache = NewLatestCache()
	d := &routedWriteDriver{recordingDriver: newRecordingDriver("plc")}
	e.driverReg.drivers["plc"] = d
	cmd := core.WriteCommand{Driver: "plc", Tag: "t", Type: core.TypeBool, Value: true, RequestID: "same"}
	check := func(route core.WriteRoute, device string, accept bool) {
		t.Helper()
		status := e.ListDrivers()[0]
		if status.WriteRoute != route || status.CanWrite != (route != core.WriteRouteNone) {
			t.Fatalf("incorrect route %+v", status)
		}
		before := len(d.GetWritten())
		cmd.Device = device
		res, err := e.WriteTag(t.Context(), cmd)
		if accept {
			if err != nil || !res.Success || res.RequestID != cmd.RequestID || len(d.GetWritten()) != before+1 || d.GetWritten()[before].Device != device {
				t.Fatalf("device %q: %+v, err=%v, written=%+v", device, res, err, d.GetWritten())
			}
		} else if !errors.Is(err, core.ErrInvalidWrite) || res != nil || len(d.GetWritten()) != before {
			t.Fatalf("should not dispatch to device %q: %+v, err=%v", device, res, err)
		}
		audit := e.WriteHistory()[0]
		if audit.Success != accept || audit.Device != device || audit.RequestID != cmd.RequestID {
			t.Fatalf("audit: %+v", audit)
		}
	}
	check(core.WriteRouteNone, "", false)
	d.caps = core.DriverCapabilities{CanWrite: true, WriteRoute: "unknown"}
	check(core.WriteRouteNone, "", false)
	d.caps.WriteRoute = ""
	check(core.WriteRouteDriverTag, "A", false)
	check(core.WriteRouteDriverTag, "", true)
	check(core.WriteRouteDriverTag, "", true) // correlation is not deduplication
	e.processing.cache.Update(core.DataPoint{Driver: "plc", Tag: "t", Device: "A"})
	check(core.WriteRouteDriverTag, "", false)
	e.processing.cache.Update(core.DataPoint{Driver: "plc", Tag: "t", Device: ""})
	check(core.WriteRouteDriverTag, "", false)
	e.processing.cache.Update(core.DataPoint{Driver: "plc", Tag: "t", Device: "B"})
	d.caps.WriteRoute = core.WriteRouteDeviceTag
	check(core.WriteRouteDeviceTag, "", false)
	check(core.WriteRouteDeviceTag, "other", false)
	check(core.WriteRouteDeviceTag, "A", true)
	check(core.WriteRouteDeviceTag, "B", true)
}

func TestWriteChecksDeviceEncodingBeforeDispatch(t *testing.T) {
	e := newTestEngine(t)
	d := registerTaggedDriver(e, "plc", []core.TagConfig{
		{Name: "x", Type: "uint16", Scale: 0.1}, {Name: "y", Type: "uint16", Scale: 0.01},
		{Name: "z", Type: "uint16", Scale: 2, Offset: 1}, {Name: "w", Type: "int64", Scale: 1},
		{Name: "dup"}, {Name: "dup"}, {Name: "bad", Type: "mystery"}, {Name: "float", Type: "float32", Scale: 0.01},
	})
	for _, tc := range []struct {
		tag   string
		dt    core.DataType
		value any
		raw   bool
		want  any
	}{
		{"x", core.TypeUint16, 120, true, uint16(120)}, {"x", core.TypeUint16, 120, false, uint16(1200)},
		{"y", core.TypeFloat64, 1.5, false, uint16(150)}, {"z", core.TypeUint16, 11, false, uint16(5)},
		{"w", core.TypeInt64, int64(math.MaxInt64), true, int64(math.MaxInt64)},
		{"x", core.TypeUint16, 65536, true, nil}, {"x", core.TypeUint16, 7000, false, nil},
		{"x", core.TypeInt32, 1, true, nil}, {"x", core.TypeFloat64, 1.25, false, nil},
		{"z", core.TypeUint16, 10, false, nil}, {"w", core.TypeInt64, int64(9007199254740993), false, nil},
		{"dup", core.TypeBool, false, true, nil}, {"bad", core.TypeBool, true, true, nil},
		{"float", core.TypeFloat32, float32(math.MaxFloat32), false, nil},
		{"missing", core.TypeUint16, 1.5, false, nil}, {"missing", core.TypeBool, 1, false, nil},
		{"missing", core.TypeInt64, float64(1 << 53), false, nil}, {"missing", core.TypeUint32, float32(1 << 24), false, nil},
		{"missing", core.DataType(200), true, false, nil},
	} {
		before := len(d.GetWritten())
		cmd := core.WriteCommand{Driver: "plc", Tag: tc.tag, Type: tc.dt, Value: tc.value, Raw: tc.raw}
		_, err := e.WriteTag(t.Context(), cmd)
		writes := d.GetWritten()
		if tc.want == nil {
			if !errors.Is(err, core.ErrInvalidWrite) || len(writes) != before {
				t.Errorf("unsafe dispatch: %+v err=%v", cmd, err)
			}
		} else if err != nil || len(writes) != before+1 || writes[before].Value != tc.want || !writes[before].Raw {
			t.Fatalf("%+v: want raw %v, got %+v err=%v", cmd, tc.want, writes, err)
		}
		audit := e.WriteHistory()[0]
		if audit.Value != cmd.Value || audit.Type != cmd.Type || audit.Raw != cmd.Raw {
			t.Fatalf("lost original command: %+v", audit)
		}
	}
}

func TestWriteHistoryCorrelationAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	e := auditEngine(t, path)
	cmd := core.WriteCommand{Driver: "plc", Tag: "t", Type: core.TypeUint64, Value: uint64(math.MaxUint64), Raw: true, Source: "api", Remote: "127.0.0.1:1234", RequestID: "request-a"}
	if _, err := e.WriteTag(t.Context(), cmd); err != nil {
		t.Fatal(err)
	}
	e.writes.writeAudits.close()
	e2 := auditEngine(t, path)
	capacity, configured := e2.WriteHistoryRetention()
	entries := e2.WriteHistory()
	if capacity != writeAuditCapacity || !configured || len(entries) != 1 || entries[0].Value != cmd.Value || !entries[0].Raw || entries[0].RequestID != cmd.RequestID || entries[0].Source != cmd.Source || entries[0].Remote != cmd.Remote {
		t.Fatalf("retention %d %t %+v", capacity, configured, entries)
	}
}

func TestCommandWriteRouteRejectionDoesNotRetry(t *testing.T) {
	e := newTestEngine(t)
	if err := e.writes.applyConfig(&core.EngineConfig{WriteRetryCount: 5}); err != nil || e.CommandRetryCount() != 5 {
		t.Fatal("retry configuration", err)
	}
	d := registerTaggedDriver(e, "plc", nil)
	cmd := core.WriteCommand{Driver: "plc", Device: "not-routable", Tag: "t", Type: core.TypeBool, Value: false, RequestID: "local"}
	e.writes.executeWriteWithRetry(cmd)
	dlq := e.DeadLetterEntries()
	if len(d.GetWritten()) != 0 || len(dlq) != 1 || dlq[0].Attempts != 1 || dlq[0].Command.RequestID != cmd.RequestID || len(e.WriteHistory()) != 1 {
		t.Fatalf("unexpected dispatch or retry: %+v", dlq)
	}
	if err := e.writes.applyConfig(&core.EngineConfig{}); err != nil || e.CommandRetryCount() != defaultWriteRetryCount {
		t.Fatal("retry default", err)
	}
}
