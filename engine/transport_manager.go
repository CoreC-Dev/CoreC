package engine

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

// transportManager groups the northbound transport concern: the live
// transport map, primary delivery routes, the
// per-transport batchers, the per-transport listener cancellers, and the
// shared offline buffer. CoreCEngine keeps thin forwarders to this
// role so the
// core.TransportManager method set is unchanged.
type transportManager struct {
	transports map[string]core.Transport
	routes     map[string]*deliveryRoute
	batchers   map[string]*transportBatcher

	// transportCancels holds the per-transport context cancel func for each
	// transport's startCommandListener/startDataListener goroutines. Each
	// listener selects on a child context derived from the engine context,
	// so RemoveTransport cancels only that transport's listeners (MQTT
	// Stop does not close its command/data channels).
	transportCancels map[string]context.CancelFunc

	// The startup policy and buffer pointer are guarded by eng.mu. A nil
	// buffer is unavailable when requested, disabled otherwise.
	offlineBuffer   *OfflineBuffer
	bufferRequested bool
	bufferRequired  bool

	// eng is the owning engine: AddTransport/RemoveTransport reach the
	// shared lock, lifecycle context, stats histograms, and shutdown
	// timeout through it.
	eng *CoreCEngine
}

func (m *transportManager) initOfflineBuffer(cfg core.BufferConfig) error {
	if !cfg.Enabled {
		if cfg.Required {
			return fmt.Errorf("buffer.required requires buffer.enabled to be true")
		}
		return nil
	}

	ob, err := NewOfflineBuffer(cfg.Path, cfg.MaxSize)
	if err != nil {
		if cfg.Required {
			return fmt.Errorf("required offline buffer failed to initialize: %w", err)
		}
		slog.Error("offline buffer unavailable, continuing without it", "error", err)
		return nil
	}
	ob.onEvict = m.recordEviction
	m.eng.mu.Lock()
	m.offlineBuffer = ob
	m.eng.mu.Unlock()
	slog.Info("offline buffer enabled", "path", cfg.Path, "max-size", ob.maxEntries, "pending", ob.Len())
	return nil
}

