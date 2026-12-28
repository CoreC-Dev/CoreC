package engine

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

// OfflineBuffer stores failed publish batches to disk so they can be
// replayed after the transport recovers. Each batch is written as a
// numbered JSON file inside the configured directory, making the
// storage crash-safe (each file is atomically renamed into place)
// and easy to inspect or purge manually.
//
// The buffer is bounded by maxEntries; when full, the oldest entries
// are evicted to make room for newer ones.
type OfflineBuffer struct {
	dir        string
	maxEntries int

	mu sync.Mutex
	// drainMu serializes Drain calls, preventing concurrent drains from
	// double-publishing the same entry. The buffer instance is shared by
	// all transport batchers (transport_manager.go), so several
	// background drain loops can run concurrently.
	drainMu sync.Mutex
	// nextSeq is the next sequence number to assign. It is persisted
	// by scanning the directory on startup so that sequence numbers
	// remain monotonic across restarts.
	nextSeq uint64
	// seqs is the in-memory, sorted index of buffered sequence numbers.
	// Push/evict/drain maintain it so the hot path never scans the
	// directory.
	seqs []uint64
	// Only identical file contents can skip a foreign batch. A publish
	// always requires decoding the source from disk.
	owners map[uint64]offlineOwnerHint
	// No eviction may remove the batch currently being published. Only
	// one drain callback can run at a time, and no lock spans network I/O.
	replaying *uint64
	onEvict   func(source string, points int)

	metrics offlineBufferMetrics
}

type offlineOwnerHint struct {
	source string
	digest [sha256.Size]byte
}

type offlineBufferMetrics struct {
	drainCount atomic.Uint64
	evictCount atomic.Uint64

	// Stats holds the engine lock. It must not take the buffer's I/O lock:
	// eviction calls back into the engine while holding that lock.
	writeMu     sync.Mutex
	writeErrors uint64
	writeFailed bool
}

func (m *offlineBufferMetrics) recordWrite(err error) {
	m.writeMu.Lock()
	defer m.writeMu.Unlock()
	m.writeFailed = err != nil
	if m.writeFailed {
		m.writeErrors++
	}
}

// offlineEntry is the on-disk JSON representation of a buffered batch.
type offlineEntry struct {
	Seq    uint64           `json:"seq"`
	Time   time.Time        `json:"time"`
	Points []core.DataPoint `json:"points"`
	Source string           `json:"source"` // transport name
}

// NewOfflineBuffer creates an OfflineBuffer rooted at dir.
// If dir does not exist it is created. maxEntries <= 0 defaults to
// core.DefaultOfflineBufferMaxEntries.
func NewOfflineBuffer(dir string, maxEntries int) (*OfflineBuffer, error) {
	if dir == "" {
		return nil, fmt.Errorf("offline buffer: path is required")
	}
	if maxEntries <= 0 {
		maxEntries = core.DefaultOfflineBufferMaxEntries
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("offline buffer: cannot create dir %q: %w", dir, err)
	}

	seqs, err := scanSeqs(dir)
	if err != nil {
		return nil, fmt.Errorf("offline buffer: cannot scan dir %q: %w", dir, err)
	}
	if err := probeBufferDir(dir); err != nil {
		return nil, fmt.Errorf("offline buffer: cannot persist files in %q: %w", dir, err)
	}
	ob := &OfflineBuffer{
		dir:        dir,
		maxEntries: maxEntries,
		seqs:       seqs,
		owners:     make(map[uint64]offlineOwnerHint),
	}
	if n := len(ob.seqs); n > 0 {
		ob.nextSeq = ob.seqs[n-1] + 1
	} else {
		ob.nextSeq = 1
	}
	return ob, nil
}

// Probe the write path without consuming a sequence or touching pending batches.
func probeBufferDir(dir string) error {
	f, err := os.CreateTemp(dir, ".corec-buffer-*")
	if err != nil {
		return err
	}
	path := f.Name()
	if _, err = f.Write([]byte{0}); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err == nil {
		if err = os.Rename(path, path+".ok"); err == nil {
			path += ".ok"
		}
	}
	return errors.Join(err, os.Remove(path))
}

// scanSeqs reads the directory once at startup and returns the sorted
// sequence numbers already on disk, seeding both the in-memory index and
// nextSeq.
func scanSeqs(dir string) ([]uint64, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	seqs := make([]uint64, 0, len(entries))
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		if seq, ok := parseSeqFile(ent.Name()); ok {
			seqs = append(seqs, seq)
		}
	}
	slices.Sort(seqs)
	return seqs, nil
}

// dropSeqLocked removes one sequence from the in-memory index. Caller
// holds ob.mu.
func (ob *OfflineBuffer) dropSeqLocked(seq uint64) {
	if i, found := slices.BinarySearch(ob.seqs, seq); found {
		ob.seqs = slices.Delete(ob.seqs, i, i+1)
		delete(ob.owners, seq)
	}
}

