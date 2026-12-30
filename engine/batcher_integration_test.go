package engine

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/CoreC-Dev/CoreC/common/testutil"

	"github.com/CoreC-Dev/CoreC/core"
)

// flakyTransport is a mock Transport whose PublishBatch can be controlled
// to succeed or fail. It records all successfully published points.
type flakyTransport struct {
	name      string
	published []core.DataPoint
	mu        sync.Mutex
	pubCount  atomic.Int64
	failCount atomic.Int64
	// failNext makes the next PublishBatch call return err.
	failNext atomic.Bool
	// alwaysFail makes all PublishBatch calls return err.
	alwaysFail atomic.Bool
}

func (t *flakyTransport) Init(_ context.Context, cfg core.TransportConfig) error {
	t.name = cfg.Name
	return nil
}
func (t *flakyTransport) Start(_ context.Context) error { return nil }
func (t *flakyTransport) Stop() error                   { return nil }
func (t *flakyTransport) Publish(ctx context.Context, point core.DataPoint) error {
	return t.PublishBatch(ctx, []core.DataPoint{point})
}
func (t *flakyTransport) PublishBatch(_ context.Context, points []core.DataPoint) error {
	if t.alwaysFail.Load() {
		t.failCount.Add(1)
		return errors.New("transport unavailable")
	}
	if t.failNext.Load() {
		t.failNext.Store(false)
		t.failCount.Add(1)
		return errors.New("transient publish error")
	}
	t.mu.Lock()
	t.published = append(t.published, points...)
	t.mu.Unlock()
	t.pubCount.Add(int64(len(points)))
	return nil
}
func (t *flakyTransport) OnCommand() <-chan core.WriteCommand { return nil }
func (t *flakyTransport) OnData() <-chan core.DataPoint       { return nil }
func (t *flakyTransport) Name() string                        { return t.name }
func (t *flakyTransport) Type() string                        { return "flaky" }
func (t *flakyTransport) Status() core.TransportStatus {
	return core.TransportStatus{Name: t.name, Type: "flaky", State: core.StateConnected}
}

func (t *flakyTransport) getPublished() []core.DataPoint {
	t.mu.Lock()
	defer t.mu.Unlock()
	cp := make([]core.DataPoint, len(t.published))
	copy(cp, t.published)
	return cp
}

// TestBatcherPublishFlush verifies that publish() buffers points and
// flushes when the buffer reaches batchSize, delivering them via
// PublishBatch.
func TestBatcherPublishFlush(t *testing.T) {
	tr := &flakyTransport{}
	cfg := core.TransportConfig{
		Name:          "test",
		BatchSize:     3,
		FlushInterval: "10s", // long interval; we trigger flush via batch size
	}
	b := newTransportBatcher(tr, cfg, nil, nil, nil, nil, time.Second)
	if b == nil {
		t.Fatal("expected non-nil batcher")
	}

	ctx := t.Context()
	b.start(ctx)
	defer b.stop()

	// Send 3 points — should trigger a flush.
	for i := range 3 {
		_ = b.publish(ctx, core.DataPoint{
			Driver: "plc", Tag: "t", Value: float64(i), Timestamp: time.Now(),
		})
	}

	if !testutil.WaitFor(time.Second, func() bool { return tr.pubCount.Load() == 3 }) {
		t.Fatalf("expected 3 published, got %d", tr.pubCount.Load())
	}

	pts := tr.getPublished()
	if len(pts) != 3 {
		t.Fatalf("expected 3 points, got %d", len(pts))
	}
	for i, p := range pts {
		if p.Value != float64(i) {
			t.Errorf("point %d: expected value %v, got %v", i, float64(i), p.Value)
		}
	}
}

// TestBatcherFlushInterval verifies that the periodic flush loop
// delivers buffered points without filling the batch.
func TestBatcherFlushInterval(t *testing.T) {
	tr := &flakyTransport{}
	cfg := core.TransportConfig{
		Name:          "test",
		BatchSize:     100, // large; won't fill
		FlushInterval: "50ms",
	}
	b := newTransportBatcher(tr, cfg, nil, nil, nil, nil, time.Second)
	if b == nil {
		t.Fatal("expected non-nil batcher")
	}

	ctx := t.Context()
	b.start(ctx)
	defer b.stop()

	_ = b.publish(ctx, core.DataPoint{
		Driver: "plc", Tag: "t", Value: 42.0, Timestamp: time.Now(),
	})

	if !testutil.WaitFor(2*time.Second, func() bool { return tr.pubCount.Load() >= 1 }) {
		t.Fatalf("expected >=1 published via interval flush, got %d", tr.pubCount.Load())
	}
}

