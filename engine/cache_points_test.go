package engine

import (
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

func TestConcurrentDeviceSnapshots(t *testing.T) {
	cache := NewLatestCache()
	var wg sync.WaitGroup
	for _, device := range []string{"a", "b", "c"} {
		wg.Go(func() {
			for i := range 500 {
				cache.Update(core.DataPoint{Driver: "plc", Tag: "temp", Device: device, Value: i})
				seen := map[string]bool{}
				for _, point := range cache.latestPoints("") {
					if seen[point.Device] {
						t.Errorf("duplicate %q", point.Device)
						return
					}
					seen[point.Device] = true
				}
			}
		})
	}
	wg.Wait()
	if got := cache.latestPoints("plc"); len(got) != 3 {
		t.Fatalf("missing device: %+v", got)
	}
}
