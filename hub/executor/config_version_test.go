package executor

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/CoreC-Dev/CoreC/core"
	"github.com/CoreC-Dev/CoreC/hub/route"
)

func TestConditionalReloadSingleWinner(t *testing.T) {
	path := backupTestConfig(t, t.TempDir(), "global:\n  log-level: info\n")
	Init(&mockEngineForExecutor{}, &core.Config{}, path)
	defer Init(nil, nil, "")
	_, base, err := route.GetRawConfigFunc()
	if err != nil || base == "" {
		t.Fatalf("initial version %q: %v", base, err)
	}
	type result struct {
		level, version string
		err            error
	}
	results := make(chan result, 2)
	for _, level := range []string{"debug", "warn"} {
		go func() {
			version, err := route.ReloadFunc("", "global:\n  log-level: "+level+"\n", "", route.IfMatch{base})
			results <- result{level, version, err}
		}()
	}
	winner, loser := <-results, <-results
	if winner.err != nil {
		winner, loser = loser, winner
	}
	if winner.err != nil || winner.version == base || winner.version == "" || !errors.Is(loser.err, route.ErrConfigChanged) || loser.version != "" {
		t.Fatalf("unexpected results: %+v %+v", winner, loser)
	}
	text, version, err := route.GetRawConfigFunc()
	if err != nil || version != winner.version || !strings.Contains(text, "log-level: "+winner.level) {
		t.Fatalf("snapshot does not match winning PUT: %q %v", version, err)
	}
	disk, err := os.ReadFile(path)
	if err != nil || string(disk) != "global:\n  log-level: "+winner.level+"\n" {
		t.Fatalf("unexpected persisted config: %v", err)
	}
	if backups, err := ListConfigBackups(); err != nil || len(backups) != 1 {
		t.Fatalf("backups: %d %v", len(backups), err)
	}
}

func TestConditionalReloadAfterPatch(t *testing.T) {
	path := backupTestConfig(t, t.TempDir(), "global:\n  log-level: info\n")
	Init(&mockEngineForExecutor{}, &core.Config{}, path)
	defer Init(nil, nil, "")
	_, base, err := rawConfigSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if err := Patch(map[string]any{"log-level": "warn"}); err != nil {
		t.Fatal(err)
	}
	before := ConfigAuditHistory()
	if _, err := reloadIfMatch("missing.yaml", "", "", route.IfMatch{base}); !errors.Is(err, route.ErrConfigChanged) {
		t.Fatalf("expected precondition before path load, got %v", err)
	}
	if configPath != path || len(ConfigAuditHistory()) != len(before) {
		t.Fatal("stale PUT changed path or audit")
	}
	if _, err := reloadIfMatch("", "global:\n  log-level: debug\n", "", nil); err != nil {
		t.Fatalf("unconditional PUT: %v", err)
	}
}
