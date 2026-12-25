package executor

import (
	"crypto/rand"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/CoreC-Dev/CoreC/config"
	"github.com/CoreC-Dev/CoreC/core"
	"github.com/CoreC-Dev/CoreC/hub/route"
	"github.com/CoreC-Dev/CoreC/log"
	"github.com/goccy/go-yaml"
)

var (
	mux        sync.Mutex
	engine     core.Engine
	currentCfg *core.Config
	configETag string
	configPath string
)

// publishConfigLocked assigns an opaque revision even across restarts and
// identical reloads. Tags disclose nothing about the plaintext credentials.
func publishConfigLocked(cfg *core.Config) {
	currentCfg = cfg
	configETag = ""
	if cfg != nil {
		configETag = `"` + rand.Text() + `"`
	}
}

// Init initializes the executor with the active engine, config, and file path.
func Init(e core.Engine, initialCfg *core.Config, path string) {
	mux.Lock()
	engine = e
	publishConfigLocked(initialCfg)
	configPath = path
	mux.Unlock()

	route.ReloadFunc = reloadIfMatch
	route.PatchFunc = PatchWithOrigin
	route.GetConfigFunc = CurrentConfig
	// Expose the raw config (GET /configs/raw) and the dry-run
	// validator (POST /configs/validate) to the route layer (executor →
	// route, never the reverse).
	route.GetRawConfigFunc = rawConfigSnapshot
	route.ValidateFunc = Validate
	// Server-side config backups (GET/POST /configs/backups,
	// GET /configs/backups/{name}, POST /configs/backups/{name}/restore):
	// same wiring pattern as above.
	route.ListConfigBackupsFunc = ListConfigBackups
	route.GetConfigBackupFunc = GetConfigBackup
	route.CreateConfigBackupFunc = CreateConfigBackup
	route.RestoreConfigBackupFunc = RestoreConfigBackup
	// Config change audit trail: GET /configs/audit.
	route.ConfigAuditFunc = ConfigAuditHistory
	// Resource-level DELETE endpoints.
	route.RemoveDriverFunc = RemoveDriverByName
	route.RemoveTransportFunc = RemoveTransportByName
	route.RemoveRuleFunc = RemoveRuleByName
	route.ClassifyResourceError = classifyResourceError
}

// CurrentConfig returns the current active configuration.
func CurrentConfig() *core.Config {
	mux.Lock()
	defer mux.Unlock()
	return currentCfg
}

// ParseWithPath parses configuration from a file path WITHOUT validating.
// The executor's Reload path calls this so it can validate after parsing.
func ParseWithPath(path string) (*core.Config, error) {
	return config.LoadNoValidate(path)
}

// ParseWithBytes parses configuration from YAML bytes WITHOUT validating.
// See ParseWithPath for why validation is deferred.
func ParseWithBytes(buf []byte) (*core.Config, error) {
	mux.Lock()
	p := configPath
	mux.Unlock()
	return parseWithBasePath(buf, p)
}

func parseWithBasePath(buf []byte, p string) (*core.Config, error) {
	baseDir := ""
	if p != "" {
		baseDir = filepath.Dir(p)
	}
	return config.ParseNoValidateWithBase(buf, baseDir)
}

// Validate performs a dry-run validation of a config payload WITHOUT applying
// it. It parses the payload, THEN validates — producing a faithful prediction
// of whether Reload would accept the config. Used by POST /configs/validate so
// the Dashboard can surface errors before the operator commits a PUT /configs.
func Validate(payload string) (warnings []string, err error) {
	if payload == "" {
		return nil, fmt.Errorf("empty config payload")
	}
	cfg, parseErr := ParseWithBytes([]byte(payload))
	if parseErr != nil {
		return nil, parseErr
	}
	if vErr := config.Validate(cfg); vErr != nil {
		return nil, fmt.Errorf("config validation failed: %w", vErr)
	}
	// config.Validate does not compile match expressions; the live engine
	// (optional RuleValidator role) compiles the same rule set ApplyConfig
	// would install, so "valid" here means the PUT will not fail at SetRules.
	if engine != nil {
		if v, ok := engine.(core.RuleValidator); ok {
			if rErr := v.ValidateRules(cfg); rErr != nil {
				return nil, fmt.Errorf("config validation failed: %w", rErr)
			}
		}
	}
	return config.IdleWarnings(cfg), nil
}

