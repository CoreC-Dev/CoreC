package executor

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/CoreC-Dev/CoreC/config"
	"github.com/CoreC-Dev/CoreC/core"
	"github.com/CoreC-Dev/CoreC/hub/route"
	"github.com/CoreC-Dev/CoreC/log"
)

const baseSource = "global:\n  log-level: warn\n"

func setupTransactions(t *testing.T, eng core.Engine, text string) (string, route.IfMatch) {
	t.Helper()
	level := log.Level()
	path := backupTestConfig(t, t.TempDir(), text)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	Init(eng, cfg, path)
	t.Cleanup(func() {
		Init(nil, nil, "")
		log.SetLevel(level)
	})
	source, _, receipt, err := route.ConfigOps.Snapshot(true)
	if err != nil || source != text || receipt.ETag == "" || receipt.Apply != "" {
		t.Fatalf("initial source mismatch: %+v, err=%v", receipt, err)
	}
	return path, route.IfMatch{receipt.ETag}
}

func requireConfigText(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil || string(data) != want {
		t.Fatalf("unexpected file contents at %s, err=%v", path, err)
	}
}

func TestConfigRestoreAndPatchPreconditions(t *testing.T) {
	eng := &mockEngineForExecutor{}
	path, base := setupTransactions(t, eng, baseSource)
	ops := route.ConfigOps
	payload := "global:\n  log-level: error\n"
	saved, err := ops.Reload("", payload, "alice", base, false)
	if err != nil || saved.ETag == base[0] || saved.Backup != "created" || saved.BackupName == "" || saved.Persistence != "saved" {
		t.Fatalf("save %+v, err=%v", saved, err)
	}
	checkStaleConditions(t, eng, base)
	requireConfigText(t, path, payload)
	patch, err := ops.Patch(map[string]any{"log-level": "info"}, "bob", route.IfMatch{saved.ETag})
	if err != nil || patch.ETag == "" || patch.ETag == saved.ETag || patch.Apply != "runtime-only" || patch.Persistence != "runtime-only" || patch.Backup != "skipped" {
		t.Fatalf("patch %+v, err=%v", patch, err)
	}
	requireConfigText(t, path, payload)
	if _, err := ops.Restore(saved.BackupName, "bob", route.IfMatch{saved.ETag}); !errors.Is(err, route.ErrConfigChanged) {
		t.Fatalf("restore ignored intervening patch: %v", err)
	}
	restored, err := ops.Restore(saved.BackupName, "bob", route.IfMatch{patch.ETag})
	if err != nil || restored.ETag == patch.ETag || restored.Apply != "applied" || restored.Persistence != "saved" || restored.Backup != "created" || restored.BackupName == saved.BackupName {
		t.Fatalf("restore %+v, err=%v", restored, err)
	}
	requireConfigText(t, path, baseSource)
	requireConfigText(t, filepath.Join(filepath.Dir(path), "backups", restored.BackupName), payload)
	checkRestoreReceipt(t, restored)
}

func checkRestoreReceipt(t *testing.T, restored route.ConfigReceipt) {
	t.Helper()
	_, _, got, err := route.ConfigOps.Snapshot(false)
	if err != nil || !reflect.DeepEqual(got, restored) || ConfigAuditHistory()[0].Remote != "bob" {
		t.Fatalf("restore receipt %+v, err=%v", got, err)
	}
}

func checkStaleConditions(t *testing.T, eng *mockEngineForExecutor, base route.IfMatch) {
	t.Helper()
	ops := route.ConfigOps
	eng.suspended = false
	before := ConfigAuditHistory()
	// Even a missing backup must conflict before reading any backup file.
	if _, err := ops.Restore("1.yaml", "bob", base); !errors.Is(err, route.ErrConfigChanged) {
		t.Fatalf("stale restore: %v", err)
	}
	if _, err := ops.Patch(map[string]any{"log-level": "debug"}, "bob", base); !errors.Is(err, route.ErrConfigChanged) {
		t.Fatalf("stale patch: %v", err)
	}
	if _, err := ops.Preview("!bad", base); !errors.Is(err, route.ErrConfigChanged) {
		t.Fatalf("stale dry run: %v", err)
	}
	backups, err := ListConfigBackups()
	if err != nil || len(backups) != 1 || eng.suspended || !reflect.DeepEqual(before, ConfigAuditHistory()) || CurrentConfig().Global.LogLevel != "error" {
		t.Fatal("stale mutation had side effects")
	}
}

