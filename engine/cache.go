package engine

import (
	"hash/fnv"
	"maps"
	"slices"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/CoreC-Dev/CoreC/core"
)

const numCacheShards = 64

// LatestCache maintains the most recent value for each tag.
// It is sharded by driver name to reduce mutex contention when
// multiple processing workers update the cache concurrently.
type LatestCache struct {
	shards [numCacheShards]cacheShard
}

type cacheShard struct {
	mu      sync.RWMutex
	drivers map[string]*driverCache
}

// driverCache holds values for one driver and maintains an
// atomic snapshot so that GetByDriver avoids a full map copy
// when the data hasn't changed since the last snapshot.
type driverCache struct {
	mu     sync.RWMutex
	values map[string]core.DataPoint
	// values holds the last update per tag for name-only reads. Keep the
	// other devices only for tags that actually have multiple identities.
	otherDevices map[string]map[string]core.DataPoint
	snapshot     atomic.Pointer[map[string]core.DataPoint]
	dirty        atomic.Bool
}

func NewLatestCache() *LatestCache {
	c := &LatestCache{}
	for i := range c.shards {
		c.shards[i].drivers = make(map[string]*driverCache)
	}
	return c
}

func cacheShardIdx(driver string) int {
	h := fnv.New32a()
	h.Write([]byte(driver))
	return int(h.Sum32() % numCacheShards)
}

func (c *LatestCache) Update(point core.DataPoint) {
	idx := cacheShardIdx(point.Driver)
	shard := &c.shards[idx]

	shard.mu.RLock()
	dc, ok := shard.drivers[point.Driver]
	shard.mu.RUnlock()

	if !ok {
		shard.mu.Lock()
		dc, ok = shard.drivers[point.Driver]
		if !ok {
			dc = &driverCache{values: make(map[string]core.DataPoint)}
			shard.drivers[point.Driver] = dc
		}
		shard.mu.Unlock()
	}

	dc.mu.Lock()
	if prev, exists := dc.values[point.Tag]; exists && prev.Device != point.Device {
		if dc.otherDevices == nil {
			dc.otherDevices = make(map[string]map[string]core.DataPoint)
		}
		devices := dc.otherDevices[point.Tag]
		if devices == nil {
			devices = make(map[string]core.DataPoint)
			dc.otherDevices[point.Tag] = devices
		}
		devices[prev.Device] = prev
		delete(devices, point.Device)
	}
	dc.values[point.Tag] = point
	// Set dirty under the same lock that publishes the value: a reader
	// between Unlock and Store would see the new value but a false dirty
	// flag and take the stale fast-path snapshot.
	dc.dirty.Store(true)
	dc.mu.Unlock()
}

// matchesWriteTarget checks all cached identities, not just the latest
// point selected by the name-only view. A never-read tag may be write-only.
func (c *LatestCache) matchesWriteTarget(driver, device, tag string) bool {
	if c == nil {
		return true
	}
	shard := &c.shards[cacheShardIdx(driver)]
	shard.mu.RLock()
	dc := shard.drivers[driver]
	shard.mu.RUnlock()
	if dc == nil {
		return true
	}
	dc.mu.RLock()
	defer dc.mu.RUnlock()
	point, ok := dc.values[tag]
	if !ok {
		return true
	}
	others := dc.otherDevices[tag]
	if device == "" {
		return point.Device == "" && len(others) == 0
	}
	_, found := others[device]
	return point.Device == device || found
}

// Get retrieves the latest value for a specific driver and tag.
func (c *LatestCache) Get(driver, tag string) (core.DataPoint, bool) {
	idx := cacheShardIdx(driver)
	shard := &c.shards[idx]

	shard.mu.RLock()
	dc, ok := shard.drivers[driver]
	shard.mu.RUnlock()
	if !ok {
		return core.DataPoint{}, false
	}

	dc.mu.RLock()
	defer dc.mu.RUnlock()
	point, ok := dc.values[tag]
	return point, ok
}

// GetByDriver retrieves all latest values for a driver.
// It returns an atomic snapshot that is reused across calls
// when the data hasn't changed, avoiding a full map copy.
func (c *LatestCache) GetByDriver(driver string) map[string]core.DataPoint {
	idx := cacheShardIdx(driver)
	shard := &c.shards[idx]

	shard.mu.RLock()
	dc, ok := shard.drivers[driver]
	shard.mu.RUnlock()
	if !ok {
		return nil
	}

	if !dc.dirty.Load() {
		if p := dc.snapshot.Load(); p != nil {
			return *p
		}
	}

	// Slow path: rebuild snapshot under the write lock so that no
	// concurrent Update can race between our map copy and the
	// snapshot store / dirty clear. Without the write lock here,
	// an Update that sets dirty=true after our copy but before we
	// store dirty=false would be lost, leaving a stale snapshot.
	dc.mu.Lock()
	snap := make(map[string]core.DataPoint, len(dc.values))
	for k := range dc.values {
		snap[k] = dc.values[k]
	}
	dc.snapshot.Store(&snap)
	dc.dirty.Store(false)
	dc.mu.Unlock()
	return snap
}

