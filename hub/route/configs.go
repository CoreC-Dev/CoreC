package route

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/CoreC-Dev/CoreC/core"
)

// IfMatch preserves the distinction between an absent condition and an empty header.
type IfMatch []string

// Matches uses strong comparison against the executor's quoted, comma-free tag.
// An empty current tag means there is no active configuration.
func (h IfMatch) Matches(current string) bool {
	if h == nil {
		return true
	}
	if current == "" {
		return false
	}
	if len(h) == 1 && strings.TrimSpace(h[0]) == "*" {
		return true
	}
	for _, line := range h {
		for tag := range strings.SplitSeq(line, ",") {
			if strings.TrimSpace(tag) == current {
				return true
			}
		}
	}
	return false
}

var ErrConfigChanged = errors.New("configuration changed; reload and review the diff before applying")

type putConfigRequest struct {
	Path                    string `json:"path"`
	Payload                 string `json:"payload"`
	AllowEnvMaterialization bool   `json:"allow_env_materialization"`
}

// ConfigAuditFunc serves GET /configs/audit (wired by the executor to
// avoid an import cycle — same pattern as ReloadFunc/GetConfigFunc).
var ConfigAuditFunc func() []core.ConfigAuditEntry

// configOverview is a safe, secret-redacted summary of the active configuration
// returned by GET /configs.
type configOverview struct {
	Global     globalOverview `json:"global"`
	Drivers    []entrySummary `json:"drivers"`
	Transports []entrySummary `json:"transports"`
	Rules      []entrySummary `json:"rules"`
}

type globalOverview struct {
	LogLevel string      `json:"log-level"`
	API      apiOverview `json:"api"`
}

type apiOverview struct {
	Listen string `json:"listen"`
	Secret bool   `json:"secret-set"` // true if a secret is configured (value never exposed)
}

type entrySummary struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Action   string `json:"action,omitempty"`
	Priority int    `json:"priority,omitempty"`
}

func getConfigs(w http.ResponseWriter, r *http.Request) {
	if GetConfigFunc != nil {
		cfg := GetConfigFunc()
		if cfg != nil {
			overview := buildConfigOverview(cfg)
			render(w, r, http.StatusOK, overview)
			return
		}
	}
	// Fallback: no config available — return 503 Service Unavailable so the
	// client can distinguish "server running but no config loaded" from a
	// successful response with an empty config.
	render(w, r, http.StatusServiceUnavailable, map[string]any{"error": "no active configuration"})
}