func TestConfigPatchRestoreSingleWinner(t *testing.T) {
	_, base := setupTransactions(t, &mockEngineForExecutor{}, baseSource)
	name, err := CreateConfigBackup()
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		receipt route.ConfigReceipt
		err     error
	}
	ch := make(chan result, 2)
	go func() {
		r, err := route.ConfigOps.Restore(name, "alice", base)
		ch <- result{r, err}
	}()
	go func() {
		r, err := route.ConfigOps.Patch(map[string]any{"log-level": "debug"}, "bob", base)
		ch <- result{r, err}
	}()
	winner, loser := <-ch, <-ch
	if winner.err != nil {
		winner, loser = loser, winner
	}
	_, _, snapshot, err := route.ConfigOps.Snapshot(true)
	if err != nil || winner.err != nil || !errors.Is(loser.err, route.ErrConfigChanged) || loser.receipt.ETag != "" || winner.receipt.ETag == base[0] || !reflect.DeepEqual(snapshot, winner.receipt) {
		t.Fatalf("concurrent results: %+v, %+v, snapshot %+v", winner, loser, snapshot)
	}
}

func TestConfigPatchAllOrNothing(t *testing.T) {
	eng := &patchableEngine{}
	_, base := setupTransactions(t, eng, baseSource)
	before := ConfigAuditHistory()
	ops := route.ConfigOps
	if _, err := ops.Patch(map[string]any{"stale-threshold": "2s", "log-level": "typo"}, "", base); err == nil {
		t.Fatal("accepted partially invalid patch")
	}
	if eng.threshold != 0 || !reflect.DeepEqual(before, ConfigAuditHistory()) {
		t.Fatal("failed patch partially applied")
	}
	noop, err := ops.Patch(map[string]any{"log-level": ""}, "", base)
	if err != nil || noop.ETag != base[0] || noop.Apply != "not-applied" {
		t.Fatalf("no-op: %+v, %v", noop, err)
	}
	r, err := ops.Patch(map[string]any{"stale-threshold": "2s", "log-level": "debug"}, "", base)
	if err != nil || eng.threshold != 2*time.Second || len(r.Restart) != 0 || r.ETag == base[0] {
		t.Fatalf("multi-key patch: %+v, %v", r, err)
	}
	text, _, snapshot, err := ops.Snapshot(true)
	if err != nil || snapshot.ETag != r.ETag || !strings.Contains(text, "stale-threshold: 2s") || !strings.Contains(text, "log-level: debug") {
		t.Fatalf("snapshot: %q %+v, %v", text, snapshot, err)
	}
}

func TestConfigPersistRetriesBytesOnly(t *testing.T) {
	t.Setenv("COREC_RETRY_LEVEL", "error")
	eng := &mockEngineForExecutor{}
	path, base := setupTransactions(t, eng, baseSource)
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	ops := route.ConfigOps
	payload := "# exact source\nglobal:\n  log-level: ${COREC_RETRY_LEVEL}\n  engine:\n    workers: 2\n"
	r, err := ops.Reload("", payload, "alice", base, false)
	if err != nil || r.Apply != "applied" || r.Persistence != "failed" || r.Backup != "created" || !slices.Equal(r.Restart, []string{"global.engine"}) {
		t.Fatalf("failed write: %+v, err=%v", r, err)
	}
	requireConfigText(t, path, baseSource)
	eng.suspended, eng.resumed = false, false
	before := ConfigAuditHistory()
	checkFailedPersist(t, base, r)
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("COREC_RETRY_LEVEL", "info")
	checkSuccessfulPersist(t, r)
	if eng.suspended || eng.resumed || CurrentConfig().Global.LogLevel != "error" || !reflect.DeepEqual(before, ConfigAuditHistory()) {
		t.Fatal("persistence retry reapplied the configuration")
	}
	requireConfigText(t, path, payload)
	backups, err := ListConfigBackups()
	if err != nil || len(backups) != 1 {
		t.Fatalf("retry duplicated backup: %v, %v", backups, err)
	}
}

func checkFailedPersist(t *testing.T, base route.IfMatch, r route.ConfigReceipt) {
	t.Helper()
	ops := route.ConfigOps
	for _, bad := range []route.IfMatch{nil, {""}, {"*"}, {r.ETag, r.ETag}, {r.ETag + ", " + base[0]}} {
		if _, err := ops.Persist(bad); !errors.Is(err, route.ErrConfigVersionRequired) {
			t.Fatalf("accepted nonspecific version %q: %v", bad, err)
		}
	}
	if _, err := ops.Persist(base); !errors.Is(err, route.ErrConfigChanged) {
		t.Fatalf("stale retry: %v", err)
	}
	retry, err := ops.Persist(route.IfMatch{r.ETag})
	if !errors.Is(err, route.ErrConfigPersist) || retry.Apply != "not-applied" || retry.Persistence != "failed" || retry.BackupName != r.BackupName {
		t.Fatalf("retry failure: %+v, err=%v", retry, err)
	}
}