// RawConfigYAML returns the full active configuration as YAML text with all
// values in plaintext (no redaction). Used by GET /configs/raw so the
// Dashboard's Config Center can populate its editor with the server's real
// config, including secrets.
func RawConfigYAML() (string, error) {
	text, _, err := rawConfigSnapshot()
	return text, err
}

func rawConfigSnapshot() (text, etag string, err error) {
	mux.Lock()
	cfg, etag := currentCfg, configETag
	mux.Unlock()
	if cfg == nil {
		return "", "", fmt.Errorf("no active configuration")
	}
	data, err := yaml.Marshal(sourceProjection(cfg))
	if err != nil {
		return "", "", fmt.Errorf("failed to marshal config: %w", err)
	}
	return string(data), etag, nil
}

// resolveConfigPath validates and resolves a client-supplied config file path
// to prevent path traversal attacks. The requested path must resolve to a
// file inside the directory of the currently persisted config path. This
// prevents authenticated callers from reading arbitrary files such as
// ../../etc/passwd via the PUT /configs endpoint.
func resolveConfigPath(requested string) (string, error) {
	base := configPath // caller holds mux
	if base == "" {
		return "", fmt.Errorf("no base config path is set; cannot resolve relative path")
	}

	baseDir := filepath.Dir(filepath.Clean(base))
	absBaseDir, err := filepath.Abs(baseDir)
	if err != nil {
		return "", fmt.Errorf("failed to resolve base config directory: %w", err)
	}

	// Reject absolute paths — only allow paths relative to the config directory.
	if filepath.IsAbs(requested) {
		return "", fmt.Errorf("absolute config paths are not allowed")
	}

	cleaned := filepath.Clean(requested)
	// Reject any component that escapes the base directory.
	if strings.HasPrefix(cleaned, "..") || cleaned == ".." || strings.HasPrefix(cleaned, string(filepath.Separator)) {
		return "", fmt.Errorf("config path escapes the allowed directory: %s", requested)
	}

	full := filepath.Join(absBaseDir, cleaned)
	absFull, err := filepath.Abs(full)
	if err != nil {
		return "", fmt.Errorf("failed to resolve config path: %w", err)
	}

	// Final containment check: the resolved absolute path must be within absBaseDir.
	rel, err := filepath.Rel(absBaseDir, absFull)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("config path escapes the allowed directory: %s", requested)
	}

	return absFull, nil
}

// Reload executes a full configuration reload either from a file or payload string.
func Reload(path, payload string) error {
	return ReloadWithOrigin(path, payload, "")
}

// ReloadWithOrigin is Reload with the mutation origin recorded in the
// config audit trail: remote is the API caller's address.
func ReloadWithOrigin(path, payload, remote string) error {
	_, err := reloadIfMatch(path, payload, remote, nil)
	return err
}

// Keep the precondition, engine mutation, persistence and returned revision
// in the same critical section as PATCH and direct ApplyConfig calls.
func reloadIfMatch(path, payload, remote string, condition route.IfMatch) (string, error) {
	mux.Lock()
	defer mux.Unlock()
	if !condition.Matches(configETag) {
		return "", route.ErrConfigChanged
	}
	if err := reloadLocked(path, payload, remote); err != nil {
		return "", err
	}
	return configETag, nil
}