func (m *transportManager) AddTransport(config core.TransportConfig) error {
	// The engine owns retries. A transport call must be a single attempt,
	// including when the transport is used as another route's fallback.
	attemptConfig := config
	attemptConfig.RetryCount = 0
	transport, err := core.CreateTransport(attemptConfig)
	if err != nil {
		return fmt.Errorf("failed to create transport %s: %w", config.Name, err)
	}

	if err := transport.Init(m.eng.runtime.ctx, attemptConfig); err != nil {
		return fmt.Errorf("failed to init transport %s: %w", config.Name, err)
	}

	if err := transport.Start(m.eng.runtime.ctx); err != nil {
		return fmt.Errorf("failed to start transport %s: %w", config.Name, err)
	}

	m.eng.mu.Lock()
	// If a transport with the same name already exists, remove it and its
	// batcher from the map now so concurrent callers don't see a stopping
	// transport. The actual Stop() happens after Unlock to avoid blocking.
	var oldTransport core.Transport
	var oldBatcher *transportBatcher
	var oldCancel context.CancelFunc
	if t, exists := m.transports[config.Name]; exists {
		oldTransport = t
		delete(m.transports, config.Name)
		delete(m.routes, config.Name)
		if b, hasBatcher := m.batchers[config.Name]; hasBatcher {
			oldBatcher = b
			delete(m.batchers, config.Name)
		}
		if c, hasCancel := m.transportCancels[config.Name]; hasCancel {
			oldCancel = c
			delete(m.transportCancels, config.Name)
		}
	}
	m.eng.mu.Unlock()

	// Cancel the old transport's listener goroutines before stopping it so
	// they don't block forever on the (unclosed) MQTT channels.
	if oldCancel != nil {
		oldCancel()
	}
	// Stop the old transport and batcher outside the lock; the batcher
	// stop is bounded by the engine's shutdown timeout.
	if oldBatcher != nil {
		m.stopBatcherWithTimeout(oldBatcher, config.Name, "transport replacement")
	}
	if oldTransport != nil {
		if err := oldTransport.Stop(); err != nil {
			slog.Error("failed to stop old transport on replacement", "name", config.Name, "error", err)
		}
	}

	m.eng.mu.Lock()
	m.transports[config.Name] = transport
	m.routes[config.Name] = m.newRoute(config)

	// Create batcher if batch/flush/retry config is set, or if offline
	// buffering is enabled (so failed publishes are persisted).
	// The engine's publishLatency and dataAge histograms and the
	// onBatchPublish callback are injected so the async flush path
	// observes real publish latency/data age and counts real publishes.
	// The engine's shutdownTimeout is threaded through as the batcher's
	// flushFinal budget.
	if b := newTransportBatcher(transport, config, m.offlineBuffer,
		m.eng.stats.labeled.publishObserver(transport.Name()),
		m.eng.stats.labeled.ageObserver(transport.Name()),
		m.eng.stats.onBatchPublish, m.eng.runtime.shutdownTimeout); b != nil {
		b.retry.route = m.routes[config.Name]
		b.start(m.eng.runtime.ctx)
		m.batchers[config.Name] = b
		slog.Info("transport batching enabled",
			"name", config.Name,
			"batch-size", config.BatchSize,
			"flush-interval", config.FlushInterval,
			"retry-count", config.RetryCount,
		)
	}

	m.eng.mu.Unlock()

	// Start command and data listeners for this transport if the engine
	// is already running: transports added after Start() also receive
	// write commands and ingest data.
	if m.eng.runtime.ctx != nil && m.eng.runtime.ctx.Err() == nil {
		tCtx, tCancel := context.WithCancel(m.eng.runtime.ctx)
		m.eng.mu.Lock()
		m.transportCancels[config.Name] = tCancel
		m.eng.mu.Unlock()
		m.eng.writes.startCommandListener(transport, tCtx)
		m.startDataListener(transport, tCtx)
	}

	slog.Info("transport added", "name", config.Name, "type", config.Type)
	return nil
}

func (m *transportManager) RemoveTransport(name string) error {
	m.eng.mu.Lock()
	transport, ok := m.transports[name]
	if !ok {
		m.eng.mu.Unlock()
		return fmt.Errorf("transport not found: %s", name)
	}
	delete(m.transports, name)
	delete(m.routes, name)

	// Also remove and stop the associated batcher so its flushLoop
	// goroutine exits and publishToTargets cannot route data through it.
	var batcher *transportBatcher
	if b, hasBatcher := m.batchers[name]; hasBatcher {
		batcher = b
		delete(m.batchers, name)
	}

	// Cancel this transport's listener goroutines (see transportCancels).
	var tCancel context.CancelFunc
	if c, hasCancel := m.transportCancels[name]; hasCancel {
		tCancel = c
		delete(m.transportCancels, name)
	}
	m.eng.mu.Unlock()

	if tCancel != nil {
		tCancel()
	}

	if batcher != nil {
		m.stopBatcherWithTimeout(batcher, name, "transport removal")
	}
	return transport.Stop()
}

// stopBatcherWithTimeout stops a batcher, waiting at most the engine's
// shutdown timeout. batcher.stop() flushes remaining data and can take
// seconds (retry chains, offline-buffer persistence), but never blocks
// the caller indefinitely. On timeout the stop goroutine is abandoned;
// flushFinal's own budget (shutdownBudget) ensures the in-flight flush
// terminates by publishing the batch or persisting it to the offline
// buffer.
func (m *transportManager) stopBatcherWithTimeout(b *transportBatcher, name, reason string) {
	done := make(chan struct{}, 1)
	go func() {
		b.stop()
		done <- struct{}{}
	}()
	select {
	case <-done:
		slog.Info("batcher stopped", "name", name)
	case <-time.After(m.eng.runtime.shutdownTimeout):
		slog.Error("timed out stopping batcher",
			"name", name,
			"reason", reason,
			"timeout", m.eng.runtime.shutdownTimeout,
		)
	}
}

