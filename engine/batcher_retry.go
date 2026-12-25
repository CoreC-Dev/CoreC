package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

// publishWithRetryAndBuffer retries only the unconfirmed subset, then
// tries the fallback once. It returns false if any points remain unsent.
func (r *batcherRetryPolicy) publishWithRetryAndBuffer(ctx context.Context, batch []core.DataPoint) bool {
	b := r.b
	maxAttempts := max(r.retryCount, 0) + 1
	var lastErr error
	pending := batch

	for attempt := range maxAttempts {
		if err := ctx.Err(); err != nil {
			lastErr = err
			break
		}
		// Observe data age for each point at the moment of every publish
		// attempt, including batching, queuing, and retry backoff.
		if b.dataAge != nil {
			now := time.Now()
			for i := range pending {
				b.dataAge.Observe(now.Sub(pending[i].Timestamp))
			}
		}

		start := time.Now()
		timeoutCtx, cancel := context.WithTimeout(ctx, defaultPublishTimeout)
		lastErr = b.transport.PublishBatch(timeoutCtx, pending)
		cancel()
		if b.publishLatency != nil {
			b.publishLatency.Observe(time.Since(start))
		}

		pending = failedPoints(pending, lastErr)
		if len(pending) == 0 {
			break
		}

		if attempt < maxAttempts-1 {
			delay := retryDelay(attempt)
			slog.Warn("batch publish retry (only the failed subset is resent when the transport reports per-point failures)",
				"transport", b.transport.Name(),
				"attempt", attempt+1,
				"max", maxAttempts,
				"delay", delay,
				"batch_size", len(pending),
				"error", lastErr,
			)
			select {
			case <-ctx.Done():
				// Context cancelled (e.g. shutdown). Stop retrying and fall
				// through to the buffering logic so the batch is persisted
				// to disk instead of being dropped.
				lastErr = fmt.Errorf("context cancelled: %w", ctx.Err())
				goto exhausted
			case <-time.After(delay):
			}
		}
	}

exhausted:
	return r.finish(ctx, len(batch), pending, lastErr)
}

// Preserve source order even if concurrent publishers report failures out
// of order. A malformed failure set cannot establish any confirmations.
func failedPoints(points []core.DataPoint, err error) []core.DataPoint {
	if err == nil {
		return nil
	}
	var batchErr *core.BatchPublishError
	if !errors.As(err, &batchErr) || len(batchErr.Failed) == 0 {
		return points
	}
	failed := make([]bool, len(points))
	for _, i := range batchErr.Failed {
		if i < 0 || i >= len(points) || failed[i] {
			return points
		}
		failed[i] = true
	}
	next := make([]core.DataPoint, 0, len(batchErr.Failed))
	for i, keep := range failed {
		if keep {
			next = append(next, points[i])
		}
	}
	return next
}

// retryDelay returns the exponential backoff for a zero-based attempt,
// capped at defaultRetryMaxDelay.
func retryDelay(attempt int) time.Duration {
	delay := min(defaultRetryBaseDelay*time.Duration(1<<attempt), defaultRetryMaxDelay)
	return delay
}

// The publish callback counts confirmations across both legs exactly once.
func (r *batcherRetryPolicy) finish(ctx context.Context, total int, pending []core.DataPoint, lastErr error) bool {
	b := r.b
	pending = r.route.finish(ctx, total-len(pending), pending)
	if delivered := total - len(pending); b.onPublish != nil && delivered > 0 {
		b.onPublish(delivered)
	}
	if len(pending) == 0 {
		return true
	}
	if b.offlineBuffer != nil {
		if bufErr := b.offlineBuffer.Push(pending, b.transport.Name()); bufErr != nil {
			slog.Error("batch publish failed and offline buffer push failed",
				"transport", b.transport.Name(),
				"batch_size", len(pending),
				"publish_error", lastErr,
				"buffer_error", bufErr,
			)
		} else {
			// Count the persisted batch for observability (Prometheus
			// counter corec_offline_buffer_pushed_total). Only successful
			// pushes are counted — a failed Push left nothing on disk.
			r.offlineBufferPushes.Add(1)
			r.route.record(core.DeliveryBuffered, len(pending))
			slog.Warn("batch publish failed, buffered to offline storage",
				"transport", b.transport.Name(),
				"batch_size", len(pending),
				"error", lastErr,
			)
			return false
		}
	} else {
		slog.Error("batch publish failed after retries",
			"transport", b.transport.Name(),
			"batch_size", len(pending),
			"error", lastErr,
		)
	}
	r.route.record(core.DeliveryDropped, len(pending))
	return false
}

// OfflineBufferPending returns the number of batches currently held in this
// batcher's offline buffer awaiting replay. It returns 0 when no offline
// buffer is configured. The value is a point-in-time gauge suitable for
// Prometheus exposure (corec_offline_buffer_pending). It delegates to the
// shared OfflineBuffer, which takes its own lock, so it is safe for
// concurrent use.
func (b *transportBatcher) OfflineBufferPending() int {
	if b.offlineBuffer == nil {
		return 0
	}
	return b.offlineBuffer.Len()
}

// OfflineBufferDrained returns the total number of batches this batcher's
// offline buffer has successfully replayed since startup. It returns 0 when
// no offline buffer is configured. The value is a monotonically increasing
// counter suitable for Prometheus exposure (corec_offline_buffer_drained_total).
func (b *transportBatcher) OfflineBufferDrained() uint64 {
	if b.offlineBuffer == nil {
		return 0
	}
	return b.offlineBuffer.DrainCount()
}

// OfflineBufferPushed returns the total number of batches this batcher has
// persisted to the offline buffer after retries were exhausted. It is a
// per-batcher counter; the engine sums these across batchers via
// OfflineBufferStats for Prometheus exposure (corec_offline_buffer_pushed_total).
func (b *transportBatcher) OfflineBufferPushed() uint64 {
	return b.retry.offlineBufferPushes.Load()
}