func reloadLocked(path, payload, remote string) error {
	targetPath := configPath
	var (
		cfg *core.Config
		err error
	)

	if payload != "" {
		cfg, err = parseWithBasePath([]byte(payload), configPath)
	} else {
		if path != "" {
			// Validate the client-supplied path to prevent traversal attacks.
			// Path rejections are client-fixable: the request's path field is
			// at fault and the message names it without internal details —
			// the route layer answers 400 with the reason instead of a
			// masked 500.
			targetPath, err = resolveConfigPath(path)
			if err != nil {
				return NewConfigError(fmt.Errorf("invalid config path: %w", err))
			}
		}
		if targetPath == "" {
			return NewConfigError(fmt.Errorf("no config path specified"))
		}
		cfg, err = ParseWithPath(targetPath)
	}

	if err != nil {
		// Parse failures are client-fixable (the payload is broken
		// YAML): mark them so the route can answer 400 with the reason
		// instead of a masked 500.
		return NewConfigError(fmt.Errorf("failed to parse config for reload: %w", err))
	}

	// Validate the parsed config.
	if err := config.Validate(cfg); err != nil {
		// Validation failures name the offending field/rule — safe
		// and actionable for the caller, unlike apply-stage errors
		// which may leak internal details and stay masked 500s.
		return NewConfigError(fmt.Errorf("config validation failed: %w", err))
	}

	// Surface non-blocking idle-mode warnings for the config being applied.
	// An empty/partial config is valid (dashboard-driven workflow); these
	// warnings let the operator see the core is running in idle mode.
	for _, w := range config.IdleWarnings(cfg) {
		slog.Warn(w)
	}

	if err := applyConfigLocked(cfg, false); err != nil {
		return err
	}
	configPath = targetPath

	// Audit the accepted change: the apply succeeded, so the
	// engine now runs this config; the persist below is best-effort.
	recordConfigAudit(core.ConfigAuditEntry{
		At:     time.Now(),
		Action: "reload",
		Remote: remote,
		Keys:   reloadChangeKeys(path, payload),
	})

	// Persist the config to disk so changes survive a restart. When the reload
	// came from a payload (dashboard PUT /configs), write it back to the active
	// config file. Skip silently if no configPath is set (empty-config startup
	// with no file to write to).
	if payload != "" {
		p := configPath
		if p != "" {
			// Auto-snapshot (server-side config backups): copy the current
			// on-disk config into the backup set immediately BEFORE it is
			// overwritten. Only runs when a file already exists (first
			// persist has nothing to back up) and is best-effort: a failed
			// snapshot logs a warning and never blocks the reload.
			snapshotExistingConfig(p)
			// 0o600: owner read/write only. The config file contains the API
			// secret and driver/transport credentials — world/group-readable
			// permissions would leak them to other users on the host.
			if err := os.WriteFile(p, []byte(payload), 0o600); err != nil {
				slog.Warn("config applied in memory but failed to persist to disk",
					"path", p, "error", err)
			} else {
				// os.WriteFile only applies perm on file creation; for an
				// existing file it truncates in place without changing mode.
				// Chmod explicitly so a previously world-readable config is
				// tightened to 0o600 and credentials are not leaked.
				if cerr := os.Chmod(p, 0o600); cerr != nil {
					slog.Warn("config persisted but failed to tighten file permissions",
						"path", p, "error", cerr)
				}
				slog.Info("config persisted to disk", "path", p)
			}
		}
	}

	return nil
}

// Patch updates selective runtime properties without full reload.
// supportedPatchKeys is the set of runtime settings that PATCH /configs
// can modify (log-level, log-format, stale-threshold —
// the three knobs operators legitimately flip while debugging without
// deserving a full config reload).
var supportedPatchKeys = map[string]bool{
	"log-level":       true,
	"log-format":      true,
	"stale-threshold": true,
}

func Patch(patch map[string]any) error {
	return PatchWithOrigin(patch, "")
}

