package executor

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/CoreC-Dev/CoreC/hub/route"
)

func TestReviewedRestoreSameNameReplacement(t *testing.T) {
	eng := &mockEngineForExecutor{}
	path, base := setupTransactions(t, eng, baseSource)
	name, err := CreateConfigBackup()
	if err != nil {
		t.Fatal(err)
	}
	preview, err := GetConfigBackup(name)
	if err != nil {
		t.Fatal(err)
	}
	// Same filename, length and timestamp in the list; only the bytes differ.
	const replacement = "global:\n  log-level: info\n"
	file := filepath.Join(filepath.Dir(path), backupDirName, name)
	if err := os.WriteFile(file, []byte(replacement), 0o600); err != nil {
		t.Fatal(err)
	}
	before := ConfigAuditHistory()
	ops := transactions{}
	receipt, err := ops.RestoreReviewed(name, "bob", base, route.BackupSHA256(preview))
	if !errors.Is(err, route.ErrBackupChanged) || receipt.ETag != "" {
		t.Fatalf("same-name replacement: %+v, %v", receipt, err)
	}
	fresh := route.BackupSHA256(replacement)
	if _, err := ops.RestoreReviewed(name, "bob", route.IfMatch{`"stale"`}, fresh); !errors.Is(err, route.ErrConfigChanged) {
		t.Fatalf("fresh backup must not override a stale active version: %v", err)
	}
	backups, err := ListConfigBackups()
	if err != nil || len(backups) != 1 || eng.suspended || eng.resumed || !reflect.DeepEqual(before, ConfigAuditHistory()) {
		t.Fatalf("conflict had side effects: %+v, %v", backups, err)
	}
	text, _, current, err := ops.Snapshot(true)
	if err != nil || current.ETag != base[0] || text != baseSource || CurrentConfig().Global.LogLevel != "warn" {
		t.Fatalf("changed active configuration: %+v, %v", current, err)
	}
	requireConfigText(t, path, baseSource)
	requireConfigText(t, file, replacement)
	restored, err := ops.RestoreReviewed(name, "bob", base, fresh)
	if err != nil || restored.ETag == base[0] || restored.Persistence != "saved" || CurrentConfig().Global.LogLevel != "info" {
		t.Fatalf("fresh review: %+v, %v", restored, err)
	}
	requireConfigText(t, path, replacement)
	checkRestoreReceipt(t, restored)
}
