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
	Path    string `json:"path"`
	Payload string `json:"payload"`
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

// getConfigsRaw handles GET /configs/raw. It returns the FULL active
// configuration as YAML text with all values in plaintext, including secrets
// (api.secret, mqtt/http/driver passwords, webhook-secrets, auth headers).
//
// Unlike GET /configs (a names-only summary with secret-set boolean), this
// exposes the complete config so the Dashboard's Config Center can populate
// its YAML editor with the server's real configuration. The endpoint is
// authenticated (behind the same Bearer-token middleware as all /configs/*
// routes), so only operators with the API secret can retrieve it.
//
// Content-Type is application/yaml because the payload is a YAML document the
// frontend feeds directly into a Monaco YAML editor.
func getConfigsRaw(w http.ResponseWriter, r *http.Request) {
	if GetRawConfigFunc == nil {
		renderInternalError(w, r, fmt.Errorf("raw config endpoint not wired"))
		return
	}
	yamlText, etag, err := GetRawConfigFunc()
	if err != nil {
		slog.Error("failed to produce raw config",
			"method", r.Method,
			"path", r.URL.Path,
			"remote", r.RemoteAddr,
			"error", err)
		renderInternalError(w, r, err)
		return
	}
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if _, err := io.WriteString(w, yamlText); err != nil {
		slog.Error("failed to write raw config response", "error", err)
	}
}

// validateConfigs handles POST /configs/validate. It performs a dry-run
// validation of the submitted config payload WITHOUT applying it, so the
// Dashboard can surface parse/validation errors before the operator commits a
// PUT /configs.
//
// Request body: {"payload": "<yaml string>"} (same shape as PUT /configs).
// Response: 200 {"valid": true} on success, or 400 {"valid": false, "error":
// "<message>"} on validation failure.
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
	if ValidateFunc == nil {
		renderInternalError(w, r, fmt.Errorf("validate endpoint not wired"))
		return
	}
	warnings, vErr := ValidateFunc(req.Payload)
	if vErr != nil {
		slog.Info("config validate failed",
			"method", r.Method,
			"path", r.URL.Path,
			"remote", r.RemoteAddr,
			"error", vErr)
		render(w, r, http.StatusBadRequest, map[string]any{
			"valid":    false,
			"error":    vErr.Error(),
			"warnings": warnings,
		})
		return
	}
	slog.Info("config validate ok",
		"method", r.Method,
		"path", r.URL.Path,
		"remote", r.RemoteAddr)
	render(w, r, http.StatusOK, map[string]any{
		"valid":    true,
		"warnings": warnings,
	})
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

	if ReloadFunc == nil {
		renderInternalError(w, r, fmt.Errorf("config reload endpoint not wired"))
		return
	}
	etag, err := ReloadFunc(req.Path, req.Payload, r.RemoteAddr, r.Header.Values("If-Match"))
	if err != nil {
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
	w.Header().Set("ETag", etag)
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

	if PatchFunc == nil {
		renderInternalError(w, r, fmt.Errorf("config patch endpoint not wired"))
		return
	}
	if err := PatchFunc(req, r.RemoteAddr); err != nil {
		slog.Error("config patch failed",
			"method", r.Method,
			"path", r.URL.Path,
			"remote", r.RemoteAddr,
			"error", err)
		renderError(w, r, http.StatusBadRequest, err.Error())
		return
	}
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