// PatchWithOrigin is Patch with the mutation origin recorded in the
// config audit trail.
func PatchWithOrigin(patch map[string]any, remote string) error {
	mux.Lock()
	defer mux.Unlock()

	if err := rejectUnknownPatchKeys(patch); err != nil {
		return err
	}
	if raw, exists := patch["log-format"]; exists {
		if err := applyPatchLogFormat(raw, remote); err != nil {
			return err
		}
	}
	if raw, exists := patch["stale-threshold"]; exists {
		if err := applyPatchStaleThreshold(raw, remote); err != nil {
			return err
		}
	}
	if raw, exists := patch["log-level"]; exists {
		if err := applyPatchLogLevel(raw, remote); err != nil {
			return err
		}
	}
	return nil
}

// rejectUnknownPatchKeys keeps PATCH strictly typed: unknown keys fail
// instead of being silently ignored (a typo'd key would otherwise look
// applied while changing nothing).
func rejectUnknownPatchKeys(patch map[string]any) error {
	var unknown []string
	for k := range patch {
		if !supportedPatchKeys[k] {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		return fmt.Errorf("unsupported patch key(s): %v (supported: %v)", unknown, patchKeyList())
	}
	return nil
}

// patchKeyList renders the supported keys deterministically for error
// messages.
func patchKeyList() string {
	keys := make([]string, 0, len(supportedPatchKeys))
	for k := range supportedPatchKeys {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, ", ")
}

// applyPatchLogFormat switches the stdout rendering between text/json.
// Re-Init swaps the inner handler; the /logs event bus chain
// (logCh → source observable) persists, so WS subscribers are
// unaffected. "" keeps the current format (no-op).
func applyPatchLogFormat(raw any, remote string) error {
	format, ok := raw.(string)
	if !ok {
		return fmt.Errorf("log-format must be a string, got %T", raw)
	}
	switch format {
	case "", "text", "json":
	default:
		return fmt.Errorf("invalid log-format %q (valid: text, json)", format)
	}
	if format == "" {
		return nil
	}
	log.Init(log.Level(), format)
	if currentCfg != nil {
		next := *currentCfg
		next.Global.LogFormat = format
		publishConfigLocked(&next)
	}
	slog.Info("log format patched", "format", format)
	recordConfigAudit(core.ConfigAuditEntry{
		At:     time.Now(),
		Action: "patch",
		Remote: remote,
		Keys:   []string{"log-format"},
	})
	return nil
}

// applyPatchStaleThreshold pushes a runtime staleness threshold through
// the engine's optional role; /tags' is_stale annotation follows
// immediately. "0s" disables.
func applyPatchStaleThreshold(raw any, remote string) error {
	stStr, ok := raw.(string)
	if !ok {
		return fmt.Errorf("stale-threshold must be a duration string, got %T", raw)
	}
	if stStr == "" {
		return fmt.Errorf("stale-threshold cannot be empty; use \"0\" to disable")
	}
	d, err := time.ParseDuration(stStr)
	if err != nil {
		return fmt.Errorf("invalid stale-threshold %q: %w", stStr, err)
	}
	patcher, ok := engine.(core.StaleThresholdPatcher)
	if !ok || patcher == nil {
		return fmt.Errorf("stale-threshold patching not supported by this engine")
	}
	patcher.SetStaleThreshold(d)
	if currentCfg != nil {
		next := *currentCfg
		next.Global.Engine.StaleThreshold = stStr
		publishConfigLocked(&next)
	}
	recordConfigAudit(core.ConfigAuditEntry{
		At:     time.Now(),
		Action: "patch",
		Remote: remote,
		Keys:   []string{"stale-threshold"},
	})
	return nil
}

// applyPatchLogLevel sets the runtime log level and syncs currentCfg so
// GET /configs/raw reflects the patched value and a subsequent hot
// reload that does not touch log-level will not silently revert it.
// The on-disk config is untouched — a restart returns to the persisted
// level. Empty string is a no-op.
func applyPatchLogLevel(raw any, remote string) error {
	lvl, ok := raw.(string)
	if !ok {
		return fmt.Errorf("log-level must be a string, got %T", raw)
	}
	if lvl == "" {
		return nil
	}
	l, found := log.ParseLevel(lvl)
	if !found {
		return fmt.Errorf("invalid log-level %q", lvl)
	}
	log.SetLevel(l)
	if currentCfg != nil {
		next := *currentCfg
		next.Global.LogLevel = lvl
		publishConfigLocked(&next)
	}
	slog.Info("log level patched", "level", lvl)
	recordConfigAudit(core.ConfigAuditEntry{
		At:     time.Now(),
		Action: "patch",
		Remote: remote,
		Keys:   []string{"log-level"},
	})
	return nil
}

// reloadChangeKeys summarizes what a reload touched for the audit trail:
// "payload" (dashboard/editor PUT) or the config path it loaded from.
func reloadChangeKeys(path, payload string) []string {
	if payload != "" {
		return []string{"payload"}
	}
	if path != "" {
		return []string{"path:" + path}
	}
	return []string{"active-file"}
}

func removeNamedDriver(cfg *core.Config, name string) bool {
	for i := range cfg.Drivers {
		if cfg.Drivers[i].Name == name {
			cfg.Drivers = append(cfg.Drivers[:i], cfg.Drivers[i+1:]...)
			return true
		}
	}
	return false
}

func removeNamedTransport(cfg *core.Config, name string) bool {
	for i := range cfg.Transports {
		if cfg.Transports[i].Name == name {
			cfg.Transports = append(cfg.Transports[:i], cfg.Transports[i+1:]...)
			return true
		}
	}
	return false
}

func removeNamedRule(cfg *core.Config, name string) bool {
	for i := range cfg.Rules {
		if cfg.Rules[i].Name == name {
			cfg.Rules = append(cfg.Rules[:i], cfg.Rules[i+1:]...)
			return true
		}
	}
	return false
}

// removeResource is the shared body of the resource-level DELETE helpers:
// snapshot the active config, drop the named entry, and run the same
// validate → apply → persist chain as PUT /configs (including rollback on
// failure, the pre-change backup snapshot, and the audit entry). Returns
// os.ErrNotExist-style error when the name is missing (the route maps
// it to 404).
func removeResource(kind, name, remote string, drop func(*core.Config) bool) error {
	mux.Lock()
	defer mux.Unlock()
	snapshot := cloneForMutation(currentCfg)
	if snapshot == nil {
		return fmt.Errorf("no active configuration")
	}
	if !drop(snapshot) {
		return ErrResourceNotFound
	}
	payload, err := yaml.Marshal(sourceProjection(snapshot))
	if err != nil {
		return fmt.Errorf("failed to re-marshal config: %w", err)
	}
	if err := reloadLocked("", string(payload), remote); err != nil {
		return err
	}
	recordConfigAudit(core.ConfigAuditEntry{
		At:      time.Now(),
		Action:  "reload",
		Remote:  remote,
		Keys:    []string{"delete-" + kind + ":" + name},
		Details: kind + " " + name + " removed via resource endpoint",
	})
	return nil
}

// ErrResourceNotFound reports a DELETE on a name the active config does
// not carry (stale client state).
var ErrResourceNotFound = fmt.Errorf("resource not found")

// RemoveDriverByName removes one driver through the full reload chain.
func RemoveDriverByName(name, remote string) error {
	return removeResource("driver", name, remote, func(cfg *core.Config) bool {
		return removeNamedDriver(cfg, name)
	})
}

// RemoveTransportByName removes one transport through the full reload chain.
func RemoveTransportByName(name, remote string) error {
	return removeResource("transport", name, remote, func(cfg *core.Config) bool {
		return removeNamedTransport(cfg, name)
	})
}

// RemoveRuleByName removes one rule through the full reload chain.
func RemoveRuleByName(name, remote string) error {
	return removeResource("rule", name, remote, func(cfg *core.Config) bool {
		return removeNamedRule(cfg, name)
	})
}