func parseSeqFile(name string) (uint64, bool) {
	base := strings.TrimSuffix(name, ".json")
	seq, err := strconv.ParseUint(base, 10, 64)
	if err != nil {
		return 0, false
	}
	return seq, true
}

func seqFileName(seq uint64) string {
	return fmt.Sprintf("%010d.json", seq)
}

// Push writes a failed batch to disk. If the buffer is full, the
// oldest entries are evicted first.
func (ob *OfflineBuffer) Push(points []core.DataPoint, source string) error {
	if len(points) == 0 {
		return nil
	}

	ob.mu.Lock()
	defer ob.mu.Unlock()

	seq := ob.nextSeq
	ob.nextSeq++

	entry := offlineEntry{
		Seq:    seq,
		Time:   time.Now(),
		Points: points,
		Source: source,
	}

	if err := ob.writeEntry(entry, true); err != nil {
		return err
	}
	ob.seqs = append(ob.seqs, seq)
	return nil
}

// Caller holds ob.mu. A partial replay replaces the same sequence, never
// appending a second copy of the undelivered points.
func (ob *OfflineBuffer) writeEntry(entry offlineEntry, inserting bool) (err error) {
	defer func() { ob.metrics.recordWrite(err) }()
	data, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("offline buffer: marshal: %w", err)
	}

	// Atomic+durable write: write to temp file, fsync, then rename.
	fullPath := filepath.Join(ob.dir, seqFileName(entry.Seq))
	tmpPath := fullPath + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("offline buffer: create: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmpPath)
		return fmt.Errorf("offline buffer: write: %w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmpPath)
		return fmt.Errorf("offline buffer: fsync: %w", err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("offline buffer: close: %w", err)
	}
	if inserting {
		if err := ob.evictIfNeeded(); err != nil {
			_ = os.Remove(tmpPath)
			return err
		}
	}
	if err := os.Rename(tmpPath, fullPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("offline buffer: rename: %w", err)
	}
	ob.owners[entry.Seq] = offlineOwnerHint{source: entry.Source, digest: sha256.Sum256(data)}

	// Fsync the directory to persist the rename metadata (directory entry
	// update), so recovery sees the renamed file rather than the .tmp name.
	dir, err := os.Open(ob.dir)
	if err != nil {
		slog.Warn("offline buffer: cannot open dir for fsync", "dir", ob.dir, "error", err)
		return nil
	}
	if err := dir.Sync(); err != nil {
		slog.Warn("offline buffer: directory fsync failed", "dir", ob.dir, "error", err)
	}
	dir.Close()

	return nil
}

// evictIfNeeded removes the oldest entries until the count is below
// maxEntries. Caller must hold ob.mu and ob.seqs is sorted ascending.
func (ob *OfflineBuffer) evictIfNeeded() error {
	for len(ob.seqs) >= ob.maxEntries {
		idx := 0
		if ob.replaying != nil && ob.seqs[0] == *ob.replaying {
			idx++
			if idx == len(ob.seqs) {
				return fmt.Errorf("offline buffer: full during replay")
			}
		}
		path := filepath.Join(ob.dir, seqFileName(ob.seqs[idx]))
		var evicted offlineEntry
		if ob.onEvict != nil {
			if data, err := os.ReadFile(path); err == nil {
				_ = json.Unmarshal(data, &evicted)
			}
		}
		err := os.Remove(path)
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("offline buffer: evict: %w", err)
		}
		delete(ob.owners, ob.seqs[idx])
		ob.seqs = slices.Delete(ob.seqs, idx, idx+1)
		if err != nil {
			// Already gone: drop the stale index entry, but do not count a
			// phantom eviction.
			continue
		}
		// The eviction dropped real data: count it and log.
		ob.metrics.evictCount.Add(1)
		if ob.onEvict != nil && len(evicted.Points) > 0 {
			ob.onEvict(evicted.Source, len(evicted.Points))
		}
		slog.Warn("offline buffer full: evicted oldest batch",
			"file", path,
			"max_entries", ob.maxEntries,
			"evicted_total", ob.metrics.evictCount.Load(),
		)
	}
	return nil
}