// latestPoints copies each driver under its own read lock. The result is
// complete for the scanned scope, not an atomic cut across drivers.
func (c *LatestCache) latestPoints(driver string) []core.DataPoint {
	return c.snapshotPoints(driver, nil)
}

// latestTagPoints returns all device identities for the exact tag. An empty
// driver selects all drivers, as in latestPoints.
func (c *LatestCache) latestTagPoints(driver, tag string) []core.DataPoint {
	return c.snapshotPoints(driver, &tag)
}

func (c *LatestCache) snapshotPoints(driver string, tag *string) []core.DataPoint {
	points := make([]core.DataPoint, 0)
	if driver != "" {
		shard := &c.shards[cacheShardIdx(driver)]
		shard.mu.RLock()
		if dc := shard.drivers[driver]; dc != nil {
			points = dc.appendPoints(points, tag)
		}
		shard.mu.RUnlock()
		return points
	}
	for i := range c.shards {
		shard := &c.shards[i]
		shard.mu.RLock()
		for _, dc := range shard.drivers {
			points = dc.appendPoints(points, tag)
		}
		shard.mu.RUnlock()
	}
	return points
}

func (dc *driverCache) appendPoints(dst []core.DataPoint, tag *string) []core.DataPoint {
	dc.mu.RLock()
	defer dc.mu.RUnlock()
	if tag != nil {
		if point, ok := dc.values[*tag]; ok {
			others := dc.otherDevices[*tag]
			dst = slices.Grow(dst, 1+len(others))
			dst = append(dst, point)
			dst = appendPointValues(dst, others)
		}
		return dst
	}
	dst = slices.Grow(dst, len(dc.values))
	dst = appendPointValues(dst, dc.values)
	for _, devices := range dc.otherDevices {
		dst = appendPointValues(dst, devices)
	}
	return dst
}

func appendPointValues(dst []core.DataPoint, values map[string]core.DataPoint) []core.DataPoint {
	for key := range values {
		dst = append(dst, values[key])
	}
	return dst
}

// GetAll projects cached values onto tag names. Collisions are resolved by
// shard traversal order, then by sorted driver name within each shard.
func (c *LatestCache) GetAll() map[string]core.DataPoint {
	return c.projectNames(nil)
}

// projectNames reads the requested names (nil means all) in GetAll order.
// Each driver's names are observed under one lock, not across drivers.
func (c *LatestCache) projectNames(tags []string) map[string]core.DataPoint {
	all := make(map[string]core.DataPoint, len(tags))
	var names []string
	for i := range c.shards {
		shard := &c.shards[i]
		shard.mu.RLock()
		names = slices.Grow(names[:0], len(shard.drivers))
		for name := range shard.drivers {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			dc := shard.drivers[name]
			dc.mu.RLock()
			if tags == nil {
				maps.Copy(all, dc.values)
			} else {
				for _, tag := range tags {
					if point, ok := dc.values[tag]; ok {
						all[tag] = point
					}
				}
			}
			dc.mu.RUnlock()
		}
		shard.mu.RUnlock()
	}
	return all
}

// DeleteDriver evicts every cached value of the named driver. Called on
// RemoveDriver so a deleted driver's last values stop appearing in
// GET /tags and derived-tag inputs.
func (c *LatestCache) DeleteDriver(driver string) {
	idx := cacheShardIdx(driver)
	shard := &c.shards[idx]

	shard.mu.Lock()
	if dc, ok := shard.drivers[driver]; ok {
		delete(shard.drivers, driver)
		// Drop the atomic snapshot too: GetByDriver would otherwise
		// keep serving the deleted driver's last snapshot until the
		// next rebuild (which would never come — no more Updates).
		dc.mu.Lock()
		dc.snapshot.Store(nil)
		dc.dirty.Store(false)
		dc.mu.Unlock()
	}
	shard.mu.Unlock()
}

// DeleteTag evicts all device identities of a tag removed by tags-file reload.
func (c *LatestCache) DeleteTag(driver, tag string) {
	idx := cacheShardIdx(driver)
	shard := &c.shards[idx]

	shard.mu.RLock()
	dc, ok := shard.drivers[driver]
	shard.mu.RUnlock()
	if !ok {
		return
	}

	dc.mu.Lock()
	delete(dc.values, tag)
	delete(dc.otherDevices, tag)
	dc.dirty.Store(true)
	dc.mu.Unlock()
}

func (c *LatestCache) Clear() {
	for i := range c.shards {
		shard := &c.shards[i]
		shard.mu.Lock()
		shard.drivers = make(map[string]*driverCache)
		shard.mu.Unlock()
	}
}
