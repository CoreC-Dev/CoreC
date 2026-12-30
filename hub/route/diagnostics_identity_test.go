package route

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

type physicalSnapshot struct{ *snapshotEngine }

func (e physicalSnapshot) PausedDrivers() []string { return []string{"plc2"} }
func (e physicalSnapshot) LatestPoints(string) []core.DataPoint {
	a := e.values["plc2"]["temp"]
	a.Device = "A"
	a.Value = uint64(9007199254740993)
	a.Type = core.TypeUint64
	b := a
	b.Device = "B"
	b.Value = uint64(22)
	b.Timestamp = time.Now()
	return []core.DataPoint{b, a}
}

type narrowSnapshot struct {
	physicalSnapshot
	called bool
}

func (e *narrowSnapshot) LatestPoints(string) []core.DataPoint {
	panic("exact tag query must not request unrelated points")
}

func (e *narrowSnapshot) LatestTagPoints(driver, tag string) []core.DataPoint {
	if driver != "plc2" || tag != "temp" {
		panic("wrong query scope")
	}
	e.called = true
	return e.physicalSnapshot.LatestPoints(driver)
}

func TestDiagnosticExactTagKeepsAllDevices(t *testing.T) {
	base := physicalSnapshot{newSnapshotEngine()}
	narrow := &narrowSnapshot{physicalSnapshot: base}
	for _, eng := range []core.Engine{base, narrow} {
		s, status := snapshotFor(t, eng, "?driver=plc2&tag=temp&include=tag_value")
		if status != 200 || s.TagValuesComplete == nil || !*s.TagValuesComplete || len(s.Evidence) != 2 ||
			s.Evidence[0].Values["device"] != "A" || s.Evidence[1].Values["device"] != "B" {
			t.Fatal(status, s)
		}
		s, _ = snapshotFor(t, eng, "?driver=plc2&tag=temp&include=tag_value&limit=1")
		if s.TagValuesComplete == nil || *s.TagValuesComplete || len(s.Evidence) != 1 {
			t.Fatal(s)
		}
	}
	if !narrow.called {
		t.Fatal("exact capability ignored")
	}
}

func TestDiagnosticIdentity(t *testing.T) {
	e := physicalSnapshot{newSnapshotEngine()}
	e.events[0].Alert.Key = "r2|plc2|temp"
	e.events[0].Type = core.AlertCleared
	w := &e.writes[0]
	w.OutcomeUnknown = true
	w.Device = "A"
	w.RequestID = "0123456789abcdef0123456789abcdef"
	s, status := snapshotFor(t, e, "?driver=plc2")
	if status != 200 || s.TagValuesComplete == nil || !*s.TagValuesComplete {
		t.Fatal(status, s)
	}
	var seen []string
	for _, v := range s.Evidence {
		switch v.Kind {
		case "driver_status":
			if v.Values["paused"] != true {
				t.Fatal(v)
			}
		case "tag_value":
			if v.Values["device"] == "A" && (v.Values["value"] != "9007199254740993" || v.Values["stale"] != true) {
				t.Fatal(v)
			}
			seen = append(seen, v.Values["device"].(string))
		case "alerts":
			if v.Values["event"] != nil && v.Values["active_now"] != false {
				t.Fatal(v)
			}
		case "write_history":
			if v.Values["outcome_unknown"] != true || v.Values["device"] != "A" || v.Values["request_id"] != w.RequestID {
				t.Fatal(v)
			}
		}
	}
	if !slices.Equal(seen, []string{"A", "B"}) {
		t.Fatal(seen)
	}
}

func TestDiagnosticIncompletePointEnumeration(t *testing.T) {
	e := physicalSnapshot{newSnapshotEngine()}
	for i, eng := range []core.Engine{e, e.snapshotEngine} {
		s, _ := snapshotFor(t, eng, "?driver=plc2&include=tag_value&limit="+strconv.Itoa(i+1))
		if s.TagValuesComplete == nil || *s.TagValuesComplete {
			t.Fatal(s)
		}
	}
}

func TestDiagnosticTargetGap(t *testing.T) {
	s, _ := snapshotFor(t, newSnapshotEngine(), "?transport=retired")
	for _, ev := range s.Evidence {
		if ev.Scope == "target" || ev.Kind == "driver_status" || ev.Kind == "write_history" {
			t.Fatal(ev)
		}
	}
	if !slices.ContainsFunc(s.Unavailable, func(g snapshotGap) bool { return g.Kind == "transport_status" }) {
		t.Fatal(s)
	}
}
