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
	mux          sync.Mutex
	engine       core.Engine
	currentCfg   *core.Config
	configPath   string
	running      core.Config
	activeSource configSource
	lastReceipt  route.ConfigReceipt
)

// transactions implements route.ConfigTransactions over the shared executor.
type transactions struct{}

// publishConfigLocked assigns an opaque revision even across restarts and
// identical reloads. Tags disclose nothing about the plaintext credentials.
func publishConfigLocked(cfg *core.Config) {
	currentCfg = cfg
	lastReceipt = route.ConfigReceipt{}
	if cfg != nil {
		lastReceipt.ETag = `"` + rand.Text() + `"`
	}
}

// Init initializes the executor with the active engine, config, and file path.
func Init(e core.Engine, initialCfg *core.Config, path string) {
	mux.Lock()
	engine = e
	publishConfigLocked(initialCfg)
	configPath = path
	running = core.Config{}
	if initialCfg != nil {
		running = *initialCfg
	}
	activeSource = initialSource(initialCfg, path)
	mux.Unlock()

	route.ConfigOps = transactions{}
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

// Validate performs a dry-run validation of a config payload WITHOUT applying
// it. It parses the payload, THEN validates — producing a faithful prediction
// of whether Reload would accept the config. Used by POST /configs/validate so
// the Dashboard can surface errors before the operator commits a PUT /configs.
func Validate(payload string) (warnings []string, err error) {
	preview, err := (transactions{}).Preview(payload, nil)
	return preview.Warnings, err
}

func (transactions) Preview(payload string, condition route.IfMatch) (route.ConfigPreview, error) {
	mux.Lock()
	defer mux.Unlock()
	if !condition.Matches(lastReceipt.ETag) {
		return route.ConfigPreview{}, route.ErrConfigChanged
	}
	cfg, err := validatePayloadLocked(payload)
	if err != nil {
		return route.ConfigPreview{}, err
	}
	return route.ConfigPreview{
		Warnings:           config.IdleWarnings(cfg),
		Restart:            restartRequiredLocked(cfg),
		EnvMaterialization: activeSource.losesRefs(newSource(payload)),
	}, nil
}

func validatePayloadLocked(payload string) (*core.Config, error) {
	if payload == "" {
		return nil, fmt.Errorf("empty config payload")
	}
	cfg, parseErr := parseWithBasePath([]byte(payload), configPath)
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
	return cfg, nil
}

// RawConfigYAML returns the expanded configuration in plaintext, including
// secrets. The result does not carry a revision for conditional updates.
func RawConfigYAML() (string, error) {
	text, _, err := rawConfigSnapshot()
	return text, err
}

func rawConfigSnapshot() (text, etag string, err error) {
	text, _, receipt, err := (transactions{}).Snapshot(false)
	return text, receipt.ETag, err
}

func (transactions) Snapshot(source bool) (text, env string, receipt route.ConfigReceipt, err error) {
	mux.Lock()
	cfg, src, receipt := currentCfg, activeSource, lastReceipt
	mux.Unlock()
	if cfg == nil {
		return "", "unknown", route.ConfigReceipt{}, fmt.Errorf("no active configuration")
	}
	if source {
		if src.unknown {
			return "", "unknown", route.ConfigReceipt{}, route.ErrSourceUnavailable
		}
		if src.text != "" {
			return src.text, src.env(), receipt, nil
		}
	}
	data, err := yaml.Marshal(sourceProjection(cfg))
	if err != nil {
		return "", src.env(), route.ConfigReceipt{}, fmt.Errorf("failed to marshal config: %w", err)
	}
	return string(data), src.env(), receipt, nil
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
	receipt, err := (transactions{}).Reload(path, payload, remote, condition, false)
	return receipt.ETag, err
}

func (transactions) Reload(path, payload, remote string, condition route.IfMatch, allowEnvMaterialization bool) (route.ConfigReceipt, error) {
	mux.Lock()
	defer mux.Unlock()
	if !condition.Matches(lastReceipt.ETag) {
		return route.ConfigReceipt{}, route.ErrConfigChanged
	}
	if err := reloadLocked(path, payload, remote, allowEnvMaterialization); err != nil {
		return route.ConfigReceipt{}, err
	}
	return lastReceipt, nil
}

func reloadLocked(path, payload, remote string, allowEnvMaterialization bool) error {
	targetPath := configPath
	text := payload
	if payload == "" {
		var err error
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
		data, err := os.ReadFile(targetPath)
		if err != nil {
			return NewConfigError(fmt.Errorf("failed to read config file: %w", err))
		}
		text = string(data)
	}

	cfg, err := parseWithBasePath([]byte(text), targetPath)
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

	source := newSource(text)
	if payload != "" && !allowEnvMaterialization && activeSource.losesRefs(source) {
		return route.ErrEnvMaterialization
	}
	return commitLocked(cfg, source, targetPath, remote, reloadChangeKeys(path, payload), payload != "")
}

func commitLocked(cfg *core.Config, source configSource, targetPath, remote string, keys []string, persist bool) error {
	for _, w := range config.IdleWarnings(cfg) {
		slog.Warn(w)
	}

	if err := applyConfigLocked(cfg, false); err != nil {
		return err
	}
	configPath = targetPath
	activeSource = source
	lastReceipt.Apply = "applied"
	lastReceipt.Persistence = "loaded"
	lastReceipt.Backup = "skipped"

	recordConfigAudit(core.ConfigAuditEntry{
		At:     time.Now(),
		Action: "reload",
		Remote: remote,
		Keys:   keys,
	})
	if persist {
		persistLocked()
	}
	return nil
}

// supportedPatchKeys contains the runtime-only PATCH settings.
var supportedPatchKeys = map[string]bool{
	"log-level":       true,
	"log-format":      true,
	"stale-threshold": true,
}

// Patch applies runtime settings without changing the on-disk source.
func Patch(patch map[string]any) error {
	return PatchWithOrigin(patch, "")
}

// PatchWithOrigin is Patch with the mutation origin recorded in the
// config audit trail.
func PatchWithOrigin(patch map[string]any, remote string) error {
	_, err := (transactions{}).Patch(patch, remote, nil)
	return err
}

func (transactions) Patch(patch map[string]any, remote string, condition route.IfMatch) (route.ConfigReceipt, error) {
	mux.Lock()
	defer mux.Unlock()
	if !condition.Matches(lastReceipt.ETag) {
		return route.ConfigReceipt{}, route.ErrConfigChanged
	}
	if err := rejectUnknownPatchKeys(patch); err != nil {
		return route.ConfigReceipt{}, err
	}
	// Validate every key before changing any runtime setting or audit entry.
	p, err := preparePatch(patch)
	if err != nil {
		return route.ConfigReceipt{}, err
	}
	if len(p.keys) == 0 {
		return route.ConfigReceipt{ETag: lastReceipt.ETag, Apply: "not-applied", Persistence: "runtime-only", Backup: "skipped", Restart: lastReceipt.Restart}, nil
	}
	source, err := activeSource.patched(p)
	if err != nil {
		return route.ConfigReceipt{}, err
	}
	var next core.Config
	if currentCfg != nil {
		next = *currentCfg
	}
	if p.format != "" {
		log.Init(log.Level(), p.format)
		next.Global.LogFormat = p.format
		running.Global.LogFormat = p.format
	}
	if p.patcher != nil {
		p.patcher.SetStaleThreshold(p.threshold)
		next.Global.Engine.StaleThreshold = p.stale
		running.Global.Engine.StaleThreshold = p.stale
	}
	if p.level != "" {
		log.SetLevel(p.logLevel)
		next.Global.LogLevel = p.level
		running.Global.LogLevel = p.level
	}
	if currentCfg != nil {
		publishConfigLocked(&next)
		activeSource = source
		lastReceipt.Restart = restartRequiredLocked(&next)
	}
	lastReceipt.Apply = "runtime-only"
	lastReceipt.Persistence = "runtime-only"
	lastReceipt.Backup = "skipped"
	for _, key := range p.keys {
		recordConfigAudit(core.ConfigAuditEntry{At: time.Now(), Action: "patch", Remote: remote, Keys: []string{key}})
	}
	return lastReceipt, nil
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

type runtimePatch struct {
	keys                 []string
	format, stale, level string
	logLevel             slog.Level
	patcher              core.StaleThresholdPatcher
	threshold            time.Duration
}

func preparePatch(patch map[string]any) (runtimePatch, error) {
	var p runtimePatch
	for _, key := range []string{"log-format", "stale-threshold", "log-level"} {
		raw, exists := patch[key]
		if !exists {
			continue
		}
		value, ok := raw.(string)
		if !ok {
			return p, fmt.Errorf("%s must be a string, got %T", key, raw)
		}
		if value == "" && key != "stale-threshold" {
			continue
		}
		switch key {
		case "log-format":
			if value != "text" && value != "json" {
				return p, fmt.Errorf("invalid log-format %q (valid: text, json)", value)
			}
			p.format = value
		case "stale-threshold":
			if err := p.prepareThreshold(value); err != nil {
				return p, err
			}
		case "log-level":
			p.logLevel, ok = log.ParseLevel(value)
			if !ok {
				return p, fmt.Errorf("invalid log-level %q", value)
			}
			p.level = value
		}
		p.keys = append(p.keys, key)
	}
	return p, nil
}

func (p *runtimePatch) prepareThreshold(value string) error {
	if value == "" {
		return fmt.Errorf("stale-threshold cannot be empty; use \"0\" to disable")
	}
	d, err := time.ParseDuration(value)
	if err != nil {
		return fmt.Errorf("invalid stale-threshold %q: %w", value, err)
	}
	if d < 0 {
		return fmt.Errorf("stale-threshold must be non-negative")
	}
	patcher, ok := engine.(core.StaleThresholdPatcher)
	if !ok || patcher == nil {
		return fmt.Errorf("stale-threshold patching not supported by this engine")
	}
	p.patcher, p.threshold = patcher, d
	// Config YAML represents disabled by omission, not a zero duration.
	if d > 0 {
		p.stale = value
	}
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

func removeNamedDriver(cfg *core.Config, name string) int {
	for i := range cfg.Drivers {
		if cfg.Drivers[i].Name == name {
			cfg.Drivers = append(cfg.Drivers[:i], cfg.Drivers[i+1:]...)
			return i
		}
	}
	return -1
}

func removeNamedTransport(cfg *core.Config, name string) int {
	for i := range cfg.Transports {
		if cfg.Transports[i].Name == name {
			cfg.Transports = append(cfg.Transports[:i], cfg.Transports[i+1:]...)
			return i
		}
	}
	return -1
}

func removeNamedRule(cfg *core.Config, name string) int {
	for i := range cfg.Rules {
		if cfg.Rules[i].Name == name {
			cfg.Rules = append(cfg.Rules[:i], cfg.Rules[i+1:]...)
			return i
		}
	}
	return -1
}

// removeResource is the shared body of the resource-level DELETE helpers:
// snapshot the active config, drop the named entry, and run the same
// validate → apply → persist chain as PUT /configs (including rollback on
// failure, the pre-change backup snapshot, and the audit entry). Returns
// os.ErrNotExist-style error when the name is missing (the route maps
// it to 404).
func removeResource(kind, name, remote string, drop func(*core.Config, string) int) error {
	mux.Lock()
	defer mux.Unlock()
	snapshot := cloneForMutation(currentCfg)
	if snapshot == nil {
		return fmt.Errorf("no active configuration")
	}
	index := drop(snapshot, name)
	if index < 0 {
		return ErrResourceNotFound
	}
	payload, err := activeSource.withoutResource(kind+"s", index, snapshot)
	if err != nil {
		return err
	}
	// Only the selected entry was removed from unexpanded source. Array
	// indices of subsequent references can therefore change safely.
	if err := reloadLocked("", string(payload), remote, true); err != nil {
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
	return removeResource("driver", name, remote, removeNamedDriver)
}

// RemoveTransportByName removes one transport through the full reload chain.
func RemoveTransportByName(name, remote string) error {
	return removeResource("transport", name, remote, removeNamedTransport)
}

// RemoveRuleByName removes one rule through the full reload chain.
func RemoveRuleByName(name, remote string) error {
	return removeResource("rule", name, remote, removeNamedRule)
}
