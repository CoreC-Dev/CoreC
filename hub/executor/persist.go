package executor

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/CoreC-Dev/CoreC/hub/route"
)

// Persist retries only the exact authored bytes of a failed save. Publishing
// any new configuration replaces both the receipt and its pending source.
func (transactions) Persist(condition route.IfMatch) (route.ConfigReceipt, error) {
	mux.Lock()
	defer mux.Unlock()
	if len(condition) != 1 {
		return route.ConfigReceipt{}, route.ErrConfigVersionRequired
	}
	tag := strings.TrimSpace(condition[0])
	if tag == "" || tag == "*" || strings.Contains(tag, ",") {
		return route.ConfigReceipt{}, route.ErrConfigVersionRequired
	}
	if tag != lastReceipt.ETag {
		return route.ConfigReceipt{}, route.ErrConfigChanged
	}
	if lastReceipt.Persistence != "failed" || activeSource.text == "" || configPath == "" {
		return route.ConfigReceipt{}, route.ErrNoPendingSave
	}
	persistLocked()
	lastReceipt.Apply = "not-applied"
	if lastReceipt.Persistence != "saved" {
		return lastReceipt, route.ErrConfigPersist
	}
	return lastReceipt, nil
}

func persistLocked() {
	if configPath == "" {
		lastReceipt.Persistence = "no-path"
		return
	}
	// Repeated I/O failures must not evict older recovery points by
	// snapshotting the same unchanged file on each retry.
	if !alreadyBackedUpLocked() {
		lastReceipt.Backup, lastReceipt.BackupName = snapshotExistingConfig(configPath)
	}
	if err := replaceConfigFile(configPath, activeSource.text); err != nil {
		slog.Warn("config applied in memory but failed to persist to disk", "path", configPath, "error", err)
		lastReceipt.Persistence = "failed"
		return
	}
	lastReceipt.Persistence = "saved"
	slog.Info("config persisted to disk", "path", configPath)
}

func alreadyBackedUpLocked() bool {
	if lastReceipt.BackupName == "" {
		return false
	}
	prior, err := getConfigBackupLocked(lastReceipt.BackupName)
	if err != nil {
		return false
	}
	info, err := os.Stat(configPath)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	data, err := os.ReadFile(configPath)
	return err == nil && string(data) == prior
}

// Write privately in the target directory. No failed write or sync may
// truncate the previous configuration or publish a partial backup.
func replaceConfigFile(path, text string) error {
	if info, err := os.Stat(path); err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm()&0o222 == 0 {
			return fmt.Errorf("target is not a writable regular file")
		}
		// Honor existing file permissions even in a writable directory.
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		path, err = filepath.EvalSymlinks(path)
		if err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".corec-config-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0o600); err == nil {
		_, err = f.WriteString(text)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
