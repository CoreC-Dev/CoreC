package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

func TestTagFileWatcherDetectsChange(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tags.yaml")

	initial := `
- name: temperature
  address: "40001"
  type: float32
  interval: 1s
- name: pressure
  address: "40003"
  type: float32
  interval: 1s
`
	if err := os.WriteFile(path, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}

	var reloadCount atomic.Int32
	var lastTagsMu sync.Mutex
	var lastTags []core.TagConfig

	onReload := func(tags []core.TagConfig) error {
		reloadCount.Add(1)
		lastTagsMu.Lock()
		lastTags = tags
		lastTagsMu.Unlock()
		return nil
	}

	w, err := newTagFileWatcher("test-driver", path, "100ms", onReload)
	if err != nil {
		t.Fatalf("newTagFileWatcher failed: %v", err)
	}
	defer w.stop()

	// Wait a bit to ensure the watcher has ticked at least once with no change.
	time.Sleep(250 * time.Millisecond)
	if reloadCount.Load() != 0 {
		t.Fatalf("expected 0 reloads before change, got %d", reloadCount.Load())
	}

	updated := `
- name: temperature
  address: "40001"
  type: float32
  interval: 1s
- name: pressure
  address: "40003"
  type: float32
  interval: 1s
- name: humidity
  address: "40005"
  type: float32
  interval: 2s
`
	if err := os.WriteFile(path, []byte(updated), 0o644); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if reloadCount.Load() >= 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	if reloadCount.Load() < 1 {
		t.Fatalf("expected at least 1 reload after change, got %d", reloadCount.Load())
	}
	lastTagsMu.Lock()
	gotLen := len(lastTags)
	gotName := ""
	if gotLen > 2 {
		gotName = lastTags[2].Name
	}
	lastTagsMu.Unlock()
	if gotLen != 3 {
		t.Fatalf("expected 3 tags after reload, got %d", gotLen)
	}
	if gotName != "humidity" {
		t.Errorf("tag[2] name = %q, want %q", gotName, "humidity")
	}
}

func TestTagFileWatcherNoChangeNoReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tags.yaml")
	content := `
- name: temp
  address: "40001"
  type: float32
  interval: 1s
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	var reloadCount atomic.Int32
	onReload := func(tags []core.TagConfig) error {
		reloadCount.Add(1)
		return nil
	}

	w, err := newTagFileWatcher("test-driver", path, "100ms", onReload)
	if err != nil {
		t.Fatalf("newTagFileWatcher failed: %v", err)
	}
	defer w.stop()

	// Let the watcher tick several times without changing the file.
	time.Sleep(500 * time.Millisecond)
	if reloadCount.Load() != 0 {
		t.Fatalf("expected 0 reloads with no file change, got %d", reloadCount.Load())
	}
}

func TestTagFileWatcherCommitsOnlySuccessfullyAppliedBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tags.yaml")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("- name: a\n")
	calls := 0
	w, err := newTagFileWatcher("d", path, "1h", func(tags []core.TagConfig) error {
		calls++
		if len(tags) != 1 || tags[0].Name != "b" {
			t.Fatal(tags)
		}
		if calls == 1 {
			return os.ErrPermission
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer w.stop()
	before := w.hash
	if tags, hash, err := w.load(); err != nil || tags != nil || hash != before {
		t.Fatalf("unchanged file: %v %s %v", tags, hash, err)
	}
	write("[invalid")
	if err := w.checkAndReload(); err == nil || calls != 0 || before != w.hash {
		t.Fatal("parse failure advanced digest")
	}
	write("- name: b\n")
	if err := w.checkAndReload(); err == nil || before != w.hash {
		t.Fatal("callback failure advanced digest")
	}
	for range 2 {
		if err := w.checkAndReload(); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 || before == w.hash {
		t.Fatalf("retry or unchanged detection failed, calls=%d", calls)
	}
}

const triggerFileTags = `
- name: flag
  address: flag-1
  type: bool
  interval: 1h
  trigger-group: alarms
- name: detail
  address: detail-1
  type: float32
  interval: 1h
  triggers: flag
