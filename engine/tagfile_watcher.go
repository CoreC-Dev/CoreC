package engine

import (
	"fmt"
	"log/slog"

	"github.com/CoreC-Dev/CoreC/core"
)

// startTagFileWatcher starts a hot-reload watcher for a driver's tags-file
// if both TagsFile and TagsInterval are configured.
func (r *driverRegistry) startTagFileWatcher(config core.DriverConfig) {
	if config.TagsFile == "" || config.TagsInterval == "" {
		return
	}

	// The reload callback replaces the driver's tags with the file content.
	// It rebuilds the DriverConfig with the new tags and swaps the driver
	// in place.
	//
	// IMPORTANT: This callback runs inside the watcher's own loop() goroutine.
	// We must NOT call RemoveDriver() here because RemoveDriver →
	// stopTagFileWatcher → w.stop() → <-w.done would deadlock (loop() is
	// blocked in this callback and can never close done). We must also NOT
	// call AddDriver(), because AddDriver → startTagFileWatcher would start
	// a SECOND watcher for the same driver. That second watcher's goroutine
	// could never be stopped (the old watcher, having deleted itself from
	// the map, would no longer be reachable by stopAllTagFileWatchers),
	// leaking a goroutine on every reload.
	//
	// Instead we call reloadDriverTags(), which swaps the driver underneath
	// the SAME watcher. The watcher stays in tagFileWatchers, its goroutine
	// keeps running, and no new watcher is started — so no goroutine leaks.
	driverName := config.Name
	onReload := func(newTags []core.TagConfig) error {
		r.eng.mu.RLock()
		baseCfg, ok := r.driverConfigs[driverName]
		r.eng.mu.RUnlock()
		if !ok {
			return fmt.Errorf("driver %s config not found during tag-file reload", driverName)
		}

		// Hot reload keeps the load-time semantics: file tags first, then
		// the inline tags authored in the main config. Replacing with the
		// file alone would silently drop every inline tag from the driver,
		// its scheduler task, and driverConfigs.
		updatedCfg := baseCfg
		if baseCfg.InlineTags != nil {
			updatedCfg.Tags = baseCfg.InlineTags
			if err := core.MergeFileAndInlineTags(&updatedCfg, newTags); err != nil {
				return fmt.Errorf("driver %s: %w", driverName, err)
			}
		} else {
			// Config built in code has no projection: keep file-only.
			updatedCfg.Tags = newTags
		}
		merged := updatedCfg.Tags

		slog.Info("reloading driver from tags-file",
			"driver", driverName, "old_tags", len(baseCfg.Tags), "new_tags", len(merged))

		if err := r.reloadDriverTags(updatedCfg); err != nil {
			return fmt.Errorf("failed to reload driver with new tags: %w", err)
		}
		return nil
	}

	watchPath := config.TagsFileResolved
	if watchPath == "" {
		watchPath = config.TagsFile
	}
	w, err := newTagFileWatcher(config.Name, watchPath, config.TagsInterval, onReload)
	if err != nil {
		slog.Error("failed to start tag-file watcher",
			"driver", config.Name, "path", config.TagsFile, "error", err)
		return
	}

	r.eng.mu.Lock()
	r.tagFileWatchers[config.Name] = w
	r.eng.mu.Unlock()
}

// reloadDriverTags swaps a driver's tags in place without starting a new
// tag-file watcher. It is used by the tag-file reload callback (see
// startTagFileWatcher) so the existing watcher goroutine keeps running and
// stays in tagFileWatchers — avoiding a goroutine leak on every reload.
//
// It mirrors AddDriver but deliberately skips startTagFileWatcher and
// never touches the tagFileWatchers map. The existing watcher continues
// to poll the same file and will fire this same swap on the next change.
func (r *driverRegistry) reloadDriverTags(config core.DriverConfig) error {
	driver, err := startDriver(r, config)
	if err != nil {
		return err
	}

	// Inline teardown of the old driver. We do NOT delete from
	// tagFileWatchers or call stopTagFileWatcher: the running watcher
	// goroutine (which is executing the callback that called us) must
	// remain in the map so Stop() can still reach it and so it can
	// detect future changes. Calling w.stop() here would deadlock
	// (w.stop() waits for loop(), which is blocked in us).
	r.eng.mu.Lock()
	oldDriver, ok := r.drivers[config.Name]
	oldConfig := r.driverConfigs[config.Name]
	if ok {
		delete(r.drivers, config.Name)
		delete(r.tagIndexes, config.Name)
	}
	r.eng.mu.Unlock()

	s := r.eng.lifecycle.scheduler
	var previous []*triggerGate
	if ok {
		previous = driverTriggerGates(s, config.Name)
		cancelDriverTasks(s, config.Name, false)
		if err := oldDriver.Stop(); err != nil {
			slog.Error("failed to stop old driver for tag reload",
				"driver", config.Name, "error", err)
		}
	}

	// Evict only after successful startup and before the new tasks can publish.
	reusable := triggerSampleReusableTags(oldConfig, config)
	for i := range oldConfig.Tags {
		name := oldConfig.Tags[i].Name
		if !reusable[name] {
			r.eng.processing.cache.DeleteTag(config.Name, name)
			slog.Info("evicted cached value for changed tag identity", "driver", config.Name, "tag", name)
		}
	}
	r.installDriver(driver, config)
	r.scheduleDriverTags(config)
	restoreTriggerSamples(s, config.Name, previous, reusable)

	slog.Info("driver reloaded from tags-file",
		"name", config.Name, "type", config.Type, "tags", len(config.Tags))
	return nil
}

// stopTagFileWatcher stops the watcher for a specific driver if one exists.
func (r *driverRegistry) stopTagFileWatcher(name string) {
	r.eng.mu.Lock()
	w, ok := r.tagFileWatchers[name]
	if ok {
		delete(r.tagFileWatchers, name)
	}
	r.eng.mu.Unlock()
	if ok {
		w.stop()
	}
}

// stopAllTagFileWatchers stops all active tag-file watchers.
func (r *driverRegistry) stopAllTagFileWatchers() {
	r.eng.mu.Lock()
	watchers := make([]*tagFileWatcher, 0, len(r.tagFileWatchers))
	for name, w := range r.tagFileWatchers {
		watchers = append(watchers, w)
		delete(r.tagFileWatchers, name)
	}
	r.eng.mu.Unlock()
	for _, w := range watchers {
		w.stop()
	}
}
