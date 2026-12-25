package notify

import (
	"sync"
	"time"
)

// cooldownTracker suppresses repeated notifications for the same rule key
// within a configurable window. This prevents high-frequency tag updates
// from flooding alert channels (e.g. a value oscillating around a threshold
// at 200ms intervals).
type cooldownTracker struct {
	mu       sync.Mutex
	window   time.Duration
	lastSent map[string]time.Time
}

// newCooldownTracker creates a tracker with the given suppression window.
// A zero or negative window disables suppression.
func newCooldownTracker(window time.Duration) *cooldownTracker {
	return &cooldownTracker{
		window:   window,
		lastSent: make(map[string]time.Time),
	}
}

// reserve suppresses concurrent sends for the same key. The timestamp also
// identifies the reservation if a send fails after a newer window starts.
func (c *cooldownTracker) reserve(key string, now time.Time) bool {
	if c == nil || c.window <= 0 {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	last, exists := c.lastSent[key]
	if exists && now.Sub(last) < c.window {
		return false
	}
	c.lastSent[key] = now
	return true
}

func (c *cooldownTracker) release(key string, reserved time.Time) {
	if c == nil || c.window <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lastSent[key].Equal(reserved) {
		delete(c.lastSent, key)
	}
}
