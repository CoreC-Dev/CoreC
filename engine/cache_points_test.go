package engine

import (
	"reflect"
	"sync"
	"testing"

	"github.com/CoreC-Dev/CoreC/core"
)

func TestLatestPointsRetainsPhysicalIdentity(t *testing.T) {
	e := New().(*CoreCEngine)
	var snapshots core.PointSnapshotProvider = e
	cache := e.processing.cache
	for i, device := range []string{"", "rack::1", "rack::2", "rack::1", ""} {
		cache.Update(core.DataPoint{Driver: "plc-a", Device: device, Tag: "temp", Value: i})
	}
	cache.Update(core.DataPoint{Driver: "plc-b", Tag: "temp", Value: 10})
	cache.Update(core.DataPoint{Driver: "plc-a", Tag: "pump", Value: 11})
	got := snapshots.LatestPoints("plc-a")
	want := map[[2]string]int{{"", "temp"}: 4, {"rack::1", "temp"}: 3, {"rack::2", "temp"}: 2, {"", "pump"}: 11}
	for i := range got {
		p := &got[i]
		key := [2]string{p.Device, p.Tag}
		if v, ok := want[key]; !ok || p.Driver != "plc-a" || p.Value != v {
			t.Fatalf("unexpected or duplicate point: %+v", p)
		}
		delete(want, key)
		p.IsStale = true
	}
	if len(want) != 0 || len(snapshots.LatestPoints("")) != 5 || len(snapshots.LatestPoints("missing")) != 0 {
		t.Fatalf("missing %v; all points: %+v", want, snapshots.LatestPoints(""))
	}
	if p, ok := cache.Get("plc-a", "temp"); !ok || p.IsStale || p.Value != 4 || e.LatestValues("plc-a")["temp"].Value != 4 {
		t.Fatalf("legacy projection or ownership changed: %+v", p)
	}
	cache.DeleteTag("plc-a", "temp")
	if left := snapshots.LatestPoints("plc-a"); len(left) != 1 || left[0].Tag != "pump" || len(e.LatestValues("plc-a")) != 1 {
		t.Fatalf("tag eviction: %+v", left)
	}
	cache.DeleteDriver("plc-a")
	if left := snapshots.LatestPoints(""); len(left) != 1 || left[0].Driver != "plc-b" {
		t.Fatalf("driver eviction: %+v", left)
	}
	cache.Clear()
	if left := snapshots.LatestPoints(""); len(left) != 0 {
		t.Fatalf("clear: %+v", left)
	}
}

func TestLatestTagPointsMatchesFilteredSnapshot(t *testing.T) {
	cache := NewLatestCache()
	for _, driver := range []string{"plc-a", "plc-b"} {
		for _, tag := range []string{"temp", "Temp", "temp.1", ""} {
			for i, device := range []string{"", "rack::1", "rack::2", "rack::1"} {
				cache.Update(core.DataPoint{Driver: driver, Tag: tag, Device: device, Value: i, IsStale: i == 2})
			}
		}
	}
	check := func(driver, tag string) {
		t.Helper()
		want := make(map[[2]string]core.DataPoint)
		full := cache.latestPoints(driver)
		for i := range full {
			p := &full[i]
			if p.Tag == tag {
				want[[2]string{p.Driver, p.Device}] = *p
			}
		}
		got := cache.latestTagPoints(driver, tag)
		for i := range got {
			p := &got[i]
			key := [2]string{p.Driver, p.Device}
			if expected, ok := want[key]; !ok || !reflect.DeepEqual(*p, expected) {
				t.Fatalf("unexpected or duplicate point for %q/%q: %+v", driver, tag, p)
			}
			delete(want, key)
			p.Value = -1
		}
		if len(want) != 0 {
			t.Fatalf("missing points for %q/%q: %+v", driver, tag, want)
		}
	}
	check("plc-a", "temp")
	check("", "temp")
	check("plc-a", "")
	check("plc-a", "missing")
	check("missing", "temp")
	if p, ok := cache.Get("plc-a", "temp"); !ok || p.Value != 3 {
		t.Fatalf("snapshot mutation changed cache: %+v", p)
	}
	cache.DeleteTag("plc-a", "temp")
	check("", "temp")
	cache.DeleteDriver("plc-b")
	check("", "temp")
}

func TestConcurrentDeviceSnapshots(t *testing.T) {
	cache := NewLatestCache()
	var wg sync.WaitGroup
	for _, device := range []string{"a", "b", "c"} {
		wg.Go(func() {
			for i := range 500 {
				cache.Update(core.DataPoint{Driver: "plc", Tag: "temp", Device: device, Value: i})
				for _, points := range [][]core.DataPoint{cache.latestPoints(""), cache.latestTagPoints("plc", "temp")} {
					seen := map[string]bool{}
					for j := range points {
						name := points[j].Device
						if seen[name] {
							t.Errorf("duplicate %q", name)
							return
						}
						seen[name] = true
					}
				}
			}
		})
	}
	wg.Wait()
	if got := cache.latestPoints("plc"); len(got) != 3 {
		t.Fatalf("missing device: %+v", got)
	}
}