// TestBatcherRetryThenSucceed verifies that publishWithRetryAndBuffer
// retries on failure and eventually succeeds.
func TestBatcherRetryThenSucceed(t *testing.T) {
	tr := &flakyTransport{}
	tr.failNext.Store(true) // first call fails, retry succeeds

	cfg := core.TransportConfig{
		Name:          "test",
		BatchSize:     1, // immediate flush
		FlushInterval: "10s",
		RetryCount:    2,
	}
	b := newTransportBatcher(tr, cfg, nil, nil, nil, nil, time.Second)

	ctx := t.Context()
	b.start(ctx)
	defer b.stop()

	_ = b.publish(ctx, core.DataPoint{
		Driver: "plc", Tag: "t", Value: 1.0, Timestamp: time.Now(),
	})

	// Should have retried and eventually published.
	if !testutil.WaitFor(5*time.Second, func() bool { return tr.pubCount.Load() == 1 }) {
		t.Fatalf("expected 1 published after retry, got %d (failCount=%d)", tr.pubCount.Load(), tr.failCount.Load())
	}
	if tr.failCount.Load() != 1 {
		t.Errorf("expected 1 failed attempt, got %d", tr.failCount.Load())
	}
}

// TestBatcherRetryExhaustedBuffersToOffline verifies that when all retries
// are exhausted and an offline buffer is configured, the batch is persisted
// to disk for later replay.
func TestBatcherRetryExhaustedBuffersToOffline(t *testing.T) {
	dir := t.TempDir()
	ob, err := NewOfflineBuffer(dir, 100)
	if err != nil {
		t.Fatalf("NewOfflineBuffer: %v", err)
	}
	defer ob.Close()

	tr := &flakyTransport{}
	tr.alwaysFail.Store(true) // all publish calls fail

	cfg := core.TransportConfig{
		Name:          "test",
		BatchSize:     2,
		FlushInterval: "10s",
		RetryCount:    1, // 1 retry = 2 total attempts
	}
	b := newTransportBatcher(tr, cfg, ob, nil, nil, nil, time.Second)

	ctx := t.Context()
	b.start(ctx)
	defer b.stop()

	for i := range 2 {
		_ = b.publish(ctx, core.DataPoint{
			Driver: "plc", Tag: "t", Value: float64(i), Timestamp: time.Now(),
		})
	}

	// RetryCount=1 means 2 attempts with 100ms backoff between them.
	// Total time ≈ 100ms + publish attempts. Allow generous timeout.
	if !testutil.WaitFor(10*time.Second, func() bool { return ob.Len() >= 1 }) {
		t.Fatalf("expected batch in offline buffer, got len=%d (failCount=%d)", ob.Len(), tr.failCount.Load())
	}
	if tr.failCount.Load() < 2 {
		t.Errorf("expected >=2 failed attempts, got %d", tr.failCount.Load())
	}
}

// TestBatcherDrainReplaysOfflineBuffer verifies that drainOnce replays
// buffered batches from the offline buffer and clears them on success.
func TestBatcherDrainReplaysOfflineBuffer(t *testing.T) {
	dir := t.TempDir()
	ob, err := NewOfflineBuffer(dir, 100)
	if err != nil {
		t.Fatalf("NewOfflineBuffer: %v", err)
	}
	defer ob.Close()

	// Pre-populate the offline buffer with a batch.
	points := []core.DataPoint{
		{Driver: "plc", Tag: "t1", Value: 10.0, Timestamp: time.Now()},
		{Driver: "plc", Tag: "t2", Value: 20.0, Timestamp: time.Now()},
	}
	if err := ob.Push(points, "test"); err != nil {
		t.Fatalf("Push: %v", err)
	}
	if ob.Len() != 1 {
		t.Fatalf("expected ob.Len=1, got %d", ob.Len())
	}

	tr := &flakyTransport{name: "test"} // succeeds now; name must match the offline-buffer Push source so drainOnce's ownership filter accepts the batch
	cfg := core.TransportConfig{
		Name:          "test",
		BatchSize:     10,
		FlushInterval: "10s",
	}
	b := newTransportBatcher(tr, cfg, ob, nil, nil, nil, time.Second)

	ctx := t.Context()
	b.start(ctx)
	defer b.stop()

	// Call drainOnce directly (it's normally triggered by the drainLoop ticker).
	b.drainOnce()

	// The offline buffer should be empty after successful drain.
	if ob.Len() != 0 {
		t.Fatalf("expected ob.Len=0 after drain, got %d", ob.Len())
	}

	// The transport should have received the replayed points.
	pub := tr.getPublished()
	if len(pub) != 2 {
		t.Fatalf("expected 2 published points, got %d", len(pub))
	}
	if pub[0].Value != 10.0 || pub[1].Value != 20.0 {
		t.Errorf("unexpected values: %v, %v", pub[0].Value, pub[1].Value)
	}
}

