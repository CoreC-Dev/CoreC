package route

import (
	"errors"
	"net/http"
	"strings"
)

// ConfigTransactions supplies version-bound snapshots and mutation results.
// An implementation checks the condition and returns the receipt under the
// same lock as the mutation. A separate read could report a different writer.
type ConfigTransactions interface {
	Snapshot(source bool) (text, env string, receipt ConfigReceipt, err error)
	Preview(payload string, condition IfMatch) (ConfigPreview, error)
	Reload(path, payload, remote string, condition IfMatch, allowEnvMaterialization bool) (ConfigReceipt, error)
	Patch(patch map[string]any, remote string, condition IfMatch) (ConfigReceipt, error)
	Restore(name, remote string, condition IfMatch) (ConfigReceipt, error)
	Persist(condition IfMatch) (ConfigReceipt, error)
}

// ConfigOps is wired by executor.Init. Standalone route users can also
// provide the individual callbacks without advertising these capabilities.
var ConfigOps ConfigTransactions

// ConfigReceipt contains only opaque revisions, outcomes and section names.
type ConfigReceipt struct {
	ETag, Apply, Persistence, Backup, BackupName string
	Restart                                      []string
}

// ConfigPreview describes the candidate without applying it.
type ConfigPreview struct {
	Warnings, Restart  []string
	EnvMaterialization bool
}

var (
	ErrEnvMaterialization    = errors.New("configuration loses environment references; review the source and explicitly allow replacement")
	ErrSourceUnavailable     = errors.New("cannot verify the unexpanded source of the active configuration")
	ErrConfigVersionRequired = errors.New("a single explicit If-Match version is required")
	ErrNoPendingSave         = errors.New("no failed save pending for this configuration")
	ErrConfigPersist         = errors.New("configuration not saved; check the active configuration path and permissions")
)

const configResponseHeaders = "ETag, X-Config-Capabilities, X-Config-Env, X-Config-Apply, X-Config-Persistence, X-Config-Backup, X-Config-Backup-Name, X-Config-Restart, " + backupDigestHeader

func (c ConfigReceipt) setHeaders(h http.Header) {
	if c.ETag != "" {
		h.Set("ETag", c.ETag)
	}
	if c.Apply == "" {
		return
	}
	h.Set("X-Config-Apply", c.Apply)
	h.Set("X-Config-Persistence", c.Persistence)
	h.Set("X-Config-Backup", c.Backup)
	if c.BackupName != "" {
		h.Set("X-Config-Backup-Name", c.BackupName)
	}
	restart := "none"
	if len(c.Restart) != 0 {
		restart = strings.Join(c.Restart, ", ")
	}
	h.Set("X-Config-Restart", restart)
}

// A conditional write must never fall through to an unconditional callback.
func unsupportedCondition(w http.ResponseWriter, r *http.Request) bool {
	if ConfigOps != nil || r.Header.Values("If-Match") == nil {
		return false
	}
	renderError(w, r, http.StatusNotImplemented, "conditional operation unavailable")
	return true
}

func persistConfigs(w http.ResponseWriter, r *http.Request) {
	if ConfigOps == nil {
		renderError(w, r, http.StatusNotImplemented, "config persistence retry unavailable")
		return
	}
	if r.ContentLength != 0 {
		renderError(w, r, http.StatusBadRequest, "persistence retry does not accept a request body")
		return
	}
	receipt, err := ConfigOps.Persist(r.Header.Values("If-Match"))
	switch {
	case err == nil:
		receipt.setHeaders(w.Header())
		renderNoContent(w)
	case errors.Is(err, ErrConfigVersionRequired):
		renderError(w, r, http.StatusPreconditionRequired, ErrConfigVersionRequired.Error())
	case errors.Is(err, ErrConfigChanged):
		renderError(w, r, http.StatusPreconditionFailed, ErrConfigChanged.Error())
	case errors.Is(err, ErrNoPendingSave):
		renderError(w, r, http.StatusConflict, ErrNoPendingSave.Error())
	case errors.Is(err, ErrConfigPersist):
		receipt.setHeaders(w.Header())
		renderError(w, r, http.StatusServiceUnavailable, ErrConfigPersist.Error())
	default:
		renderInternalError(w, r, err)
	}
}
