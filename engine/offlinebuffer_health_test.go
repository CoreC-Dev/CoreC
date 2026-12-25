package engine

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

func TestOfflineBufferStartupFailureAndRecovery(t *testing.T) {
	for _, required := range []bool{false, true} {
		name := "optional"
		if required {
			name = "required"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			blocker := filepath.Join(root, "ordinary-file")
			if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg := &core.Config{Global: core.GlobalConfig{
				Buffer: core.BufferConfig{Enabled: true, Required: required, Path: filepath.Join(blocker, "buffer")},
				Engine: core.EngineConfig{
					DeadLetterPath: filepath.Join(root, "dead.jsonl"),
					WriteAuditPath: filepath.Join(root, "audit.jsonl"),
				},
			}}
			e := New().(*CoreCEngine)
			defer e.Stop()
			err := e.Start(t.Context(), cfg)
			if required {
				checkRequiredBufferRollback(t, e, err)
			} else if err != nil || e.Status() != core.EngineStatusRunning {
				t.Fatalf("optional buffer prevented startup: status=%s err=%v", e.Status(), err)
			}
			want := core.OfflineBufferStatus{Requested: true, Required: required, State: core.OfflineBufferUnavailable}
			if got := e.Stats().OfflineBuffer; got != want || e.transportMgr.offlineBuffer != nil {
				t.Fatalf("startup status = %+v, want %+v and no buffer", got, want)
			}
			if err := os.Remove(blocker); err != nil {
				t.Fatal(err)
			}
			if required {
				err = e.Start(t.Context(), cfg)
			} else {
				err = e.Reload(cfg)
			}
			if err != nil {
				t.Fatal(err)
			}
			want.State = core.OfflineBufferActive
			if got := e.Stats().OfflineBuffer; got != want || e.Status() != core.EngineStatusRunning {
				t.Fatalf("after repair: status=%s buffer=%+v, want %+v", e.Status(), got, want)
			}
			if files, err := os.ReadDir(cfg.Global.Buffer.Path); err != nil || len(files) != 0 {
				t.Fatalf("unexpected files after initialization: %v, err=%v", files, err)
			}
			if err := e.Reload(&core.Config{}); err != nil {
				t.Fatal(err)
			}
			if got := e.Stats().OfflineBuffer; got != (core.OfflineBufferStatus{State: core.OfflineBufferDisabled}) {
				t.Fatalf("stale status after disabling buffer: %+v", got)
			}
		})
	}
}

func checkRequiredBufferRollback(t *testing.T, e *CoreCEngine, err error) {
	t.Helper()
	var pathErr *os.PathError
	if !errors.As(err, &pathErr) || !strings.Contains(err.Error(), "required offline buffer") {
		t.Fatalf("expected a wrapped buffer initialization failure, got %v", err)
	}
	if e.Status() != core.EngineStatusStopped || e.runtime.ctx.Err() == nil || !e.processing.alerts.closed.Load() {
		t.Fatalf("failed start not rolled back: status=%s ctx=%v", e.Status(), e.runtime.ctx.Err())
	}
	for _, f := range []*os.File{e.writes.deadLetters.store.file, e.writes.writeAudits.store.file} {
		if _, err := f.Stat(); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("%s left open after rollback: %v", f.Name(), err)
		}
	}
}

func TestOfflineBufferRequiresWritableDirectory(t *testing.T) {
	// A readable directory that rejects file creation even as root.
	if runtime.GOOS != "linux" {
		t.Skip("requires procfs")
	}
	if _, err := os.ReadDir("/proc/self"); err != nil {
		t.Skipf("procfs unavailable: %v", err)
	}
	if _, err := NewOfflineBuffer("/proc/self", 0); err == nil || !strings.Contains(err.Error(), "cannot persist files") {
		t.Fatalf("expected failed file creation during initialization, got %v", err)
	}
}

func TestOfflineBufferWriteFailureAndRecovery(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "buffer")
	cfg := &core.Config{Global: core.GlobalConfig{Buffer: core.BufferConfig{Enabled: true, Required: true, Path: dir}}}
	e := New().(*CoreCEngine)
	if err := e.Start(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	defer e.Stop()
	ob := e.transportMgr.offlineBuffer
	check := func(state core.OfflineBufferState, failures uint64) {
		t.Helper()
		want := core.OfflineBufferStatus{Requested: true, Required: true, State: state, WriteErrors: failures}
		if got := e.Stats(); got.Status != core.EngineStatusRunning || got.OfflineBuffer != want {
			t.Fatalf("status=%s buffer=%+v, want running with %+v", got.Status, got.OfflineBuffer, want)
		}
	}
	points := []core.DataPoint{{Tag: "first"}, {Tag: "second"}}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := ob.Push(points, "mqtt"); err == nil {
		t.Fatal("expected write to missing directory to fail")
	}
	check(core.OfflineBufferDegraded, 1)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ob.Push(nil, "mqtt"); err != nil {
		t.Fatal(err)
	}
	check(core.OfflineBufferDegraded, 1)
	if err := ob.Push(points, "mqtt"); err != nil {
		t.Fatal(err)
	}
	check(core.OfflineBufferActive, 1)

	// A downstream failure without a local write is not a buffer failure.
	if _, err := ob.Drain("mqtt", func([]core.DataPoint) error { return errMockPublish }); err != nil {
		t.Fatal(err)
	}
	check(core.OfflineBufferActive, 1)
	// A partial replay must persist the unconfirmed subset in the same file.
	blocker := filepath.Join(dir, seqFileName(ob.seqs[0])+".tmp")
	if err := os.Mkdir(blocker, 0o700); err != nil {
		t.Fatal(err)
	}
	partial := func([]core.DataPoint) error { return &core.BatchPublishError{Failed: []int{1}} }
	if _, err := ob.Drain("mqtt", partial); err == nil {
		t.Fatal("expected partial replay rewrite to fail")
	}
	check(core.OfflineBufferDegraded, 2)
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	if _, err := ob.Drain("mqtt", partial); err != nil {
		t.Fatal(err)
	}
	check(core.OfflineBufferActive, 2)
}

func TestOfflineBufferStatsDuringEviction(t *testing.T) {
	e, b, _, _ := newDeliveryTest(t, 1)
	defer e.Stop()
	ob := b.offlineBuffer
	points := []core.DataPoint{{Tag: "point"}}
	if err := ob.Push(points, "primary"); err != nil {
		t.Fatal(err)
	}
	// The eviction callback runs with the disk I/O lock held.
	ob.onEvict = func(string, int) { _ = e.Stats() }
	done := make(chan error, 1)
	go func() { done <- ob.Push(points, "primary") }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stats blocked on the buffer's I/O lock")
	}
}