// TestBatcherFlushFinalPublishesRemaining verifies that stop() flushes
// any remaining buffered points via flushFinal.
func TestBatcherFlushFinalPublishesRemaining(t *testing.T) {
	tr := &flakyTransport{}
	cfg := core.TransportConfig{
		Name:          "test",
		BatchSize:     100,   // large; won't fill
		FlushInterval: "10s", // long; won't tick
	}
	b := newTransportBatcher(tr, cfg, nil, nil, nil, nil, time.Second)

	ctx := t.Context()
	b.start(ctx)

	// Publish a point that stays in the buffer (no flush triggered).
	_ = b.publish(ctx, core.DataPoint{
		Driver: "plc", Tag: "t", Value: 99.0, Timestamp: time.Now(),
	})

	// stop() should flush the remaining buffer.
	b.stop()

	// The point should have been published.
	pub := tr.getPublished()
	if len(pub) != 1 {
		t.Fatalf("expected 1 point published on stop, got %d", len(pub))
	}
	if pub[0].Value != 99.0 {
		t.Errorf("expected value 99.0, got %v", pub[0].Value)
	}
}

func (b *transportBatcher) OfflineBufferPending() int {
	if b.offlineBuffer == nil {
		return 0
	}
	return b.offlineBuffer.Len()
}

func (b *transportBatcher) OfflineBufferDrained() uint64 {
	if b.offlineBuffer == nil {
		return 0
	}
	return b.offlineBuffer.DrainCount()
}

func (b *transportBatcher) OfflineBufferPushed() uint64 {
	return b.retry.offlineBufferPushes.Load()
}

// TestBatcherOfflineBufferPendingNil verifies the nil-buffer contract: a
// batcher with no offline buffer reports zero for all offline-buffer stats.
func TestBatcherOfflineBufferPendingNil(t *testing.T) {
	tr := &flakyTransport{}
	cfg := core.TransportConfig{
		Name:          "test",
		BatchSize:     10,
		FlushInterval: "10s",
	}
	b := newTransportBatcher(tr, cfg, nil, nil, nil, nil, time.Second)
	if b == nil {
		t.Fatal("expected non-nil batcher")
	}

	if got := b.OfflineBufferPending(); got != 0 {
		t.Fatalf("OfflineBufferPending = %d, want 0 (nil buffer)", got)
	}
	if got := b.OfflineBufferDrained(); got != 0 {
		t.Fatalf("OfflineBufferDrained = %d, want 0 (nil buffer)", got)
	}
	if got := b.OfflineBufferPushed(); got != 0 {
		t.Fatalf("OfflineBufferPushed = %d, want 0 (nil buffer)", got)
	}
}

// TestBatcherOfflineBufferPendingWithBuffer verifies that
// OfflineBufferPending reflects the buffer's on-disk count and stays in sync
// as batches are pushed and drained.
func TestBatcherOfflineBufferPendingWithBuffer(t *testing.T) {
	dir := t.TempDir()
	ob, err := NewOfflineBuffer(dir, 100)
	if err != nil {
		t.Fatalf("NewOfflineBuffer: %v", err)
	}
	defer ob.Close()

	tr := &flakyTransport{name: "test"}
	cfg := core.TransportConfig{
		Name:          "test",
		BatchSize:     10,
		FlushInterval: "10s",
	}
	b := newTransportBatcher(tr, cfg, ob, nil, nil, nil, time.Second)
	if b == nil {
		t.Fatal("expected non-nil batcher")
	}

	if got := b.OfflineBufferPending(); got != 0 {
		t.Fatalf("OfflineBufferPending = %d, want 0 on empty buffer", got)
	}

	// Pre-populate the buffer outside the batcher.
	points := []core.DataPoint{{Driver: "plc", Tag: "t", Value: 1.0, Timestamp: time.Now()}}
	for i := range 3 {
		if err := ob.Push(points, "test"); err != nil {
			t.Fatalf("Push %d: %v", i, err)
		}
	}
	if got := b.OfflineBufferPending(); got != 3 {
		t.Fatalf("OfflineBufferPending = %d, want 3", got)
	}
	if got := b.OfflineBufferPending(); got != ob.Len() {
		t.Fatalf("OfflineBufferPending (%d) != ob.Len (%d)", got, ob.Len())
	}

	// drainOnce replays the batches; pending should drop to 0 and the
	// drained counter should reflect the replayed batches.
	b.drainOnce()
	if got := b.OfflineBufferPending(); got != 0 {
		t.Fatalf("OfflineBufferPending = %d, want 0 after drain", got)
	}
	if got := b.OfflineBufferDrained(); got != 3 {
		t.Fatalf("OfflineBufferDrained = %d, want 3 after drain", got)
	}
}

