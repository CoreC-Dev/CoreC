package route

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

type receiptTransactions struct{}

func (receiptTransactions) Snapshot(source bool) (text, env string, receipt ConfigReceipt, err error) {
	if !source {
		return "expanded", "references", ConfigReceipt{ETag: `"base"`}, nil
	}
	return "${SECRET}", "references", ConfigReceipt{ETag: `"base"`}, nil
}

func (receiptTransactions) Preview(_ string, match IfMatch) (ConfigPreview, error) {
	if !match.Matches(`"base"`) {
		return ConfigPreview{}, ErrConfigChanged
	}
	return ConfigPreview{Restart: []string{"global.api"}, EnvMaterialization: true, Warnings: []string{"control plane unavailable"}}, nil
}

func testWriteReceipt(match IfMatch) (ConfigReceipt, error) {
	if !match.Matches(`"base"`) {
		return ConfigReceipt{}, ErrConfigChanged
	}
	return ConfigReceipt{ETag: `"next"`, Apply: "applied", Persistence: "failed", Backup: "created", BackupName: "123.yaml", Restart: []string{"global.api", "global.engine"}}, nil
}

func (receiptTransactions) Reload(_, _, _ string, match IfMatch, allow bool) (ConfigReceipt, error) {
	if !allow {
		return ConfigReceipt{}, ErrEnvMaterialization
	}
	return testWriteReceipt(match)
}

func (receiptTransactions) Patch(_ map[string]any, _ string, match IfMatch) (ConfigReceipt, error) {
	r, err := testWriteReceipt(match)
	r.Apply, r.Persistence, r.Backup, r.BackupName, r.Restart = "runtime-only", "runtime-only", "skipped", "", nil
	return r, err
}

func (receiptTransactions) Restore(name, remote string, match IfMatch) (ConfigReceipt, error) {
	if name != "321.yaml" || remote == "" {
		return ConfigReceipt{}, ErrInvalidBackupName
	}
	return testWriteReceipt(match)
}

func (receiptTransactions) Persist(match IfMatch) (ConfigReceipt, error) {
	if len(match) != 1 {
		return ConfigReceipt{}, ErrConfigVersionRequired
	}
	r := ConfigReceipt{ETag: match[0], Apply: "not-applied", Persistence: "saved", Backup: "not-needed"}
	switch match[0] {
	case `"duplicate"`:
		return ConfigReceipt{}, ErrNoPendingSave
	case `"stale"`:
		return ConfigReceipt{}, ErrConfigChanged
	case `"failure"`:
		r.Persistence = "failed"
		return r, fmt.Errorf("/sensitive/path: %w", ErrConfigPersist)
	default:
		return r, nil
	}
}