`

const extraFileTag = "- name: auxiliary\n  address: aux-1\n  type: float32\n  interval: 1h\n"

func newTriggerTagFile(t *testing.T, driverType string) (*CoreCEngine, *tagFileWatcher) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tags.yaml")
	if err := os.WriteFile(path, []byte(triggerFileTags), 0o600); err != nil {
		t.Fatal(err)
	}
	e := New().(*CoreCEngine)
	e.runtime.ctx = t.Context()
	e.lifecycle.scheduler = newSchedulerForTest(t)
	e.processing.dataBus = NewDataBus(16)
	cfg := core.DriverConfig{
		Name: "plc", Type: driverType, TagsFile: path, TagsInterval: "1h",
		Tags: []core.TagConfig{
			{Name: "flag", Address: "flag-1", Type: "bool", Interval: "1h", TriggerGroup: "alarms"},
			{Name: "detail", Address: "detail-1", Type: "float32", Interval: "1h", Triggers: "flag"},
		},
	}
	if err := e.AddDriver(cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.RemoveDriver("plc") })
	watcher := e.driverReg.tagFileWatchers["plc"]
	if watcher == nil {
		t.Fatal("tag-file watcher was not installed")
	}
	return e, watcher
}

func tagFileRunner(t *testing.T, e *CoreCEngine) *taskRunner {
	t.Helper()
	s := e.lifecycle.scheduler
	s.mu.RLock()
	defer s.mu.RUnlock()
	runner := s.tasks["plc_1h0m0s"]
	if runner == nil || runner.gate == nil {
		t.Fatal("plc gate not installed")
	}
	return runner
}

func reloadTriggerFile(t *testing.T, watcher *tagFileWatcher, body string) error {
	t.Helper()
	if err := os.WriteFile(watcher.path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return watcher.checkAndReload()
}

func seedTriggerDetail(t *testing.T, e *CoreCEngine) *taskRunner {
	t.Helper()
	runner := tagFileRunner(t, e)
	runner.gate.rememberDetails([]core.TagValue{{
		Tag: "detail", Value: float64(42), Type: core.TypeFloat32, Quality: core.QualityGood,
	}})
	e.processing.cache.Update(core.DataPoint{
		Driver: "plc", Tag: "detail", Value: float64(42), Type: core.TypeFloat32,
		Quality: core.QualityGood, Timestamp: time.Now(),
	})
	return runner
}

func checkSuppressedFileDetail(t *testing.T, e *CoreCEngine, want any) {
	t.Helper()
	rec := &triggerRecorder{values: map[string]any{"flag": false}}
	_, plan, err := tagFileRunner(t, e).readCycle(t.Context(), rec.read)
	if err != nil {
		t.Fatal(err)
	}
	e.lifecycle.onDriverData("plc", nil, plan, 0)
	bus := e.processing.dataBus.Channel()
	if len(bus) != 1 {
		t.Fatalf("published %d suppressed points, want one", len(bus))
	}
	got := <-bus
	if got.Tag != "detail" || got.Value != want || got.Quality != core.QualityUncertain {
		t.Fatalf("suppressed detail = %+v, want %v/uncertain", got, want)
	}
}

func TestTagFileReloadPreservesOnlyUnchangedTriggerSamples(t *testing.T) {
	registerMockTypes()
	e, watcher := newTriggerTagFile(t, "mock-state")
	oldRunner := seedTriggerDetail(t, e)
	oldDriver, _ := e.GetDriver("plc")
	invalid := strings.Replace(triggerFileTags, "trigger-group: alarms", "protect: write-only\n  trigger-group: alarms", 1)
	if err := reloadTriggerFile(t, watcher, invalid); err == nil {
		t.Fatal("write-only trigger replacement unexpectedly succeeded")
	}
	if got, _ := e.GetDriver("plc"); got != oldDriver || tagFileRunner(t, e) != oldRunner {
		t.Fatal("failed tags reload replaced live driver or task")
	}
	if point, ok := e.processing.cache.Get("plc", "detail"); !ok || point.Value != float64(42) {
		t.Fatalf("failed reload lost cached detail: %+v", point)
	}
	checkSuppressedFileDetail(t, e, float64(42))

	updated := triggerFileTags + extraFileTag
	if err := reloadTriggerFile(t, watcher, updated); err != nil {
		t.Fatal(err)
	}
	if tagFileRunner(t, e) == oldRunner {
		t.Fatal("successful tags reload did not replace task runner")
	}
	checkSuppressedFileDetail(t, e, float64(42))

	if err := reloadTriggerFile(t, watcher, strings.Replace(updated, "detail-1", "detail-2", 1)); err != nil {
		t.Fatal(err)
	}
	plan := &triggerPlan{gate: tagFileRunner(t, e).gate}
	if sample, ok := plan.lastReported(e.processing.cache, "plc", "detail"); ok {
		t.Fatalf("changed address inherited stale sample: %+v", sample)
	}
	if _, ok := e.processing.cache.Get("plc", "detail"); ok {
		t.Fatal("changed address retained old cached value")
	}
}

type observedReloadDriver struct {
	*mockDriverWithState
	logger  core.Logger
	metrics core.Metrics
}

func (d *observedReloadDriver) SetLogger(l core.Logger)   { d.logger = l }
func (d *observedReloadDriver) SetMetrics(m core.Metrics) { d.metrics = m }

func TestTagFileReloadKeepsDriverObservability(t *testing.T) {
	const kind = "mock-observed-reload"
	core.RegisterDriver(kind, func(core.DriverConfig) (core.Driver, error) {
		return &observedReloadDriver{mockDriverWithState: &mockDriverWithState{}}, nil
	})
	e, watcher := newTriggerTagFile(t, kind)
	old, _ := e.GetDriver("plc")
	if err := reloadTriggerFile(t, watcher, triggerFileTags+extraFileTag); err != nil {
		t.Fatal(err)
	}
	current, _ := e.GetDriver("plc")
	if old == current {
		t.Fatal("no replacement installed")
	}
	for _, driver := range []core.Driver{old, current} {
		d := driver.(*observedReloadDriver)
		if d.logger == nil || d.metrics != e.stats.driverMetrics {
			t.Fatal("driver did not receive the logger and engine metrics registry")
		}
	}
}

type triggerReloadDriver struct {
	*mockDriverWithState
	duringStart func()
}

func (d *triggerReloadDriver) Start(ctx context.Context) error {
	if d.duringStart != nil {
		d.duringStart()
	}
	return d.mockDriverWithState.Start(ctx)
}

func TestTagFileReloadIncludesBadTriggerDetailObservedDuringStart(t *testing.T) {
	const kind = "mock-trigger-reload"
	var duringStart func()
	core.RegisterDriver(kind, func(core.DriverConfig) (core.Driver, error) {
		return &triggerReloadDriver{mockDriverWithState: &mockDriverWithState{}, duringStart: duringStart}, nil
	})
	e, watcher := newTriggerTagFile(t, kind)
	old := seedTriggerDetail(t, e)
	duringStart = func() {
		if tagFileRunner(t, e) != old {
			t.Fatal("old task removed before replacement started")
		}
		_, _, err := old.readCycle(t.Context(), func(_ context.Context, _ string, tags []string) ([]core.TagValue, error) {
			if tags[0] == "flag" {
				return []core.TagValue{{Tag: "flag", Value: true, Quality: core.QualityGood}}, nil
			}
			return []core.TagValue{{Tag: "detail", Value: 99, Quality: core.QualityBad}}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := reloadTriggerFile(t, watcher, triggerFileTags+extraFileTag); err != nil {
		t.Fatal(err)
	}
	checkSuppressedFileDetail(t, e, nil)
}

func TestTriggerSampleReuseRequiresSameReadAndGateIdentity(t *testing.T) {
	base := core.DriverConfig{
		Name: "plc", Type: "mock-state", Settings: map[string]any{"device": "A"},
		Tags: []core.TagConfig{
			{Name: "flag", Address: "f1", Type: "bool", TriggerGroup: "g"},
			{Name: "detail", Address: "d1", Type: "float32", Scale: 1, Offset: 2, Triggers: "flag"},
		},
	}
	cases := []struct {
		name   string
		mutate func(*core.DriverConfig)
		want   bool
	}{
		{name: "unchanged", want: true},
		{name: "address", mutate: func(c *core.DriverConfig) { c.Tags[1].Address = "d2" }},
		{name: "type", mutate: func(c *core.DriverConfig) { c.Tags[1].Type = "float64" }},
		{name: "scale-units", mutate: func(c *core.DriverConfig) { c.Tags[1].Scale = 2 }},
		{name: "offset-units", mutate: func(c *core.DriverConfig) { c.Tags[1].Offset = 3 }},
		{name: "gate-binding", mutate: func(c *core.DriverConfig) { c.Tags[1].Triggers = "other-flag" }},
		{name: "condition-address", mutate: func(c *core.DriverConfig) { c.Tags[0].Address = "f2" }},
		{name: "condition-removed", mutate: func(c *core.DriverConfig) { c.Tags = c.Tags[1:] }},
		{name: "condition-ambiguous", mutate: func(c *core.DriverConfig) { c.Tags = append(c.Tags, c.Tags[0]) }},
		{name: "detail-ambiguous", mutate: func(c *core.DriverConfig) { c.Tags = append(c.Tags, c.Tags[1]) }},
		{name: "period-only", mutate: func(c *core.DriverConfig) { c.Tags[1].Interval = "2h" }, want: true},
		{name: "protection", mutate: func(c *core.DriverConfig) { c.Tags[1].Protect = "write-only" }},
		{name: "driver-settings-device", mutate: func(c *core.DriverConfig) { c.Settings["device"] = "B" }},
		{name: "driver-type-revision", mutate: func(c *core.DriverConfig) { c.Type = "other-mock" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			updated := base
			updated.Tags = append([]core.TagConfig(nil), base.Tags...)
			updated.Settings = map[string]any{"device": "A"}
			if tc.mutate != nil {
				tc.mutate(&updated)
			}
			got := triggerSampleReusableTags(base, updated)["detail"]
			if got != tc.want {
				t.Fatalf("detail reusable = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestTagFileWatcherBadInterval(t *testing.T) {
	_, err := newTagFileWatcher("test", "/dev/null", "not-a-duration", func([]core.TagConfig) error { return nil })
	if err == nil {
		t.Fatal("expected error for invalid interval, got nil")
	}
}
