package engine

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

// Each scripted result is relative to the subset sent on that attempt.
type deliveryTransport struct {
	flakyTransport
	results []error
	calls   [][]string
}

func (tr *deliveryTransport) PublishBatch(ctx context.Context, points []core.DataPoint) error {
	var tags []string
	for i := range points {
		tags = append(tags, points[i].Tag)
	}
	tr.calls = append(tr.calls, tags)
	if len(tr.results) == 0 {
		return ctx.Err()
	}
	err := tr.results[0]
	tr.results = tr.results[1:]
	return err
}

func newDeliveryTest(t *testing.T, maxEntries int) (e *CoreCEngine, b *transportBatcher, primary, backup *deliveryTransport) {
	t.Helper()
	e = New().(*CoreCEngine)
	e.runtime.ctx = t.Context()
	m := e.transportMgr
	if maxEntries > 0 {
		ob, err := NewOfflineBuffer(t.TempDir(), maxEntries)
		if err != nil {
			t.Fatal(err)
		}
		ob.onEvict = m.recordEviction
		m.offlineBuffer = ob
	}
	cfg := core.TransportConfig{Name: "primary", Fallback: "backup", BatchSize: 4, RetryCount: 1}
	primary, backup = &deliveryTransport{}, &deliveryTransport{}
	primary.name, backup.name = cfg.Name, cfg.Fallback
	m.transports[primary.name], m.transports[backup.name] = primary, backup
	m.routes[primary.name] = m.newRoute(cfg)
	m.routes[backup.name] = m.newRoute(core.TransportConfig{Name: backup.name, Fallback: cfg.Name})
	b = newTransportBatcher(primary, cfg, m.offlineBuffer, nil, nil, e.stats.onBatchPublish, time.Second)
	b.retry.route = m.routes[primary.name]
	b.ctx = t.Context()
	b.buf.flushBatches = make(chan []core.DataPoint, 1)
	m.batchers[primary.name] = b
	return e, b, primary, backup
}

func TestDeliverySubsetRetryFallbackBufferAndPartialReplay(t *testing.T) {
	e, b, primary, backup := newDeliveryTest(t, 10)
	primary.results = []error{&core.BatchPublishError{Failed: []int{3, 1, 2}}, errors.New("offline")}
	backup.results = []error{&core.BatchPublishError{Failed: []int{2, 0}}}
	for _, tag := range []string{"a", "b", "c", "d"} {
		e.processing.publishToTargets(core.DataPoint{Tag: tag}, []string{"primary"})
	}
	s := e.Stats()
	if s.TotalPublish != 0 || s.TransportStats["primary"].Delivery.Enqueued != 4 {
		t.Fatalf("enqueue must not count as publish: %+v", s)
	}
	b.drainFlushBatches()
	if !reflect.DeepEqual(primary.calls, [][]string{{"a", "b", "c", "d"}, {"b", "c", "d"}}) ||
		!reflect.DeepEqual(backup.calls, [][]string{{"b", "c", "d"}}) {
		t.Fatalf("unexpected subsets: primary=%v fallback=%v", primary.calls, backup.calls)
	}
	s = e.Stats()
	d := s.TransportStats["primary"].Delivery
	if s.TotalPublish != 2 || d.Primary != 1 || d.FallbackAttempted != 3 || d.FallbackDelivered != 1 ||
		d.Buffered != 2 || d.Dropped != 0 || s.TransportStats["backup"].Delivery.Primary != 0 {
		t.Fatalf("primary delivery=%+v total=%d", d, s.TotalPublish)
	}
	checkPartialReplay(t, e, b, primary, backup)
}

func checkPartialReplay(t *testing.T, e *CoreCEngine, b *transportBatcher, primary, backup *deliveryTransport) {
	t.Helper()
	primary.results = []error{&core.BatchPublishError{Failed: []int{1}}}
	b.drainOnce()
	if !slices.Equal(primary.calls[2], []string{"b", "d"}) || b.OfflineBufferPending() != 1 || b.OfflineBufferDrained() != 0 {
		t.Fatalf("first replay: %v", primary.calls)
	}
	// Reopen the file store to exercise persisted partial progress.
	var err error
	b.offlineBuffer, err = NewOfflineBuffer(b.offlineBuffer.dir, 10)
	if err != nil {
		t.Fatal(err)
	}
	b.drainOnce()
	s := e.Stats()
	if !slices.Equal(primary.calls[3], []string{"d"}) || len(backup.calls) != 1 || b.OfflineBufferPending() != 0 ||
		s.TotalPublish != 4 || s.TransportStats["primary"].Delivery.Replayed != 2 {
		t.Fatalf("repeat replay: calls=%v total=%d delivery=%+v", primary.calls, s.TotalPublish, s.TransportStats["primary"].Delivery)
	}
}