// TestBatcherOfflineBufferPushedIncremented verifies that
// offlineBufferPushes is incremented exactly once per batch persisted to the
// offline buffer after retries are exhausted.
func TestBatcherOfflineBufferPushedIncremented(t *testing.T) {
	dir := t.TempDir()
	ob, err := NewOfflineBuffer(dir, 100)
	if err != nil {
		t.Fatalf("NewOfflineBuffer: %v", err)
	}
	defer ob.Close()

	tr := &flakyTransport{}
	tr.alwaysFail.Store(true) // all publish calls fail → batches are buffered

	cfg := core.TransportConfig{
		Name:          "test",
		BatchSize:     1, // immediate flush per point
		FlushInterval: "10s",
		RetryCount:    1,
	}
	b := newTransportBatcher(tr, cfg, ob, nil, nil, nil, time.Second)

	ctx := t.Context()
	b.start(ctx)
	defer b.stop()

	// Publish 2 points; each fills the size-1 batch, fails all retries,
	// and is pushed to the offline buffer.
	for i := range 2 {
		_ = b.publish(ctx, core.DataPoint{
			Driver: "plc", Tag: "t", Value: float64(i), Timestamp: time.Now(),
		})
	}

	if !testutil.WaitFor(10*time.Second, func() bool { return b.OfflineBufferPushed() == 2 }) {
		t.Fatalf("OfflineBufferPushed = %d, want 2", b.OfflineBufferPushed())
	}
	if got := b.OfflineBufferPending(); got != 2 {
		t.Fatalf("OfflineBufferPending = %d, want 2", got)
	}
}

// TestEngineOfflineBufferStats verifies the engine-level aggregation:
//   - pushed is summed across batchers (per-batcher counter).
//   - pending and drained are read once from the shared buffer, NOT
//     multiplied by the number of batchers sharing it.
func TestEngineOfflineBufferStats(t *testing.T) {
	dir := t.TempDir()
	ob, err := NewOfflineBuffer(dir, 100)
	if err != nil {
		t.Fatalf("NewOfflineBuffer: %v", err)
	}
	defer ob.Close()

	// Two batchers share the SAME offline buffer (mirroring production,
	// where e.transportMgr.offlineBuffer is passed to every newTransportBatcher). Each
	// has pushed a distinct number of batches.
	b1 := &transportBatcher{offlineBuffer: ob}
	b1.retry.offlineBufferPushes.Add(3)
	b2 := &transportBatcher{offlineBuffer: ob}
	b2.retry.offlineBufferPushes.Add(5)

	// Put 2 batches on disk so pending is non-zero.
	points := []core.DataPoint{{Driver: "plc", Tag: "t", Value: 1.0, Timestamp: time.Now()}}
	for i := range 2 {
		if err := ob.Push(points, "test"); err != nil {
			t.Fatalf("Push %d: %v", i, err)
		}
	}

	eng := New().(*CoreCEngine)
	eng.transportMgr.offlineBuffer = ob
	eng.transportMgr.batchers = map[string]*transportBatcher{"t1": b1, "t2": b2}

	pending, drained, pushed := eng.OfflineBufferStats()
	if pushed != 8 {
		t.Errorf("pushed = %d, want 8 (3+5 summed across batchers)", pushed)
	}
	if pending != 2 {
		t.Errorf("pending = %d, want 2 (shared buffer Len, not 2*2)", pending)
	}
	if drained != 0 {
		t.Errorf("drained = %d, want 0 before any drain", drained)
	}

	// Drain the shared buffer once; drained must reflect the replayed
	// batches exactly (not doubled by the two batchers).
	drainedN, err := ob.Drain("test", func([]core.DataPoint) error { return nil })
	if err != nil {
		t.Fatalf("Drain: %v", err)
	}
	if drainedN != 2 {
		t.Fatalf("drainedN = %d, want 2", drainedN)
	}

	pending2, drained2, pushed2 := eng.OfflineBufferStats()
	if pushed2 != 8 {
		t.Errorf("pushed = %d, want 8 (unchanged by drain)", pushed2)
	}
	if pending2 != 0 {
		t.Errorf("pending = %d, want 0 after drain", pending2)
	}
	if drained2 != 2 {
		t.Errorf("drained = %d, want 2 (not doubled across batchers)", drained2)
	}
}

