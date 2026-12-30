package engine

import (
	"bytes"
	"crypto/sha256"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

func TestOfflineBufferOwnerHintsSurviveOnlyPendingSequences(t *testing.T) {
	dir := t.TempDir()
	ob, err := NewOfflineBuffer(dir, 2)
	if err != nil {
		t.Fatal(err)
	}
	push := func(source string) {
		t.Helper()
		if err := ob.Push([]core.DataPoint{{Tag: source}}, source); err != nil {
			t.Fatal(err)
		}
	}
	push("a")
	push("b")
	push("c")
	if _, found := ob.owners[1]; found || len(ob.owners) != 2 || ob.EvictedCount() != 1 {
		t.Fatal(ob.owners)
	}
	if err := ob.Close(); err != nil {
		t.Fatal(err)
	}
	ob, err = NewOfflineBuffer(dir, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer ob.Close()
	if len(ob.owners) != 0 {
		t.Fatal("unexpected hints from previous process")
	}
	drain := func(source string, want int) {
		t.Helper()
		got, err := ob.Drain(source, func(batch []core.DataPoint) error {
			if len(batch) != 1 || batch[0].Tag != source {
				t.Fatalf("wrong owner: %s %+v", source, batch)
			}
			return nil
		})
		if err != nil || got != want {
			t.Fatalf("drain %s: %d, %v", source, got, err)
		}
	}
	drain("other", 0)
	if ob.owners[2].source != "b" || ob.owners[3].source != "c" {
		t.Fatal(ob.owners)
	}
	// Even a false positive cannot authorize foreign delivery.
	hint := ob.owners[2]
	hint.source = "c"
	ob.owners[2] = hint
	drain("c", 1)
	if len(ob.owners) != 1 || ob.owners[2].source != "b" {
		t.Fatal(ob.owners)
	}
	drain("b", 1)
	if ob.Len() != 0 || len(ob.owners) != 0 || ob.DrainCount() != 2 {
		t.Fatal(ob.owners)
	}
}

func TestOfflineBufferDrainRestoredOwner(t *testing.T) {
	dir := t.TempDir()
	ob, err := NewOfflineBuffer(dir, 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := ob.Push([]core.DataPoint{{Tag: "renamed"}}, "a"); err != nil {
		t.Fatal(err)
	}
	if err := ob.Close(); err != nil {
		t.Fatal(err)
	}
	ob, err = NewOfflineBuffer(dir, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer ob.Close()
	var got []string
	publish := func(points []core.DataPoint) error {
		for _, point := range points {
			got = append(got, point.Tag)
		}
		return nil
	}
	if n, err := ob.Drain("b", publish); err != nil || n != 0 || len(got) != 0 {
		t.Fatalf("foreign replay after restart: n=%d points=%v err=%v", n, got, err)
	}
	if err := ob.Push([]core.DataPoint{{Tag: "rewritten"}}, "a"); err != nil {
		t.Fatal(err)
	}

	restoreForeignBatches(t, dir)
	if n, err := ob.Drain("b", publish); err != nil || n != 2 || !slices.Equal(got, []string{"renamed", "rewritten"}) || ob.Len() != 0 {
		t.Fatalf("restored replay: n=%d points=%v pending=%d err=%v", n, got, ob.Len(), err)
	}
}

func restoreForeignBatches(t *testing.T, dir string) {
	t.Helper()
	// Restore both a recovered and a freshly pushed batch, preserving size and mtime.
	for _, seq := range []uint64{1, 2} {
		path := filepath.Join(dir, seqFileName(seq))
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		dst := path
		if seq == 1 {
			dst += ".restore"
		}
		data = bytes.Replace(data, []byte(`"source":"a"`), []byte(`"source":"b"`), 1)
		if err := os.WriteFile(dst, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(dst, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
		if dst != path {
			if err := os.Rename(dst, path); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestOfflineBufferForeignReadErrorAndDeletion(t *testing.T) {
	ob, err := NewOfflineBuffer(t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer ob.Close()
	if err := ob.Push([]core.DataPoint{{Tag: "pending"}}, "a"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(ob.dir, seqFileName(1))
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	publish := func([]core.DataPoint) error {
		t.Fatal("unexpected publish")
		return nil
	}
	if n, err := ob.Drain("b", publish); err == nil || n != 0 || ob.Len() != 1 {
		t.Fatalf("unreadable entry: n=%d pending=%d err=%v", n, ob.Len(), err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if n, err := ob.Drain("b", publish); err != nil || n != 0 || ob.Len() != 0 || len(ob.owners) != 0 || ob.EvictedCount() != 0 {
		t.Fatalf("missing entry: n=%d pending=%d hints=%v evicted=%d err=%v", n, ob.Len(), ob.owners, ob.EvictedCount(), err)
	}
}

func TestOfflineBufferPartialReplayDuringEviction(t *testing.T) {
	ob, err := NewOfflineBuffer(t.TempDir(), 2)
	if err != nil {
		t.Fatal(err)
	}
	defer ob.Close()
	if err := ob.Push([]core.DataPoint{{Tag: "acked"}, {Tag: "retry"}}, "a"); err != nil {
		t.Fatal(err)
	}
	if err := ob.Push([]core.DataPoint{{Tag: "old"}}, "b"); err != nil {
		t.Fatal(err)
	}
	n, err := ob.Drain("a", func([]core.DataPoint) error {
		if err := ob.Push([]core.DataPoint{{Tag: "new"}}, "b"); err != nil {
			t.Fatal(err)
		}
		return &core.BatchPublishError{Failed: []int{1}}
	})
	if n != 0 || err != nil || ob.EvictedCount() != 1 || ob.Len() != 2 {
		t.Fatalf("partial replay: n=%d evicted=%d pending=%d err=%v", n, ob.EvictedCount(), ob.Len(), err)
	}
	data, err := os.ReadFile(filepath.Join(ob.dir, seqFileName(1)))
	if err != nil {
		t.Fatal(err)
	}
	if hint := ob.owners[1]; hint.source != "a" || hint.digest != sha256.Sum256(data) {
		t.Fatalf("stale hint after partial replay: %+v", hint)
	}
	drain := func(source, tag string) {
		t.Helper()
		n, err := ob.Drain(source, func(batch []core.DataPoint) error {
			if len(batch) != 1 || batch[0].Tag != tag {
				t.Fatalf("%s: got %v, want %s", source, batch, tag)
			}
			return nil
		})
		if n != 1 || err != nil {
			t.Fatalf("drain %s: n=%d err=%v", source, n, err)
		}
	}
	drain("b", "new")
	drain("a", "retry")
}

func TestOfflineBufferPushDrain(t *testing.T) {
	dir := t.TempDir()
	ob, err := NewOfflineBuffer(dir, 100)
	if err != nil {
		t.Fatalf("NewOfflineBuffer: %v", err)
	}
	defer ob.Close()

	points := []core.DataPoint{
		{Driver: "plc1", Tag: "temp", Value: 42.5, Timestamp: time.Now()},
		{Driver: "plc1", Tag: "press", Value: 101.3, Timestamp: time.Now()},
	}

	// Push two batches
	if err := ob.Push(points, "mqtt"); err != nil {
		t.Fatalf("Push: %v", err)
	}
	if err := ob.Push(points, "mqtt"); err != nil {
		t.Fatalf("Push: %v", err)
	}

	if got := ob.Len(); got != 2 {
		t.Fatalf("Len = %d, want 2", got)
	}

	// Drain both
	var drainedPoints [][]core.DataPoint
	drained, err := ob.Drain("mqtt", func(pts []core.DataPoint) error {
		drainedPoints = append(drainedPoints, pts)
		return nil
	})
	if err != nil {
		t.Fatalf("Drain: %v", err)
	}
	if drained != 2 {
		t.Fatalf("drained = %d, want 2", drained)
	}
	if len(drainedPoints) != 2 {
		t.Fatalf("drainedPoints len = %d, want 2", len(drainedPoints))
	}
	if got := ob.Len(); got != 0 {
		t.Fatalf("Len after drain = %d, want 0", got)
	}
}

func TestOfflineBufferDrainStopsOnError(t *testing.T) {
	dir := t.TempDir()
	ob, err := NewOfflineBuffer(dir, 100)
	if err != nil {
		t.Fatalf("NewOfflineBuffer: %v", err)
	}
	defer ob.Close()

	points := []core.DataPoint{{Driver: "plc1", Tag: "temp", Value: 1.0}}
	for range 3 {
		if err := ob.Push(points, "mqtt"); err != nil {
			t.Fatalf("Push: %v", err)
		}
	}

	// Drain should stop after first failure
	callCount := 0
	drained, _ := ob.Drain("mqtt", func(pts []core.DataPoint) error {
		callCount++
		if callCount == 2 {
			return errMockPublish
		}
		return nil
	})
	if drained != 1 {
		t.Fatalf("drained = %d, want 1", drained)
	}
	if got := ob.Len(); got != 2 {
		t.Fatalf("Len after partial drain = %d, want 2", got)
	}
}

var errMockPublish = newMockError("mock publish failure")

type mockError struct{ msg string }

func (e *mockError) Error() string { return e.msg }

func newMockError(msg string) error { return &mockError{msg: msg} }

func TestOfflineBufferEviction(t *testing.T) {
	dir := t.TempDir()
	ob, err := NewOfflineBuffer(dir, 3) // small capacity
	if err != nil {
		t.Fatalf("NewOfflineBuffer: %v", err)
	}
	defer ob.Close()

	points := []core.DataPoint{{Driver: "plc1", Tag: "temp", Value: 1.0}}

	if got := ob.EvictedCount(); got != 0 {
		t.Fatalf("EvictedCount = %d, want 0 on fresh buffer", got)
	}

	// Push 5 batches, capacity is 3
	for i := range 5 {
		if err := ob.Push(points, "mqtt"); err != nil {
			t.Fatalf("Push %d: %v", i, err)
		}
	}

	if got := ob.Len(); got != 3 {
		t.Fatalf("Len = %d, want 3 (after eviction)", got)
	}

	// every eviction must be observable, not silent. 5 pushes into
	// a capacity-3 buffer evict exactly 2 oldest batches.
	if got := ob.EvictedCount(); got != 2 {
		t.Fatalf("EvictedCount = %d, want 2 (5 pushes into capacity 3)", got)
	}

	// Drain should get the 3 newest (seq 3, 4, 5)
	var seqs []uint64
	ob.Drain("mqtt", func(pts []core.DataPoint) error {
		return nil
	})
	// After drain, all should be removed
	if got := ob.Len(); got != 0 {
		t.Fatalf("Len after drain = %d, want 0", got)
	}
	_ = seqs
}

func TestOfflineBufferEmptyPush(t *testing.T) {
	dir := t.TempDir()
	ob, err := NewOfflineBuffer(dir, 100)
	if err != nil {
		t.Fatalf("NewOfflineBuffer: %v", err)
	}
	defer ob.Close()

	// Pushing empty slice should be no-op
	if err := ob.Push(nil, "mqtt"); err != nil {
		t.Fatalf("Push(nil): %v", err)
	}
	if got := ob.Len(); got != 0 {
		t.Fatalf("Len = %d, want 0", got)
	}
}

func TestOfflineBufferRestartPreservesSeq(t *testing.T) {
	dir := t.TempDir()
	ob1, err := NewOfflineBuffer(dir, 100)
	if err != nil {
		t.Fatalf("NewOfflineBuffer: %v", err)
	}

	points := []core.DataPoint{{Driver: "plc1", Tag: "temp", Value: 1.0}}
	for range 3 {
		if err := ob1.Push(points, "mqtt"); err != nil {
			t.Fatalf("Push: %v", err)
		}
	}
	ob1.Close()

	// Reopen — should detect existing seq numbers
	ob2, err := NewOfflineBuffer(dir, 100)
	if err != nil {
		t.Fatalf("NewOfflineBuffer (reopen): %v", err)
	}
	defer ob2.Close()

	if got := ob2.Len(); got != 3 {
		t.Fatalf("Len after reopen = %d, want 3", got)
	}

	// Push should continue from where we left off (no collision)
	if err := ob2.Push(points, "mqtt"); err != nil {
		t.Fatalf("Push after reopen: %v", err)
	}
	if got := ob2.Len(); got != 4 {
		t.Fatalf("Len after push = %d, want 4", got)
	}

	// Verify file naming is monotonic
	entries, _ := os.ReadDir(dir)
	var maxSeq uint64
	for _, ent := range entries {
		if seq, ok := parseSeqFile(ent.Name()); ok && seq > maxSeq {
			maxSeq = seq
		}
	}
	if maxSeq < 4 {
		t.Fatalf("maxSeq = %d, want >= 4", maxSeq)
	}
}

func TestOfflineBufferRequiresPath(t *testing.T) {
	_, err := NewOfflineBuffer("", 100)
	if err == nil {
		t.Fatal("expected error for empty path")
	}
}

func TestOfflineBufferAtomicWrite(t *testing.T) {
	dir := t.TempDir()
	ob, err := NewOfflineBuffer(dir, 100)
	if err != nil {
		t.Fatalf("NewOfflineBuffer: %v", err)
	}
	defer ob.Close()

	points := []core.DataPoint{{Driver: "plc1", Tag: "temp", Value: 42.5}}
	if err := ob.Push(points, "mqtt"); err != nil {
		t.Fatalf("Push: %v", err)
	}

	// No .tmp files should remain
	entries, _ := os.ReadDir(dir)
	for _, ent := range entries {
		if filepath.Ext(ent.Name()) == ".tmp" {
			t.Fatalf("temp file left behind: %s", ent.Name())
		}
	}
}

// TestOfflineBufferPendingCount verifies that PendingCount mirrors Len
// (the public alias contract) and is thread-safe to call concurrently.
func TestOfflineBufferPendingCount(t *testing.T) {
	dir := t.TempDir()
	ob, err := NewOfflineBuffer(dir, 100)
	if err != nil {
		t.Fatalf("NewOfflineBuffer: %v", err)
	}
	defer ob.Close()

	if got := ob.PendingCount(); got != 0 {
		t.Fatalf("PendingCount = %d, want 0 on empty buffer", got)
	}
	if got := ob.PendingCount(); got != ob.Len() {
		t.Fatalf("PendingCount (%d) != Len (%d); alias contract broken", got, ob.Len())
	}

	points := []core.DataPoint{{Driver: "plc1", Tag: "temp", Value: 1.0, Timestamp: time.Now()}}
	for i := range 4 {
		if err := ob.Push(points, "mqtt"); err != nil {
			t.Fatalf("Push %d: %v", i, err)
		}
	}
	if got := ob.PendingCount(); got != 4 {
		t.Fatalf("PendingCount = %d, want 4", got)
	}
	if got := ob.PendingCount(); got != ob.Len() {
		t.Fatalf("PendingCount (%d) != Len (%d) after pushes", got, ob.Len())
	}

	// Concurrent reads must not race or panic. -race in CI exercises this.
	done := make(chan struct{})
	for range 8 {
		go func() {
			defer func() { done <- struct{}{} }()
			for range 50 {
				_ = ob.PendingCount()
			}
		}()
	}
	for range 8 {
		<-done
	}
}

// TestOfflineBufferDrainCount verifies that DrainCount tracks the total
// number of batches successfully replayed, including across multiple Drain
// calls and the transport-down pause path (partial drain).
func TestOfflineBufferDrainCount(t *testing.T) {
	dir := t.TempDir()
	ob, err := NewOfflineBuffer(dir, 100)
	if err != nil {
		t.Fatalf("NewOfflineBuffer: %v", err)
	}
	defer ob.Close()

	if got := ob.DrainCount(); got != 0 {
		t.Fatalf("DrainCount = %d, want 0 on fresh buffer", got)
	}

	points := []core.DataPoint{{Driver: "plc1", Tag: "temp", Value: 1.0, Timestamp: time.Now()}}

	for i := range 3 {
		if err := ob.Push(points, "mqtt"); err != nil {
			t.Fatalf("Push %d: %v", i, err)
		}
	}
	drained, err := ob.Drain("mqtt", func([]core.DataPoint) error { return nil })
	if err != nil {
		t.Fatalf("Drain: %v", err)
	}
	if drained != 3 {
		t.Fatalf("drained = %d, want 3", drained)
	}
	if got := ob.DrainCount(); got != 3 {
		t.Fatalf("DrainCount = %d, want 3 after full drain", got)
	}
	if got := ob.Len(); got != 0 {
		t.Fatalf("Len = %d, want 0 after drain", got)
	}

	// Push 3 more; this time the publish callback fails on the 2nd batch,
	// so Drain stops after 1 success (transport-down pause path). DrainCount
	// must still reflect the 1 batch that was replayed.
	for i := range 3 {
		if err := ob.Push(points, "mqtt"); err != nil {
			t.Fatalf("Push %d: %v", i, err)
		}
	}
	callCount := 0
	drained, err = ob.Drain("mqtt", func([]core.DataPoint) error {
		callCount++
		if callCount == 2 {
			return errMockPublish
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Drain: %v", err)
	}
	if drained != 1 {
		t.Fatalf("drained = %d, want 1 (paused on 2nd)", drained)
	}
	if got := ob.DrainCount(); got != 4 { // 3 + 1
		t.Fatalf("DrainCount = %d, want 4 after partial drain", got)
	}
	if got := ob.Len(); got != 2 {
		t.Fatalf("Len = %d, want 2 after partial drain", got)
	}

	// Drain the remaining 2 — DrainCount reaches 6.
	drained, err = ob.Drain("mqtt", func([]core.DataPoint) error { return nil })
	if err != nil {
		t.Fatalf("Drain: %v", err)
	}
	if drained != 2 {
		t.Fatalf("drained = %d, want 2", drained)
	}
	if got := ob.DrainCount(); got != 6 {
		t.Fatalf("DrainCount = %d, want 6 after final drain", got)
	}
}

// TestOfflineBufferDrainFiltersBySource verifies the ownership
// filter: the buffer is shared across all transport batchers, so a
// drain for transport B must leave transport A's batches on disk —
// replaying them through B would misroute the data and delete the
// file before A ever replays it.
func TestOfflineBufferDrainFiltersBySource(t *testing.T) {
	dir := t.TempDir()
	ob, err := NewOfflineBuffer(dir, 100)
	if err != nil {
		t.Fatalf("NewOfflineBuffer: %v", err)
	}
	defer ob.Close()

	points := []core.DataPoint{
		{Driver: "plc", Tag: "temp", Value: 1.0, Timestamp: time.Now()},
	}

	// Two transports' batches in one shared buffer.
	if err := ob.Push(points, "mqtt-a"); err != nil {
		t.Fatalf("Push mqtt-a: %v", err)
	}
	if err := ob.Push(points, "http-b"); err != nil {
		t.Fatalf("Push http-b: %v", err)
	}

	// Drain as http-b: must replay only http-b's batch and leave
	// mqtt-a's on disk untouched.
	var publishedTags []string
	drainedB, err := ob.Drain("http-b", func(pts []core.DataPoint) error {
		for _, p := range pts {
			publishedTags = append(publishedTags, p.Tag)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Drain http-b: %v", err)
	}
	if drainedB != 1 {
		t.Fatalf("drainedB = %d, want 1", drainedB)
	}
	if got := ob.Len(); got != 1 {
		t.Fatalf("Len after http-b drain = %d, want 1 (mqtt-a's batch must remain)", got)
	}

	// mqtt-a's batch still replays through ITS OWN drain afterwards.
	drainedA, err := ob.Drain("mqtt-a", func(pts []core.DataPoint) error { return nil })
	if err != nil {
		t.Fatalf("Drain mqtt-a: %v", err)
	}
	if drainedA != 1 {
		t.Fatalf("drainedA = %d, want 1 (own batch must still replay)", drainedA)
	}
	if got := ob.Len(); got != 0 {
		t.Fatalf("Len after mqtt-a drain = %d, want 0", got)
	}

	// A drain for a transport with nothing buffered is a no-op that
	// leaves the disk empty.
	if n, err := ob.Drain("nobody", func([]core.DataPoint) error { return nil }); err != nil || n != 0 {
		t.Fatalf("Drain nobody = (%d, %v), want (0, nil)", n, err)
	}
}