func checkSuccessfulPersist(t *testing.T, r route.ConfigReceipt) {
	t.Helper()
	ops := route.ConfigOps
	pending := route.IfMatch{r.ETag}
	saved, err := ops.Persist(pending)
	if err != nil || saved.Apply != "not-applied" || saved.Persistence != "saved" || saved.ETag != r.ETag || saved.BackupName != r.BackupName || !slices.Equal(saved.Restart, r.Restart) {
		t.Fatalf("retry: %+v, err=%v", saved, err)
	}
	if _, err := ops.Persist(pending); !errors.Is(err, route.ErrNoPendingSave) {
		t.Fatalf("duplicate retry: %v", err)
	}
	_, _, snapshot, err := ops.Snapshot(true)
	if err != nil || !reflect.DeepEqual(snapshot, saved) {
		t.Fatalf("snapshot lost persistence receipt: %+v, %v", snapshot, err)
	}
}

func TestConfigRestoreSaveRetrySingleWinner(t *testing.T) {
	eng := &mockEngineForExecutor{}
	const restored = "# restore exactly these bytes\n" + baseSource
	path, base := setupTransactions(t, eng, restored)
	ops := route.ConfigOps
	first, err := ops.Reload("", "global:\n  log-level: error\n", "", base, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	pending, err := ops.Restore(first.BackupName, "", route.IfMatch{first.ETag})
	if err != nil || pending.Persistence != "failed" || pending.Apply != "applied" {
		t.Fatalf("restore: %+v, %v", pending, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	eng.suspended, eng.resumed = false, false
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := ops.Persist(route.IfMatch{pending.ETag})
			errs <- err
		}()
	}
	winner, duplicate := <-errs, <-errs
	if winner != nil {
		winner, duplicate = duplicate, winner
	}
	if winner != nil || !errors.Is(duplicate, route.ErrNoPendingSave) || eng.suspended || eng.resumed {
		t.Fatalf("concurrent persistence retries: %v, %v", winner, duplicate)
	}
	requireConfigText(t, path, restored)
}

func TestConfigPatchSupersedesFailedRestoreSave(t *testing.T) {
	path, base := setupTransactions(t, &mockEngineForExecutor{}, baseSource)
	name, err := CreateConfigBackup()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	ops := route.ConfigOps
	r, err := ops.Restore(name, "", base)
	if err != nil || r.Persistence != "failed" || r.Backup != "failed" || r.BackupName != "" {
		t.Fatalf("restore: %+v, %v", r, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	patch, err := ops.Patch(map[string]any{"log-level": "info"}, "", route.IfMatch{r.ETag})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ops.Persist(route.IfMatch{r.ETag}); !errors.Is(err, route.ErrConfigChanged) {
		t.Fatalf("accepted superseded save: %v", err)
	}
	if _, err := ops.Persist(route.IfMatch{patch.ETag}); !errors.Is(err, route.ErrNoPendingSave) {
		t.Fatalf("persisted runtime-only patch: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("stale retry wrote a file")
	}
}

func TestConfigReceiptBackupFailureAndNoPath(t *testing.T) {
	path, base := setupTransactions(t, &mockEngineForExecutor{}, baseSource)
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "backups"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := route.ConfigOps.Reload("", baseSource, "", base, false)
	if err != nil || r.Backup != "failed" || r.BackupName != "" || r.Persistence != "saved" {
		t.Fatalf("failed backup blocked save: %+v, %v", r, err)
	}
	r, err = route.ConfigOps.Reload("", "", "", route.IfMatch{r.ETag}, false)
	if err != nil || r.Persistence != "loaded" || r.Backup != "skipped" {
		t.Fatalf("file reload: %+v, %v", r, err)
	}
	Init(&mockEngineForExecutor{}, &core.Config{}, "")
	r, err = route.ConfigOps.Reload("", baseSource, "", nil, false)
	if err != nil || r.Persistence != "no-path" || r.Backup != "skipped" {
		t.Fatalf("no path: %+v, %v", r, err)
	}
	if _, err := route.ConfigOps.Persist(route.IfMatch{r.ETag}); !errors.Is(err, route.ErrNoPendingSave) {
		t.Fatalf("retry without a path: %v", err)
	}
}