func configRequest(t *testing.T) func(method, path, body, tag string) *httptest.ResponseRecorder {
	t.Helper()
	old := ConfigOps
	ConfigOps = receiptTransactions{}
	t.Cleanup(func() { ConfigOps = old })
	h := router(t.Context(), "secret-123", nil, 0, false, false)
	return func(method, path, body, tag string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer secret-123")
		if tag != "" {
			req.Header.Set("If-Match", tag)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
}

func TestConfigSourceAndPreflightHTTP(t *testing.T) {
	request := configRequest(t)
	w := request("GET", "/configs/raw?source=1", "", "")
	h := w.Header()
	if w.Code != 200 || w.Body.String() != "${SECRET}" || h.Get("Cache-Control") != "no-store" || h.Get("ETag") != `"base"` || h.Get("X-Config-Env") != "references" {
		t.Fatalf("unexpected source response: %d, %v", w.Code, h)
	}
	if raw := request("GET", "/configs/raw", "", ""); raw.Body.String() != "expanded" || raw.Header().Get("ETag") != h.Get("ETag") {
		t.Fatal("legacy raw response not bound to source version")
	}
	if h.Get("X-Config-Capabilities") != "conditional-restore, conditional-patch, persist-retry, env-source, receipts" {
		t.Fatalf("capabilities missing: %v", h)
	}
	exposed := strings.Split(h.Get("Access-Control-Expose-Headers"), ", ")
	for _, header := range []string{"ETag", "X-Config-Capabilities", "X-Config-Env", "X-Config-Apply", "X-Config-Backup", "X-Config-Backup-Name", "X-Config-Persistence", "X-Config-Restart"} {
		if !slices.Contains(exposed, header) {
			t.Errorf("%s not exposed", header)
		}
	}
	w = request("POST", "/configs/validate", `{"payload":"global: {}"}`, `"base"`)
	var result struct {
		Valid    bool     `json:"valid"`
		Env      bool     `json:"env_materialization"`
		Restart  []string `json:"restart_required"`
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != 200 || !result.Valid || !result.Env || len(result.Warnings) != 1 || !slices.Equal(result.Restart, []string{"global.api"}) {
		t.Fatalf("invalid preview %d, %+v, err=%v", w.Code, result, err)
	}
}

func TestConfigMutationReceiptsHTTP(t *testing.T) {
	request := configRequest(t)
	const payload = `{"payload":"global: {}","allow_env_materialization":true}`
	for _, tc := range []struct{ method, path, body string }{
		{"PUT", "/configs", payload},
		{"PATCH", "/configs", `{"log-level":"warn"}`},
		{"POST", "/configs/backups/321.yaml/restore", ""},
		{"POST", "/configs/validate", payload},
	} {
		if w := request(tc.method, tc.path, tc.body, `"stale"`); w.Code != 412 || w.Header().Get("ETag") != "" {
			t.Errorf("stale %s %s: %d, %v", tc.method, tc.path, w.Code, w.Header())
		}
		if tc.path == "/configs/validate" {
			continue
		}
		w := request(tc.method, tc.path, tc.body, `"old", "base"`)
		h := w.Header()
		if w.Code != 204 || w.Body.Len() != 0 || h.Get("ETag") != `"next"` {
			t.Fatalf("%s %s: %d, %v", tc.method, tc.path, w.Code, h)
		}
		if tc.method == "PATCH" {
			if h.Get("X-Config-Apply") != "runtime-only" || h.Get("X-Config-Restart") != "none" || h.Get("X-Config-Backup-Name") != "" {
				t.Fatalf("PATCH receipt: %v", h)
			}
		} else if h.Get("X-Config-Apply") != "applied" || h.Get("X-Config-Persistence") != "failed" || h.Get("X-Config-Backup") != "created" || h.Get("X-Config-Backup-Name") != "123.yaml" || h.Get("X-Config-Restart") != "global.api, global.engine" {
			t.Fatalf("mutation receipt: %v", h)
		}
	}
	if w := request("PUT", "/configs", `{"payload":"global: {}"}`, `"base"`); w.Code != 409 {
		t.Fatalf("lost env conflict: %d", w.Code)
	}
}

func TestConfigPersistHTTP(t *testing.T) {
	request := configRequest(t)
	const path = "/configs/persist"
	h := router(t.Context(), "secret-123", nil, 0, false, false)
	unauthorized := httptest.NewRecorder()
	h.ServeHTTP(unauthorized, httptest.NewRequest("POST", path, http.NoBody))
	if unauthorized.Code != 401 {
		t.Fatalf("no auth: %d", unauthorized.Code)
	}
	for _, tc := range []struct {
		tag, body string
		status    int
	}{
		{"", "", 428}, {`"stale"`, "", 412}, {`"duplicate"`, "", 409}, {`"new"`, `{"payload":"global: {}"}`, 400}, {`"failure"`, "", 503}, {`"new"`, "", 204},
	} {
		w := request("POST", path, tc.body, tc.tag)
		if w.Code != tc.status || strings.Contains(w.Body.String(), "sensitive") {
			t.Fatalf("persist %s: %d, %s", tc.tag, w.Code, w.Body)
		}
		if tc.status == 204 || tc.status == 503 {
			hdr := w.Header()
			if hdr.Get("ETag") != tc.tag || hdr.Get("X-Config-Apply") != "not-applied" {
				t.Fatalf("retry receipt: %v", hdr)
			}
			if tc.status == 204 && (hdr.Get("X-Config-Persistence") != "saved" || w.Body.Len() != 0) {
				t.Fatalf("retry success: %v", hdr)
			}
			if tc.status == 503 && hdr.Get("X-Config-Persistence") != "failed" {
				t.Fatalf("retry error: %v", hdr)
			}
		}
	}
}

func TestConfigConditionalLegacyFailsClosed(t *testing.T) {
	request := configRequest(t)
	ConfigOps = nil
	oldPatch, oldRestore := PatchFunc, RestoreConfigBackupFunc
	t.Cleanup(func() { PatchFunc, RestoreConfigBackupFunc = oldPatch, oldRestore })
	PatchFunc = func(map[string]any, string) error { t.Fatal("unconditional PATCH called"); return nil }
	RestoreConfigBackupFunc = func(string) error { t.Fatal("unconditional restore called"); return nil }
	if w := request("PATCH", "/configs", "{}", `"base"`); w.Code != 501 {
		t.Errorf("PATCH: %d", w.Code)
	}
	if w := request("POST", "/configs/backups/321.yaml/restore", "", `"base"`); w.Code != 501 {
		t.Errorf("restore: %d", w.Code)
	}
}
