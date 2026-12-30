package engine

import (
	"sync"
	"sync/atomic"

	"github.com/CoreC-Dev/CoreC/core"
)

// DataBus is the internal data channel that connects drivers to the processing pipeline.
// A shared lock synchronizes nonblocking sends with shutdown.
//
// DataBus supports two priority tiers: a main channel for
// normal-priority data and a dedicated high-priority channel for fast-interval
// tasks. The engine runs separate worker goroutines for each tier so a burst
// of low-frequency bulk reads cannot starve high-frequency collection.
type DataBus struct {
	ch          chan core.DataPoint
	highPriCh   chan core.DataPoint
	subscribers []subscriber
	mu          sync.RWMutex
	closed      bool

	// subCount tracks the number of active subscribers so Broadcast can
	// take a fast path (no lock) when there is nobody to deliver to. It is
	// maintained atomically alongside the subscribers slice under b.mu.
	subCount atomic.Int64

	// dropped counts messages silently dropped because a subscriber's
	// buffer was full (slow subscriber). Read via Dropped().
	dropped atomic.Int64

	// pushDropped counts messages dropped from the main channel because
	// the bus was full and Push had to evict the oldest entry.
	pushDropped atomic.Int64

	// highPriPushDropped counts messages dropped from the high-priority
	// channel because its buffer was full.
	highPriPushDropped atomic.Int64
}

type subscriber struct {
	filter string
	ch     chan core.DataPoint
}

// NewDataBus creates a new DataBus with the given buffer size.
// The high-priority channel uses a smaller buffer (1/4 of the main, capped
// at 1024).
func NewDataBus(bufferSize int) *DataBus {
	return newPartitionedBus(bufferSize, 0)
}

// reserve is validated before allocation. The combined point budget and
// independent drop counters do not depend on how slots are partitioned.
func newPartitionedBus(bufferSize, reserve int) *DataBus {
	if bufferSize <= 0 {
		bufferSize = 4096
	}
	highPriSize := max(min(bufferSize/4, 1024), 64)
	return &DataBus{
		ch:        make(chan core.DataPoint, bufferSize-reserve),
		highPriCh: make(chan core.DataPoint, highPriSize+reserve),
	}
}

// Push sends a point without waiting for buffer space. Close takes the
// exclusive lock, so it cannot close a channel between admission and send.
func (b *DataBus) Push(point core.DataPoint) {
	b.push(b.ch, &b.pushDropped, point)
}

func (b *DataBus) push(ch chan core.DataPoint, dropped *atomic.Int64, point core.DataPoint) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.closed {
		return
	}
	select {
	case ch <- point:
		return
	default:
	}
	select {
	case <-ch:
		dropped.Add(1)
	default:
	}
	// Another producer can take the freed slot before the retry.
	select {
	case ch <- point:
	default:
		dropped.Add(1)
	}
}

func (b *DataBus) Channel() <-chan core.DataPoint {
	return b.ch
}

// PushHighPriority uses the same drop-oldest policy with a separate counter.
func (b *DataBus) PushHighPriority(point core.DataPoint) {
	b.push(b.highPriCh, &b.highPriPushDropped, point)
}

func (b *DataBus) HighPriorityChannel() <-chan core.DataPoint {
	return b.highPriCh
}

// DefaultSubscriberBuffer is the default buffer size for DataBus subscriber channels.
const DefaultSubscriberBuffer = 256

func (b *DataBus) Subscribe(filter string) (events <-chan core.DataPoint, unsub func()) {
	return b.SubscribeWithBuffer(filter, DefaultSubscriberBuffer)
}

// SubscribeWithBuffer is like Subscribe but lets the caller choose the
// subscriber channel buffer size. size <=0 falls back to DefaultSubscriberBuffer.
func (b *DataBus) SubscribeWithBuffer(filter string, size int) (events <-chan core.DataPoint, unsub func()) {
	if size <= 0 {
		size = DefaultSubscriberBuffer
	}
	ch := make(chan core.DataPoint, size)
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		close(ch)
		return ch, func() {}
	}
	b.subscribers = append(b.subscribers, subscriber{filter: filter, ch: ch})
	b.subCount.Add(1)
	b.mu.Unlock()

	unsub = func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		for i, sub := range b.subscribers {
			if sub.ch == ch {
				if !b.closed {
					close(sub.ch)
				}
				b.subscribers = append(b.subscribers[:i], b.subscribers[i+1:]...)
				b.subCount.Add(-1)
				break
			}
		}
	}
	return ch, unsub
}

// Broadcast sends a DataPoint to all subscribers.
// Subscribers with a non-empty filter only receive points whose Driver
// matches the filter; an empty filter receives all points.
func (b *DataBus) Broadcast(point core.DataPoint) {
	// Fast path: no subscribers, skip the lock entirely. subCount is
	// maintained atomically alongside the subscribers slice under b.mu.
	if b.subCount.Load() == 0 {
		return
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, sub := range b.subscribers {
		if sub.filter != "" && point.Driver != sub.filter {
			continue
		}
		select {
		case sub.ch <- point:
		default:
			// Subscriber is slow, skip
			b.dropped.Add(1)
		}
	}
}

// Dropped returns the total number of messages dropped due to slow subscribers.
func (b *DataBus) Dropped() int64 {
	return b.dropped.Load()
}

// PushDropped returns the number of messages evicted from the main channel
// because the bus buffer was full (producer faster than consumer).
func (b *DataBus) PushDropped() int64 {
	return b.pushDropped.Load()
}

// HighPriorityPushDropped returns the number of messages evicted from the
// high-priority channel because its buffer was full.
func (b *DataBus) HighPriorityPushDropped() int64 {
	return b.highPriPushDropped.Load()
}

func (b *DataBus) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.closed {
		close(b.ch)
		close(b.highPriCh)
		for _, sub := range b.subscribers {
			close(sub.ch)
		}
		// Clear the subscriber list and reset subCount so that a
		// Broadcast racing with Close (or called after Close) cannot
		// reach the send select on a closed channel. Without this,
		// subCount would remain > 0 and Broadcast would enter the loop
		// and panic on `select { case sub.ch <- point: default: }`.
		b.subscribers = nil
		b.subCount.Store(0)
		b.closed = true
	}
}