// Drain attempts to replay all buffered batches. For each batch, it
// calls tryPublish; if that returns nil the batch is deleted from
// disk, otherwise draining stops (the transport is likely still down).
//
// Only batches whose recorded Source equals the source argument are
// replayed; batches buffered by other transports are left on disk for
// their own drain loops. Each batch is republished only through the
// transport that originally accepted it.
//
// Concurrent Drain calls are serialized by drainMu so two transports
// cannot read the same entry before either removes it.
// Returns the number of batches successfully drained.
func (ob *OfflineBuffer) Drain(source string, tryPublish func([]core.DataPoint) error) (int, error) {
	ob.drainMu.Lock()
	defer ob.drainMu.Unlock()

	ob.mu.Lock()
	seqs := slices.Clone(ob.seqs)
	ob.mu.Unlock()

	drained, foreignSkipped := 0, 0
	// Tally successfully replayed batches into drainCount for metrics
	// exposure. The closure captures `drained` by reference, so it
	// observes the final value regardless of which return path is
	// taken (full drain, transport-down pause, or read error mid-loop).
	defer func() {
		if drained > 0 {
			ob.metrics.drainCount.Add(uint64(drained))
		}
		if foreignSkipped > 0 {
			slog.Debug("offline buffer: left batches owned by other transports on disk",
				"drain_source", source, "skipped", foreignSkipped)
		}
	}()

	for _, seq := range seqs {
		path := filepath.Join(ob.dir, seqFileName(seq))
		data, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				ob.mu.Lock()
				ob.dropSeqLocked(seq)
				ob.mu.Unlock()
				continue
			}
			return drained, fmt.Errorf("offline buffer: read entry: %w", err)
		}

		digest := sha256.Sum256(data)
		ob.mu.Lock()
		hint, known := ob.owners[seq]
		ob.mu.Unlock()
		if known && hint.source != source && hint.digest == digest {
			foreignSkipped++
			continue
		}

		var entry offlineEntry
		err = json.Unmarshal(data, &entry)
		ob.mu.Lock()
		if _, ok := slices.BinarySearch(ob.seqs, seq); !ok {
			ob.mu.Unlock()
			continue // Evicted while reading or decoding.
		}
		if err != nil {
			if remErr := os.Remove(path); remErr == nil || os.IsNotExist(remErr) {
				ob.dropSeqLocked(seq)
			}
			ob.mu.Unlock()
			slog.Warn("offline buffer: corrupt entry, removing", "file", path, "error", err)
			continue
		}
		ob.owners[seq] = offlineOwnerHint{source: entry.Source, digest: digest}
		if entry.Source != source {
			ob.mu.Unlock()
			foreignSkipped++
			continue
		}
		ob.replaying = &seq
		ob.mu.Unlock()
		err = tryPublish(entry.Points)
		ob.mu.Lock()
		ob.replaying = nil
		if err != nil {
			var saveErr error
			if remaining := failedPoints(entry.Points, err); len(remaining) < len(entry.Points) {
				entry.Seq, entry.Points = seq, remaining
				saveErr = ob.writeEntry(entry, false)
			}
			ob.mu.Unlock()
			slog.Debug("offline buffer: draining paused, transport unavailable", "error", err)
			return drained, saveErr
		}
		if err := os.Remove(path); err != nil {
			if !os.IsNotExist(err) {
				// The batch stays on disk and will be replayed again on the
				// next drain round — a duplicate delivery under the
				// documented at-least-once semantics (see
				// docs/architecture/dataflow.md). The error is logged rather
				// than ignored so the repeat delivery is visible.
				slog.Warn("offline buffer: failed to remove replayed batch, it will be re-published on the next drain (duplicate delivery)",
					"file", path, "error", err)
			} else {
				ob.dropSeqLocked(seq)
			}
		} else {
			ob.dropSeqLocked(seq)
		}
		ob.mu.Unlock()
		drained++
	}

	return drained, nil
}

// Len returns the number of buffered batches currently on disk, from the
// in-memory index (no directory scan).
func (ob *OfflineBuffer) Len() int {
	ob.mu.Lock()
	defer ob.mu.Unlock()
	return len(ob.seqs)
}

// PendingCount returns the number of buffered batches currently awaiting
// replay. It is a thread-safe alias for Len, exposed under a name that
// describes its role for observability metrics (a Prometheus gauge of
// "pending offline batches"). It is safe for concurrent use.
func (ob *OfflineBuffer) PendingCount() int {
	return ob.Len()
}

// PendingBytes returns the total on-disk size, in bytes, of the buffered
// batch files awaiting replay, complementary to the batch-count gauge.
// Each call scans the directory and sums .json file sizes. It is safe for
// concurrent use.
func (ob *OfflineBuffer) PendingBytes() int64 {
	ob.mu.Lock()
	defer ob.mu.Unlock()
	entries, err := os.ReadDir(ob.dir)
	if err != nil {
		return 0
	}
	var total int64
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		info, err := ent.Info()
		if err != nil {
			continue // vanished mid-scan; the next scrape reflects reality
		}
		total += info.Size()
	}
	return total
}

// DrainCount returns the total number of batches successfully replayed by
// Drain since the buffer was created. It is a monotonically increasing
// counter, read atomically and lock-free, suitable for exposure as a
// Prometheus counter (e.g. corec_offline_buffer_drained_total).
func (ob *OfflineBuffer) DrainCount() uint64 {
	return ob.metrics.drainCount.Load()
}

// EvictedCount returns the total number of batches evicted from the
// buffer because it was full (oldest dropped to make room for newer
// ones). It is a monotonically increasing counter, read atomically and
// lock-free, suitable for observability exposure (e.g. a
// corec_offline_buffer_evicted_total Prometheus counter).
func (ob *OfflineBuffer) EvictedCount() uint64 {
	return ob.metrics.evictCount.Load()
}

// Close is a no-op for the file-based buffer; files remain on disk
// for replay after restart.
func (ob *OfflineBuffer) Close() error {
	return nil
}