// TestEngineOfflineBufferStatsNoBuffer verifies the engine reports zeros
// when no offline buffer and no batchers are configured.
func TestEngineOfflineBufferStatsNoBuffer(t *testing.T) {
	eng := New().(*CoreCEngine)
	pending, drained, pushed := eng.OfflineBufferStats()
	if pending != 0 || drained != 0 || pushed != 0 {
		t.Fatalf("OfflineBufferStats = (%d, %d, %d), want (0, 0, 0) with no buffer", pending, drained, pushed)
	}
}

// slowTransport is a mock Transport whose PublishBatch sleeps for a fixed
// duration to simulate a slow network target. It is used to verify that
// publish() returns without waiting for PublishBatch (the buffer-full
// flush runs asynchronously on flushLoop).
type slowTransport struct {
	name        string
	publishSlow time.Duration
	mu          sync.Mutex
	published   []core.DataPoint
}

func (t *slowTransport) Init(_ context.Context, cfg core.TransportConfig) error {
	t.name = cfg.Name
	return nil
}
func (t *slowTransport) Start(_ context.Context) error { return nil }
func (t *slowTransport) Stop() error                   { return nil }
func (t *slowTransport) Publish(ctx context.Context, point core.DataPoint) error {
	return t.PublishBatch(ctx, []core.DataPoint{point})
}
func (t *slowTransport) PublishBatch(ctx context.Context, points []core.DataPoint) error {
	select {
	case <-time.After(t.publishSlow):
	case <-ctx.Done():
		return ctx.Err()
	}
	t.mu.Lock()
	t.published = append(t.published, points...)
	t.mu.Unlock()
	return nil
}
func (t *slowTransport) OnCommand() <-chan core.WriteCommand { return nil }
func (t *slowTransport) OnData() <-chan core.DataPoint       { return nil }
func (t *slowTransport) Name() string                        { return t.name }
func (t *slowTransport) Type() string                        { return "slow" }
func (t *slowTransport) Status() core.TransportStatus {
	return core.TransportStatus{Name: t.name, Type: "slow", State: core.StateConnected}
}
func (t *slowTransport) getPublished() []core.DataPoint {
	t.mu.Lock()
	defer t.mu.Unlock()
	cp := make([]core.DataPoint, len(t.published))
	copy(cp, t.published)
	return cp
}

func TestBatcherPublishAsyncNonBlocking(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tr := &slowTransport{publishSlow: time.Second}
		b := newTransportBatcher(tr, core.TransportConfig{BatchSize: 1}, nil, nil, nil, nil, 0)
		b.start(t.Context())
		defer b.stop()

		for i := range 2 {
			if err := b.publish(t.Context(), core.DataPoint{Value: i}); err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait()
		if got := len(tr.getPublished()); got != 0 {
			t.Fatalf("publish waited for %d deliveries", got)
		}
		time.Sleep(2 * tr.publishSlow)
		synctest.Wait()
		if got := len(tr.getPublished()); got != 2 {
			t.Fatalf("published points = %d, want 2", got)
		}
	})
}