func TestDeliveryFallbackOnceAndTerminalFailure(t *testing.T) {
	for _, tc := range []struct {
		name                                   string
		disk, unavailable, failDisk, cancelled bool
	}{
		{name: "no buffer"},
		{name: "missing backup", unavailable: true, disk: true},
		{name: "persistence failed", disk: true, failDisk: true},
		{name: "cancelled", disk: true, cancelled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			capacity := 0
			if tc.disk {
				capacity = 5
			}
			e, b, primary, backup := newDeliveryTest(t, capacity)
			b.retry.retryCount = 0
			primary.results = []error{errors.New("unavailable")}
			backup.results = []error{errors.New("unavailable")}
			p := core.DataPoint{Tag: "unconfirmed"}
			if tc.unavailable {
				delete(e.transportMgr.transports, "backup")
			}
			if tc.failDisk {
				p.Value = make(chan int)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancelled {
				cancel()
			}
			if b.retry.publishWithRetryAndBuffer(ctx, []core.DataPoint{p}) {
				t.Fatal("unexpected delivery")
			}
			d := e.Stats().TransportStats["primary"].Delivery
			wantAttempts := 1
			if tc.unavailable || tc.cancelled {
				wantAttempts = 0
			}
			if len(primary.calls) > 1 || len(backup.calls) != wantAttempts || d.FallbackAttempted != uint64(wantAttempts) ||
				d.Dropped+d.Buffered != 1 || (d.Buffered == 1) != (tc.disk && !tc.failDisk) || e.Stats().TotalPublish != 0 {
				t.Fatalf("primary=%v backup=%v stats=%+v", primary.calls, backup.calls, d)
			}
		})
	}
}

func TestDeliverySyncAndSnapshotIsolation(t *testing.T) {
	e, _, primary, backup := newDeliveryTest(t, 0)
	delete(e.transportMgr.batchers, "primary")
	primary.failNext.Store(true)
	for range 2 {
		e.processing.publishToTargets(core.DataPoint{Tag: "p"}, []string{"primary"})
	}
	d := e.Stats().TransportStats["primary"].Delivery
	if d.Enqueued != 0 || d.Primary != 1 || d.FallbackDelivered != 1 || len(backup.calls) != 1 || e.Stats().TotalPublish != 2 {
		t.Fatalf("sync delivery=%+v", d)
	}
	want := []string{core.DeliveryPrimaryFailed, core.DeliveryFallbackDelivered, core.DeliveryPrimaryRecovered}
	var kinds []string
	for _, ev := range d.Events {
		kinds = append(kinds, ev.Kind)
	}
	if !slices.Equal(kinds, want) {
		t.Fatalf("events=%v", kinds)
	}
	d.Events[0].Kind = "modified"
	for _, tr := range e.ListTransports() {
		if tr.Name == "primary" && tr.Delivery.Events[0].Kind != want[0] {
			t.Fatal("caller owns a reference to live events")
		}
	}
}

func TestDeliveryTracksQueueAndDiskEvictionByOriginalOwner(t *testing.T) {
	e, b, _, _ := newDeliveryTest(t, 1)
	ob := b.offlineBuffer
	if err := ob.Push([]core.DataPoint{{Tag: "a"}, {Tag: "b"}}, "backup"); err != nil {
		t.Fatal(err)
	}
	if err := ob.Push([]core.DataPoint{{Tag: "new"}}, "primary"); err != nil {
		t.Fatal(err)
	}
	for range 8 {
		_ = b.publish(t.Context(), core.DataPoint{Tag: "p"})
	}
	stats := e.Stats().TransportStats
	if stats["primary"].Delivery.Dropped != 4 || stats["backup"].Delivery.Dropped != 2 {
		t.Fatalf("primary=%+v backup=%+v", stats["primary"].Delivery, stats["backup"].Delivery)
	}
	b.stop()
	if e.Stats().TransportStats["primary"].Delivery.Primary != 4 {
		t.Fatal("shutdown failed to flush queued batch")
	}
}

func TestDeliveryHistoryIsBounded(t *testing.T) {
	e, _, _, _ := newDeliveryTest(t, 0)
	route := e.transportMgr.routes["primary"]
	for range deliveryHistorySize {
		route.record(core.DeliveryBuffered, 1)
		route.record(core.DeliveryDropped, 1)
	}
	route.record(core.DeliveryDropped, 2)
	s := route.snapshot()
	if len(s.Events) != deliveryHistorySize || s.Events[len(s.Events)-1].Points != 3 || s.Dropped != deliveryHistorySize+2 {
		t.Fatalf("events not bounded and coalesced: %+v", s)
	}
}
