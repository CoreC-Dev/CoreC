package route

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type reviewedTransactions struct {
	receiptTransactions
	content string
}

func (ops *reviewedTransactions) RestoreReviewed(name, remote string, active IfMatch, digest string) (ConfigReceipt, error) {
	if digest != BackupSHA256(ops.content) {
		return ConfigReceipt{}, ErrBackupChanged
	}
	return ops.Restore(name, remote, active)
}

func checkReviewedBackupPreview(t *testing.T, preview, raw, cors *httptest.ResponseRecorder, content string) string {
	t.Helper()
	if !strings.Contains(raw.Header().Get("X-Config-Capabilities"), "backup-sha256") {
		t.Fatal("missing backup capability")
	}
	digest := preview.Header().Get("X-Backup-SHA256")
	if preview.Code != 200 || preview.Body.String() != content || digest != fmt.Sprintf("%x", sha256.Sum256(preview.Body.Bytes())) || preview.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("preview: %d, %v", preview.Code, preview.Header())
	}
	if !strings.Contains(preview.Header().Get("Access-Control-Expose-Headers"), "X-Backup-SHA256") || !strings.Contains(cors.Header().Get("Access-Control-Allow-Headers"), "If-Backup-SHA256") {
		t.Fatal("missing CORS support for backup proof")
	}
	return digest
}

func TestReviewedBackupRestoreHTTP(t *testing.T) {
	oldOps, oldGet := ConfigOps, GetConfigBackupFunc
	t.Cleanup(func() { ConfigOps, GetConfigBackupFunc = oldOps, oldGet })
	ops := &reviewedTransactions{content: "# original\r\nglobal: {}\r\n"}
	ConfigOps = ops
	GetConfigBackupFunc = func(string) (string, error) { return ops.content, nil }
	h := router(t.Context(), "secret-123", nil, 0, false, false)
	request := func(method, path, active string, digests ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, http.NoBody)
		r.Header.Set("Authorization", "Bearer secret-123")
		if active != "" {
			r.Header.Set("If-Match", active)
		}
		for _, digest := range digests {
			r.Header.Add("If-Backup-SHA256", digest)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	const path = "/configs/backups/321.yaml"
	const restore = path + "/restore?reviewed=1"
	const active = `"base"`
	raw := request("GET", "/configs/raw?source=1", "")
	preview := request("GET", path, "")
	cors := request("OPTIONS", restore, "")
	digest := checkReviewedBackupPreview(t, preview, raw, cors, ops.content)
	for _, invalid := range [][]string{nil, {""}, {"*"}, {"bad"}, {digest, digest}, {digest + ", " + digest}} {
		if w := request("POST", restore, active, invalid...); w.Code != 428 {
			t.Errorf("invalid backup proof %q: %d", invalid, w.Code)
		}
	}
	for _, invalid := range []string{"", "*", `W/"base"`, `"old", "base"`} {
		if w := request("POST", restore, invalid, digest); w.Code != 428 {
			t.Errorf("invalid active tag %q: %d", invalid, w.Code)
		}
	}
	if w := request("POST", restore, `"stale"`, digest); w.Code != 412 {
		t.Errorf("stale active: %d", w.Code)
	}
	ops.content = "# replaced\r\nglobal: {}\r\n"
	for _, endpoint := range []string{restore, path + "/restore"} {
		if w := request("POST", endpoint, active, digest); w.Code != 412 || w.Header().Get("ETag") != "" || w.Header().Get("X-Backup-SHA256") != "" {
			t.Errorf("stale backup: %d, %v", w.Code, w.Header())
		}
	}
	fresh := request("GET", path, "").Header().Get("X-Backup-SHA256")
	if w := request("POST", restore, active, fresh); w.Code != 204 || w.Header().Get("ETag") != `"next"` || w.Header().Get("X-Backup-SHA256") != fresh {
		t.Fatalf("fresh review: %d, %v", w.Code, w.Header())
	}
	ConfigOps = receiptTransactions{}
	if w := request("GET", path, ""); w.Header().Get("X-Backup-SHA256") != "" {
		t.Fatal("legacy provider advertised a reviewed restore")
	}
	if w := request("POST", restore, active, fresh); w.Code != 501 {
		t.Errorf("fell through to legacy restore: %d", w.Code)
	}
	if w := request("POST", path+"/restore", active); w.Code != 204 {
		t.Errorf("legacy restore: %d", w.Code)
	}
}