// TestBatcherOnPublishCallback verifies that the onPublish callback is
// called with the correct point count when a batch is actually published
// (not just enqueued). Publish counting must happen on the async flush
// path, not the synchronous enqueue path.
func TestBatcherOnPublishCallback(t *testing.T) {
	tr := &flakyTransport{}
	cfg := core.TransportConfig{
		Name:      "test",
		BatchSize: 3,
	}
	var publishedCount atomic.Int64
	b := newTransportBatcher(tr, cfg, nil, nil, nil, func(n int) {
		publishedCount.Add(int64(n))
	}, time.Second)
	if b == nil {
		t.Fatal("expected non-nil batcher")
	}

	ctx := t.Context()
	b.start(ctx)
	defer b.stop()

	// Send 3 points — should trigger a flush of a 3-point batch.
	for i := range 3 {
		_ = b.publish(ctx, core.DataPoint{
			Driver: "plc", Tag: "t", Value: float64(i), Timestamp: time.Now(),
		})
	}

	// The callback should have been called with n=3.
	if !testutil.WaitFor(2*time.Second, func() bool { return publishedCount.Load() == 3 }) {
		t.Fatalf("expected onPublish callback count=3, got %d", publishedCount.Load())
	}
}

// TestBatcherOnPublishCallbackDrain verifies that the onPublish callback is
// also called when a batch is replayed from the offline buffer via
// drainOnce, so totalPublish reflects all successful publishes including
// replays.
func TestBatcherOnPublishCallbackDrain(t *testing.T) {
	dir := t.TempDir()
	ob, err := NewOfflineBuffer(dir, 100)
	if err != nil {
		t.Fatalf("NewOfflineBuffer: %v", err)
	}
	defer ob.Close()

	// Pre-populate the offline buffer with a 2-point batch.
	points := []core.DataPoint{
		{Driver: "plc", Tag: "t1", Value: 10.0, Timestamp: time.Now()},
		{Driver: "plc", Tag: "t2", Value: 20.0, Timestamp: time.Now()},
	}
	if err := ob.Push(points, "test"); err != nil {
		t.Fatalf("Push: %v", err)
	}

	tr := &flakyTransport{name: "test"}
	var publishedCount atomic.Int64
	cfg := core.TransportConfig{
		Name:      "test",
		BatchSize: 10,
	}
	b := newTransportBatcher(tr, cfg, ob, nil, nil, func(n int) {
		publishedCount.Add(int64(n))
	}, time.Second)

	ctx := t.Context()
	b.start(ctx)
	defer b.stop()

	// drainOnce replays the buffered batch; the callback should fire with n=2.
	b.drainOnce()
	if publishedCount.Load() != 2 {
		t.Fatalf("expected onPublish callback count=2 after drain, got %d", publishedCount.Load())
	}
}

func TestBatcherPublishWithoutQueueCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newTransportBatcher(&flakyTransport{}, core.TransportConfig{BatchSize: 2}, nil, nil, nil, nil, 0)
		b.retry.route = &deliveryRoute{}
		for _, queue := range []chan []core.DataPoint{nil, make(chan []core.DataPoint)} {
			b.buf.flushBatches = queue
			if err := b.publish(t.Context(), core.DataPoint{Tag: "buffered"}); err != nil {
				t.Fatal(err)
			}
			if err := b.publish(t.Context(), core.DataPoint{Tag: "retryable"}); err == nil {
				t.Errorf("expected enqueue to fail without a receiver (nil queue: %t)", queue == nil)
			}
		}
		if got := b.buf.flushBatchesDropped.Load(); got != 2 {
			t.Fatalf("dropped batches = %d, want 2", got)
		}
		if got := b.retry.route.snapshot().Dropped; got != 2 {
			t.Fatalf("dropped points = %d, want only the two previously buffered points", got)
		}
	})
}

func TestBatcherPublishDropsWhenFlushQueueFull(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newTransportBatcher(&ctxAwaitTransport{}, core.TransportConfig{BatchSize: 1}, nil, nil, nil, nil, time.Second)
		b.start(t.Context())
		defer b.stop()
		capacity := cap(b.buf.flushBatches)
		if capacity == 0 {
			t.Fatal("start must create a buffered flush queue")
		}

		// Hold the consumer in PublishBatch while producers contend for the queue.
		if err := b.publish(t.Context(), core.DataPoint{}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		const overflow = 8
		var producers sync.WaitGroup
		for i := range capacity + overflow {
			producers.Go(func() {
				if err := b.publish(t.Context(), core.DataPoint{Value: i}); err != nil {
					t.Errorf("publish %d failed after eviction: %v", i, err)
				}
			})
		}
		producers.Wait()
		if got := len(b.buf.flushBatches); got != capacity {
			t.Errorf("queued batches = %d, want %d", got, capacity)
		}
		if got := b.buf.flushBatchesDropped.Load(); got != overflow {
			t.Errorf("evicted batches = %d, want %d", got, overflow)
		}
	})
}