// GET /configs/raw returns expanded YAML by default; ?source=1 asks for
// the version-bound editor document with environment references intact.
// Both can contain literal credentials and require the same authentication.
func getConfigsRaw(w http.ResponseWriter, r *http.Request) {
	var yamlText string
	var receipt ConfigReceipt
	var err error
	switch {
	case ConfigOps != nil:
		var env string
		yamlText, env, receipt, err = ConfigOps.Snapshot(r.URL.Query().Get("source") == "1")
		capabilities := "conditional-restore, conditional-patch, persist-retry, env-source, receipts"
		if _, ok := ConfigOps.(reviewedBackupRestorer); ok {
			capabilities += ", backup-sha256"
		}
		w.Header().Set("X-Config-Capabilities", capabilities)
		w.Header().Set("X-Config-Env", env)
	case GetRawConfigFunc != nil:
		yamlText, receipt.ETag, err = GetRawConfigFunc()
	default:
		renderInternalError(w, r, fmt.Errorf("raw config endpoint not wired"))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if errors.Is(err, ErrSourceUnavailable) {
		renderError(w, r, http.StatusConflict, ErrSourceUnavailable.Error())
		return
	}
	if err != nil {
		slog.Error("failed to produce raw config",
			"method", r.Method,
			"path", r.URL.Path,
			"remote", r.RemoteAddr,
			"error", err)
		renderInternalError(w, r, err)
		return
	}
	receipt.setHeaders(w.Header())
	w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if _, err := io.WriteString(w, yamlText); err != nil {
		slog.Error("failed to write raw config response", "error", err)
	}
}

// validateConfigs previews a candidate against the requested base revision
// without applying it. Validation errors are caller-fixable; stale versions
// must be reviewed against the current configuration before resubmission.
func validateConfigs(w http.ResponseWriter, r *http.Request) {
	var req putConfigRequest
	if err := json.NewDecoder(limitedBody(r).Body).Decode(&req); err != nil {
		slog.Info("config validate rejected",
			"method", r.Method,
			"path", r.URL.Path,
			"remote", r.RemoteAddr,
			"error", err)
		renderError(w, r, http.StatusBadRequest, err.Error())
		return
	}
	if unsupportedCondition(w, r) {
		return
	}
	var preview ConfigPreview
	var vErr error
	switch {
	case ConfigOps != nil:
		preview, vErr = ConfigOps.Preview(req.Payload, r.Header.Values("If-Match"))
	case ValidateFunc != nil:
		preview.Warnings, vErr = ValidateFunc(req.Payload)
	default:
		renderInternalError(w, r, fmt.Errorf("validate endpoint not wired"))
		return
	}
	if errors.Is(vErr, ErrConfigChanged) {
		renderError(w, r, http.StatusPreconditionFailed, ErrConfigChanged.Error())
		return
	}
	if vErr != nil {
		slog.Info("config validate failed",
			"method", r.Method,
			"path", r.URL.Path,
			"remote", r.RemoteAddr,
			"error", vErr)
		render(w, r, http.StatusBadRequest, map[string]any{
			"valid":    false,
			"error":    vErr.Error(),
			"warnings": preview.Warnings,
		})
		return
	}
	slog.Info("config validate ok",
		"method", r.Method,
		"path", r.URL.Path,
		"remote", r.RemoteAddr)
	result := map[string]any{"valid": true, "warnings": preview.Warnings}
	if ConfigOps != nil {
		result["restart_required"] = preview.Restart
		result["env_materialization"] = preview.EnvMaterialization
	}
	render(w, r, http.StatusOK, result)
}

func buildConfigOverview(cfg *core.Config) configOverview {
	overview := configOverview{
		Global: globalOverview{
			LogLevel: cfg.Global.LogLevel,
			API: apiOverview{
				Listen: cfg.Global.API.Listen,
				Secret: cfg.Global.API.Secret != "",
			},
		},
	}
	for i := range cfg.Drivers {
		overview.Drivers = append(overview.Drivers, entrySummary{Name: cfg.Drivers[i].Name, Type: cfg.Drivers[i].Type})
	}
	for i := range cfg.Transports {
		overview.Transports = append(overview.Transports, entrySummary{Name: cfg.Transports[i].Name, Type: cfg.Transports[i].Type})
	}
	for i := range cfg.Rules {
		overview.Rules = append(overview.Rules, entrySummary{Name: cfg.Rules[i].Name, Type: cfg.Rules[i].Match, Action: cfg.Rules[i].Action, Priority: cfg.Rules[i].Priority})
	}
	return overview
}

// clientFixableConfigError is the marker interface the executor's
// ConfigError implements (parse/validation failures). The route cannot
// import the executor package (executor imports route for wiring), so
// the classification is duck-typed: when the reload error says the
// CALLER's payload is at fault, answer 400 with the actual reason.
// Apply-stage failures do not implement this and keep the masked 500.
type clientFixableConfigError interface {
	ClientFixable() bool
}

func updateConfigs(w http.ResponseWriter, r *http.Request) {
	var req putConfigRequest
	if err := json.NewDecoder(limitedBody(r).Body).Decode(&req); err != nil {
		slog.Info("config update rejected",
			"method", r.Method,
			"path", r.URL.Path,
			"remote", r.RemoteAddr,
			"error", err)
		renderError(w, r, http.StatusBadRequest, err.Error())
		return
	}

	var receipt ConfigReceipt
	var err error
	condition := r.Header.Values("If-Match")
	switch {
	case ConfigOps != nil:
		receipt, err = ConfigOps.Reload(req.Path, req.Payload, r.RemoteAddr, condition, req.AllowEnvMaterialization)
	case ReloadFunc != nil:
		receipt.ETag, err = ReloadFunc(req.Path, req.Payload, r.RemoteAddr, condition)
	default:
		renderInternalError(w, r, fmt.Errorf("config reload endpoint not wired"))
		return
	}
	if err != nil {
		if errors.Is(err, ErrEnvMaterialization) {
			renderError(w, r, http.StatusConflict, ErrEnvMaterialization.Error())
			return
		}
		if errors.Is(err, ErrConfigChanged) {
			renderError(w, r, http.StatusPreconditionFailed, ErrConfigChanged.Error())
			return
		}
		// Config parse/validation failures are the caller's to fix:
		// surface the reason verbatim with a 400. The messages name
		// configuration fields (driver/rule/tag names, type lists) and
		// never contain credentials or internal addresses.
		if cfe, ok := err.(clientFixableConfigError); ok && cfe.ClientFixable() {
			slog.Info("config update rejected: invalid config",
				"method", r.Method,
				"path", r.URL.Path,
				"config_path", req.Path,
				"remote", r.RemoteAddr,
				"error", err)
			renderError(w, r, http.StatusBadRequest, err.Error())
			return
		}
		slog.Error("config update failed",
			"method", r.Method,
			"path", r.URL.Path,
			"config_path", req.Path,
			"remote", r.RemoteAddr,
			"error", err)
		renderInternalError(w, r, err)
		return
	}
	receipt.setHeaders(w.Header())
	slog.Info("config updated",
		"method", r.Method,
		"action", "reload",
		"path", r.URL.Path,
		"config_path", req.Path,
		"remote", r.RemoteAddr)
	renderNoContent(w)
}

func patchConfigs(w http.ResponseWriter, r *http.Request) {
	var req map[string]any
	if err := json.NewDecoder(limitedBody(r).Body).Decode(&req); err != nil {
		slog.Info("config patch rejected",
			"method", r.Method,
			"path", r.URL.Path,
			"remote", r.RemoteAddr,
			"error", err)
		renderError(w, r, http.StatusBadRequest, err.Error())
		return
	}

	if unsupportedCondition(w, r) {
		return
	}
	var receipt ConfigReceipt
	var err error
	switch {
	case ConfigOps != nil:
		receipt, err = ConfigOps.Patch(req, r.RemoteAddr, r.Header.Values("If-Match"))
	case PatchFunc != nil:
		err = PatchFunc(req, r.RemoteAddr)
	default:
		renderInternalError(w, r, fmt.Errorf("config patch endpoint not wired"))
		return
	}
	if errors.Is(err, ErrConfigChanged) {
		renderError(w, r, http.StatusPreconditionFailed, ErrConfigChanged.Error())
		return
	}
	if err != nil {
		slog.Error("config patch failed",
			"method", r.Method,
			"path", r.URL.Path,
			"remote", r.RemoteAddr,
			"error", err)
		renderError(w, r, http.StatusBadRequest, err.Error())
		return
	}
	receipt.setHeaders(w.Header())
	slog.Info("config patched",
		"method", r.Method,
		"action", "patch",
		"path", r.URL.Path,
		"remote", r.RemoteAddr,
		"keys", len(req))
	renderNoContent(w)
}

// getConfigAudit serves GET /configs/audit: the bounded, newest-first
// trail of successful configuration mutations. Engines/executors
// without the wiring answer 501.
func getConfigAudit(w http.ResponseWriter, r *http.Request) {
	if ConfigAuditFunc == nil {
		renderError(w, r, http.StatusNotImplemented, "config audit not supported by this engine")
		return
	}
	entries := ConfigAuditFunc()
	render(w, r, http.StatusOK, map[string]any{
		"changes": entries,
		"count":   len(entries),
	})
}
