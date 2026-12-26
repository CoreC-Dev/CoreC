package executor

import (
	"fmt"
	"log/slog"
	"reflect"

	"github.com/CoreC-Dev/CoreC/core"
	"github.com/CoreC-Dev/CoreC/log"
)

// ApplyConfig applies configuration diffs to the running engine.
func ApplyConfig(cfg *core.Config, force bool) error {
	mux.Lock()
	defer mux.Unlock()
	if err := applyConfigLocked(cfg, force); err != nil {
		return err
	}
	// Direct Go callers supply no authored YAML.
	activeSource = configSource{unknown: activeSource.unknown || len(activeSource.refs) > 0}
	return nil
}

func applyConfigLocked(cfg *core.Config, force bool) error {
	if engine == nil {
		return fmt.Errorf("engine not initialized in executor")
	}

	slog.Info("applying configuration updates")

	// Suspend engine to pause task ticks.
	if err := engine.Suspend(); err != nil {
		slog.Error("failed to suspend engine during config reload", "error", err)
	}
	defer func() {
		// Ensure engine resumes even if diff application encounters partial errors
		if err := engine.Resume(); err != nil {
			slog.Error("failed to resume engine after config reload", "error", err)
		}
	}()

	oldCfg := currentCfg
	if oldCfg == nil {
		oldCfg = &core.Config{}
	}

	// act records every mutation the diffs apply so any later failure
	// can roll the engine back to the pre-reload component set —
	// without it a half-applied reload would leave the engine
	// inconsistent with currentCfg (removed components staying removed
	// while /configs/raw kept showing them).
	act := &diffActions{}

	// Diff and update drivers.
	if err := diffDrivers(oldCfg.Drivers, cfg.Drivers, force, act); err != nil {
		act.rollback(oldCfg)
		slog.Warn("config reload rolled back to pre-reload state: driver diff failed",
			"error", err)
		return fmt.Errorf("error updating drivers: %w", err)
	}

	// Diff and update transports.
	if err := diffTransports(oldCfg.Transports, cfg.Transports, force, act); err != nil {
		act.rollback(oldCfg)
		slog.Warn("config reload rolled back to pre-reload state: transport diff failed",
			"error", err)
		return fmt.Errorf("error updating transports: %w", err)
	}

	// Update rules.
	if force || !reflect.DeepEqual(oldCfg.Rules, cfg.Rules) {
		if err := engine.SetRules(cfg.Rules); err != nil {
			act.rollback(oldCfg)
			slog.Warn("config reload rolled back to pre-reload state: rule update failed",
				"error", err)
			return fmt.Errorf("error updating rules: %w", err)
		}
		act.rulesApplied = true
		slog.Info("rules updated", "count", len(cfg.Rules))
	}

	// Hot-apply derived tags (a derived-tags change must
	// actually take effect — PUT must not return success while nothing
	// happens). The engine compiles the
	// new set before stopping the old evaluator, so a broken expression
	// keeps the previous tags running. Engines without the role keep
	// the restart-required warning path below.
	if force || !reflect.DeepEqual(oldCfg.DerivedTags, cfg.DerivedTags) {
		if applier, ok := engine.(core.DerivedTagApplier); ok && applier != nil {
			if err := applier.ApplyDerivedTags(cfg.DerivedTags); err != nil {
				// The evaluator itself is fail-safe (old set still
				// running), but drivers/transports/rules may already
				// have been swapped — roll them back so the engine
				// matches the pre-reload config exactly.
				act.rollback(oldCfg)
				slog.Warn("config reload rolled back to pre-reload state: derived tags update failed",
					"error", err)
				return fmt.Errorf("error updating derived tags: %w", err)
			}
			slog.Info("derived tags updated", "count", len(cfg.DerivedTags))
		} else {
			slog.Warn("derived-tags changed but this engine does not support hot-apply; requires restart to take effect")
		}
	}

	if lvl, ok := log.ParseLevel(cfg.Global.LogLevel); ok {
		log.SetLevel(lvl)
		running.Global.LogLevel = cfg.Global.LogLevel
	}
	publishConfigLocked(cfg)
	lastReceipt.Restart = restartRequiredLocked(cfg)
	for _, section := range lastReceipt.Restart {
		slog.Warn("configuration requires restart to take effect", "section", section)
	}
	slog.Info("configuration reload completed successfully")
	return nil
}

// Compare cold settings to the running process, not the last requested
// configuration. A later unrelated change must not erase pending restarts.
func restartRequiredLocked(cfg *core.Config) []string {
	sections := []string{}
	add := func(section string, changed bool) {
		if changed {
			sections = append(sections, section)
		}
	}
	api, liveAPI := cfg.Global.API, running.Global.API
	if len(api.AllowedOrigins) == 0 && len(liveAPI.AllowedOrigins) == 0 {
		api.AllowedOrigins, liveAPI.AllowedOrigins = nil, nil
	}
	add("global.api", !reflect.DeepEqual(api, liveAPI))
	add("global.engine", cfg.Global.Engine != running.Global.Engine)
	add("global.buffer", cfg.Global.Buffer != running.Global.Buffer)
	add("global.log-format", (cfg.Global.LogFormat == "json") != (running.Global.LogFormat == "json"))
	// Unspecified levels default to info at startup; only a named, valid
	// level changes the runtime during a reload.
	if _, ok := log.ParseLevel(cfg.Global.LogLevel); !ok {
		level, valid := log.ParseLevel(running.Global.LogLevel)
		add("global.log-level", valid && level != slog.LevelInfo)
	}
	add("rule-providers", (len(cfg.RuleProviders) != 0 || len(running.RuleProviders) != 0) && !reflect.DeepEqual(cfg.RuleProviders, running.RuleProviders))
	add("rule-groups", (len(cfg.RuleGroups) != 0 || len(running.RuleGroups) != 0) && !reflect.DeepEqual(cfg.RuleGroups, running.RuleGroups))
	node, liveNode := cfg.Node, running.Node
	if len(node.Subscribe) == 0 && len(liveNode.Subscribe) == 0 {
		node.Subscribe, liveNode.Subscribe = nil, nil
	}
	add("node", !reflect.DeepEqual(node, liveNode))
	if _, ok := engine.(core.DerivedTagApplier); !ok {
		add("derived-tags", (len(cfg.DerivedTags) != 0 || len(running.DerivedTags) != 0) && !reflect.DeepEqual(cfg.DerivedTags, running.DerivedTags))
	}
	return sections
}