func (m *transportManager) GetTransport(name string) (core.Transport, bool) {
	m.eng.mu.RLock()
	defer m.eng.mu.RUnlock()
	t, ok := m.transports[name]
	return t, ok
}

func (m *transportManager) ListTransports() []core.TransportStatus {
	m.eng.mu.RLock()
	defer m.eng.mu.RUnlock()
	result := make([]core.TransportStatus, 0, len(m.transports))
	for name, t := range m.transports {
		result = append(result, m.status(name, t))
	}
	return result
}

// startTransports initializes and adds all configured transports.
func (m *transportManager) startTransports(config *core.Config) error {
	for _, tc := range config.Transports {
		if err := m.AddTransport(tc); err != nil {
			slog.Error("failed to add transport", "name", tc.Name, "error", err)
			return fmt.Errorf("failed to add transport %s: %w", tc.Name, err)
		}
	}
	return nil
}

// startDataListener launches a goroutine that listens for data points from
// a transport's OnData channel and feeds them into the DataBus — the
// chained-core inbound path, so chained transports feed the same
// pipeline as driver-sourced data.
// It is called from AddTransport for every transport (initial and runtime).
func (m *transportManager) startDataListener(t core.Transport, tCtx context.Context) {
	dataCh := t.OnData()
	if dataCh == nil {
		return
	}
	m.eng.runtime.wg.Add(1)
	go func(ch <-chan core.DataPoint, transportName string) {
		defer m.eng.runtime.wg.Done()
		slog.Info("data listener started", "transport", transportName)
		for {
			select {
			case <-tCtx.Done():
				return
			case point, ok := <-ch:
				if !ok {
					return
				}
				m.eng.stats.recordRead(1)
				m.eng.processing.dataBus.Push(point)
			}
		}
	}(dataCh, t.Name())
}

// Caller holds the engine read lock across both snapshots.
func (m *transportManager) status(name string, t core.Transport) core.TransportStatus {
	s := t.Status()
	s.Delivery = m.routes[name].snapshot()
	return s
}

func (m *transportManager) recordEviction(source string, points int) {
	m.eng.mu.RLock()
	route := m.routes[source]
	m.eng.mu.RUnlock()
	route.record(core.DeliveryDropped, points)
}

// ingressDeadLetters aggregates the transport-local dead-letter stores:
// commands dropped at transport ingress (e.g. an MQTT command arriving
// while the command channel was full), which a drop counter alone
// (corec_transport_dropped_commands_total) gives no queryable
// detail about. Transports opt in by implementing
// core.IngressDeadLetterSource; the entry's Transport field records
// which transport dropped it. Returns nil when no transport reports
// ingress drops.
func (m *transportManager) ingressDeadLetters() []core.DeadLetterEntry {
	m.eng.mu.RLock()
	names := make([]string, 0, len(m.transports))
	transportByName := make(map[string]core.Transport, len(m.transports))
	for name, t := range m.transports {
		names = append(names, name)
		transportByName[name] = t
	}
	m.eng.mu.RUnlock()

	sort.Strings(names)
	var out []core.DeadLetterEntry
	for _, name := range names {
		src, ok := transportByName[name].(core.IngressDeadLetterSource)
		if !ok || src == nil {
			continue
		}
		entries := src.CommandDeadLetterEntries()
		for i := range entries {
			entries[i].Transport = name
			out = append(out, entries[i])
		}
	}
	return out
}

func (e *CoreCEngine) AddTransport(config core.TransportConfig) error {
	return e.transportMgr.AddTransport(config)
}

func (e *CoreCEngine) RemoveTransport(name string) error {
	return e.transportMgr.RemoveTransport(name)
}

func (e *CoreCEngine) GetTransport(name string) (core.Transport, bool) {
	return e.transportMgr.GetTransport(name)
}

func (e *CoreCEngine) ListTransports() []core.TransportStatus {
	return e.transportMgr.ListTransports()
}
