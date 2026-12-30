package engine

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

// TestTagFileReloadNoGoroutineLeak verifies that repeatedly reloading a
// driver's tags-file does not leak watcher goroutines: each reload must
// stop the previous watcher, otherwise the watchers' goroutines pile up
// without bound.
func TestTagFileReloadNoGoroutineLeak(t *testing.T) {
	registerMockTypes()

	dir := t.TempDir()
	path := filepath.Join(dir, "tags.yaml")

	initial := `
- name: temperature
  address: "40001"
  type: float32
  interval: 100ms
`
	if err := os.WriteFile(path, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}

	eng := New()
	cfg := &core.Config{
		Drivers: []core.DriverConfig{
			{
				Name:         "watched",
				Type:         "mock-state",
				TagsFile:     path,
				TagsInterval: "100ms",
				Tags:         []core.TagConfig{{Name: "temperature", Interval: "100ms"}},
			},
		},
		Transports: []core.TransportConfig{{Name: "t1", Type: "mock-data"}},
	}

	ctx := t.Context()

	if err := eng.Start(ctx, cfg); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer eng.Stop()

	// Let the watcher settle.
	time.Sleep(300 * time.Millisecond)

	runtime.GC()
	baseGoroutines := runtime.NumGoroutine()

	// Trigger many reloads by rewriting the file with a changing tag count.
	for i := range 10 {
		content := "- name: temperature\n  address: \"40001\"\n  type: float32\n  interval: 100ms\n"
		for j := 0; j <= i; j++ {
			content += "- name: extra" + itoa(j) + "\n  address: \"40" + itoa2(j) + "0\"\n  type: float32\n  interval: 100ms\n"
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
	}

	runtime.GC()
	finalGoroutines := runtime.NumGoroutine()

	leaked := finalGoroutines - baseGoroutines
	t.Logf("goroutines: base=%d final=%d delta=%d", baseGoroutines, finalGoroutines, leaked)
	if leaked > 3 {
		t.Errorf("goroutine leak: started=%d, after %d reloads=%d (delta=%d)", baseGoroutines, 10, finalGoroutines, leaked)
	}
}

func TestReplacingDriverRetiresOnlyItsPreviousWatcher(t *testing.T) {
	registerMockTypes()
	path := filepath.Join(t.TempDir(), "tags.yaml")
	if err := os.WriteFile(path, []byte("- name: pressure\n  address: '40001'\n  type: int16\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := core.DriverConfig{Name: "watched", Type: "mock-state", TagsFile: path, TagsInterval: "1h"}
	e := New().(*CoreCEngine)
	if err := e.Start(t.Context(), &core.Config{Drivers: []core.DriverConfig{cfg}}); err != nil {
		t.Fatal(err)
	}
	defer e.Stop()
	watchers := e.driverReg.tagFileWatchers
	first := watchers[cfg.Name]
	invalid := cfg
	invalid.Type = "no-such-driver"
	if err := e.AddDriver(invalid); err == nil || first == nil || watchers[cfg.Name] != first {
		t.Fatal("failed replacement changed the live watcher")
	}
	if err := e.AddDriver(cfg); err != nil {
		t.Fatal(err)
	}
	second := watchers[cfg.Name]
	if second == nil || second == first {
		t.Fatal("missing replacement watcher")
	}
	select {
	case <-first.done:
	default:
		t.Fatal("previous watcher can still replace the new driver")
	}
	cfg.TagsFile, cfg.TagsInterval = "", ""
	if err := e.AddDriver(cfg); err != nil || watchers[cfg.Name] != nil {
		t.Fatalf("replacing with an inline configuration: %v", err)
	}
	select {
	case <-second.done:
	default:
		t.Fatal("file reloads still active for inline configuration")
	}
}

func itoa(j int) string {
	return string(rune('0' + j))
}
func itoa2(j int) string {
	return string(rune('1'+j)) + "0"
}
