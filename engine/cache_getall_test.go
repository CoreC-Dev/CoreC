package engine

import (
	"reflect"
	"sync"
	"testing"

	"github.com/CoreC-Dev/CoreC/core"
)

// GetAll returns the latest value for every tag across all
// drivers and shards. When two drivers share a tag name, the last one
// visited wins (the DataPoint carries its own Driver field).

func TestCacheGetAllEmpty(t *testing.T) {
	c := NewLatestCache()
	all := c.GetAll()
	if len(all) != 0 {
		t.Errorf("expected empty map, got %d entries", len(all))
	}
}

func TestCacheGetAllSingleDriver(t *testing.T) {
	c := NewLatestCache()
	c.Update(core.DataPoint{Driver: "drv1", Tag: "temp", Value: 42.5})
	c.Update(core.DataPoint{Driver: "drv1", Tag: "humid", Value: 60.0})

	all := c.GetAll()
	if len(all) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(all))
	}
	if all["temp"].Value != 42.5 {
		t.Errorf("temp = %v, want 42.5", all["temp"].Value)
	}
	if all["humid"].Value != 60.0 {
		t.Errorf("humid = %v, want 60.0", all["humid"].Value)
	}
}

func TestCacheGetAllMultipleDriversSharedTag(t *testing.T) {
	c := NewLatestCache()
	c.Update(core.DataPoint{Driver: "drv1", Tag: "temp", Value: 10.0})
	c.Update(core.DataPoint{Driver: "drv2", Tag: "temp", Value: 20.0})

	all := c.GetAll()
	if len(all) != 1 {
		t.Fatalf("expected 1 entry (shared tag), got %d", len(all))
	}
	// This pair visits drv2's shard last. The result is not arrival order.
	dp := all["temp"]
	if dp.Value != 20.0 || dp.Driver != "drv2" {
		t.Errorf("temp = %v from %q, want 20.0 from drv2", dp.Value, dp.Driver)
	}
	for _, driver := range []string{"plc-a", "plc-b", "plc-a"} {
		c.Update(core.DataPoint{Driver: driver, Tag: "shared"})
		if p := c.GetAll()["shared"]; p.Driver != "plc-a" {
			t.Fatalf("legacy projection must follow shard order; got %q", p.Driver)
		}
	}
}

func TestCacheProjectNamesMatchesGetAll(t *testing.T) {
	cache := NewLatestCache()
	if cacheShardIdx("plc1") != cacheShardIdx("plc38") || cacheShardIdx("plc5") >= cacheShardIdx("plc1") {
		t.Fatal("fixture requires plc1 and plc38 in the same shard after plc5")
	}
	cache.Update(core.DataPoint{Driver: "plc38", Tag: "temp", Device: "A", Value: 1})
	cache.Update(core.DataPoint{Driver: "plc38", Tag: "temp", Device: "B", Value: 2})
	cache.Update(core.DataPoint{Driver: "plc1", Tag: "temp", Value: 3})
	cache.Update(core.DataPoint{Driver: "plc5", Tag: "temp", Value: 4})
	cache.Update(core.DataPoint{Driver: "plc5", Tag: "pressure", Value: 5})
	cache.Update(core.DataPoint{Driver: "plc1", Tag: "other", Value: 6})

	check := func(driver string) {
		t.Helper()
		want := cache.GetAll()
		delete(want, "other")
		got := cache.projectNames([]string{"pressure", "temp", "missing", "temp"})
		if !reflect.DeepEqual(got, want) || got["temp"].Driver != driver {
			t.Fatalf("projection = %+v, want %+v with temp from %q", got, want, driver)
		}
	}
	check("plc38")
	cache.DeleteTag("plc38", "temp")
	check("plc1")
	cache.DeleteDriver("plc1")
	check("plc5")
	cache.Clear()
	check("")
}

func TestCacheProjectNamesSingleDriverSnapshot(t *testing.T) {
	cache := NewLatestCache()
	cache.Update(core.DataPoint{Driver: "plc", Tag: "x", Value: 0})
	cache.Update(core.DataPoint{Driver: "plc", Tag: "y", Value: 0})
	dc := cache.shards[cacheShardIdx("plc")].drivers["plc"]
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 500 {
			dc.mu.Lock()
			dc.values["x"] = core.DataPoint{Driver: "plc", Tag: "x", Value: i}
			dc.values["y"] = core.DataPoint{Driver: "plc", Tag: "y", Value: i}
			dc.mu.Unlock()
		}
	})
	defer wg.Wait()
	for range 500 {
		got := cache.projectNames([]string{"x", "y"})
		if len(got) != 2 || got["x"].Value != got["y"].Value {
			t.Fatalf("split driver snapshot: %+v", got)
		}
	}
}

func TestCacheGetAllReflectsUpdates(t *testing.T) {
	c := NewLatestCache()
	c.Update(core.DataPoint{Driver: "drv1", Tag: "count", Value: 1})
	c.Update(core.DataPoint{Driver: "drv1", Tag: "count", Value: 2})

	all := c.GetAll()
	if all["count"].Value != 2 {
		t.Errorf("expected latest value 2, got %v", all["count"].Value)
	}
}

func TestCacheGetAllAfterClear(t *testing.T) {
	c := NewLatestCache()
	c.Update(core.DataPoint{Driver: "drv1", Tag: "x", Value: 1})
	c.Clear()

	all := c.GetAll()
	if len(all) != 0 {
		t.Errorf("expected empty after Clear, got %d", len(all))
	}
}
