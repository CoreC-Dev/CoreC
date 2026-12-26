package executor

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/CoreC-Dev/CoreC/config"
	"github.com/CoreC-Dev/CoreC/core"
	"github.com/CoreC-Dev/CoreC/hub/route"
)

const envConfig = `# keep authored YAML
global:
  log-level: info
  api:
    listen: 127.0.0.1:9090
    secret: prefix-${COREC_SECRET}
`

func TestConfigSourceRoundTripAndMaterializationGuard(t *testing.T) {
	const secret = "test-credential"
	t.Setenv("COREC_SECRET", secret)
	eng := &mockEngineForExecutor{}
	path, base := setupTransactions(t, eng, envConfig)
	ops := route.ConfigOps
	raw := checkExpandedConfigGuard(t, secret, base, eng)
	patch, err := ops.Patch(map[string]any{"log-level": "debug"}, "", base)
	if err != nil {
		t.Fatal(err)
	}
	source, env, got, err := ops.Snapshot(true)
	if err != nil || env != "references" || got.ETag != patch.ETag || strings.Contains(source, secret) || !strings.Contains(source, "prefix-${COREC_SECRET}") || !strings.Contains(source, "log-level: debug") {
		t.Fatalf("patched source missing reference or revision: %+v, %v", got, err)
	}
	requireConfigText(t, path, envConfig)
	saved, err := ops.Reload("", source, "", route.IfMatch{got.ETag}, false)
	if err != nil || saved.Persistence != "saved" || len(saved.Restart) != 0 {
		t.Fatalf("source round trip: %+v, %v", saved, err)
	}
	requireConfigText(t, path, source)
	approved, err := ops.Reload("", raw, "", route.IfMatch{saved.ETag}, true)
	if err != nil || approved.Persistence != "saved" {
		t.Fatalf("explicit replacement: %+v, %v", approved, err)
	}
	requireConfigText(t, path, raw)
	if _, err := ops.Restore(saved.BackupName, "", route.IfMatch{approved.ETag}); err != nil {
		t.Fatal(err)
	}
	requireConfigText(t, path, envConfig)
}

func checkExpandedConfigGuard(t *testing.T, secret string, base route.IfMatch, eng *mockEngineForExecutor) string {
	t.Helper()
	ops := route.ConfigOps
	raw, env, r, err := ops.Snapshot(false)
	if err != nil || !strings.Contains(raw, secret) || env != "references" || r.ETag != base[0] {
		t.Fatalf("legacy raw snapshot: env=%s, receipt=%+v, err=%v", env, r, err)
	}
	preview, err := ops.Preview(raw, base)
	if err != nil || !preview.EnvMaterialization {
		t.Fatalf("materialization not detected: %+v, %v", preview, err)
	}
	if _, err := ops.Reload("", raw+"\n# ${COREC_SECRET}\n", "", base, false); !errors.Is(err, route.ErrEnvMaterialization) || eng.suspended {
		t.Fatalf("expanded PUT not blocked before apply: %v", err)
	}
	if backups, err := ListConfigBackups(); err != nil || len(backups) != 0 {
		t.Fatal("rejected write created backup")
	}
	return raw
}

func TestConfigSourceOverriddenRefsAndUnknownSource(t *testing.T) {
	t.Setenv("COREC_LOG", "warn")
	path, base := setupTransactions(t, &mockEngineForExecutor{}, "global:\n  log-level: ${COREC_LOG}\n")
	ops := route.ConfigOps
	patch, err := ops.Patch(map[string]any{"log-level": "error"}, "", base)
	if err != nil {
		t.Fatal(err)
	}
	source, _, _, err := ops.Snapshot(true)
	if err != nil || !strings.Contains(source, "log-level: error") {
		t.Fatalf("runtime override missing: %v", err)
	}
	if _, err := ops.Reload("", source, "", route.IfMatch{patch.ETag}, false); !errors.Is(err, route.ErrEnvMaterialization) {
		t.Fatalf("silently committed runtime override: %v", err)
	}
	Init(&mockEngineForExecutor{}, &core.Config{}, path)
	if text, env, _, err := ops.Snapshot(true); !errors.Is(err, route.ErrSourceUnavailable) || env != "unknown" || text != "" {
		t.Fatalf("unverified source disclosed: %v, %s", err, env)
	}
	if _, err := ops.Reload("", baseSource, "", nil, false); !errors.Is(err, route.ErrEnvMaterialization) {
		t.Fatalf("unsafe fallback to expanded YAML: %v", err)
	}
}

func TestConfigDeletePreservesOtherEnvReferences(t *testing.T) {
	t.Setenv("COREC_SECRET", "test-credential")
	t.Setenv("COREC_NAME", "remove")
	path, _ := setupTransactions(t, &mockEngineForExecutor{}, envConfig+`transports:
  - name: ${COREC_NAME}
    type: mqtt
    settings:
      broker: tcp://localhost:1883
  - name: keep
    type: mqtt
    settings:
      broker: tcp://localhost:1884
      password: ${COREC_SECRET}
`)
	if err := RemoveTransportByName("remove", ""); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || strings.Count(string(data), "${COREC_SECRET}") != 2 || strings.Contains(string(data), "test-credential") || strings.Contains(string(data), "${COREC_NAME}") {
		t.Fatalf("delete changed remaining environment references: %v", err)
	}
}

func TestConfigPreviewAndRestartTrackRunningSettings(t *testing.T) {
	t.Setenv("COREC_SECRET", "test-credential")
	eng := &mockEngineForExecutor{}
	_, base := setupTransactions(t, eng, envConfig)
	ops := route.ConfigOps
	hot := strings.Replace(envConfig, "info", "debug", 1)
	preview, err := ops.Preview(hot, base)
	if err != nil || len(preview.Restart) != 0 || preview.EnvMaterialization || eng.suspended {
		t.Fatalf("log-only preview: %+v, %v", preview, err)
	}
	preview, err = ops.Preview(baseSource, base)
	if err != nil || !slices.Equal(preview.Restart, []string{"global.api"}) || !strings.Contains(strings.Join(preview.Warnings, " "), "global.api.listen") || eng.suspended {
		t.Fatalf("missing API removal warning: %+v, %v", preview, err)
	}
	changed := hot + "  engine:\n    workers: 2\n  log-format: json\n"
	want := []string{"global.engine", "global.log-format"}
	r, err := ops.Reload("", changed, "", base, false)
	if err != nil || !slices.Equal(r.Restart, want) {
		t.Fatalf("reload: %+v, %v", r, err)
	}
	r, err = ops.Patch(map[string]any{"log-level": "warn"}, "", route.IfMatch{r.ETag})
	if err != nil || !slices.Equal(r.Restart, want) {
		t.Fatalf("pending restarts lost: %+v, %v", r, err)
	}
	preview, err = ops.Preview(changed, route.IfMatch{r.ETag})
	if err != nil || !slices.Equal(preview.Restart, want) {
		t.Fatalf("wrong baseline: %+v, %v", preview, err)
	}
	r, err = ops.Reload("", hot, "", route.IfMatch{r.ETag}, false)
	if err != nil || len(r.Restart) != 0 {
		t.Fatalf("revert: %+v, %v", r, err)
	}
}

func TestConfigDisableStaleThresholdRoundTrip(t *testing.T) {
	_, base := setupTransactions(t, &patchableEngine{}, baseSource+"  engine:\n    stale-threshold: 10s\n")
	if _, err := route.ConfigOps.Patch(map[string]any{"stale-threshold": "0s"}, "", base); err != nil {
		t.Fatal(err)
	}
	for _, source := range []bool{true, false} {
		text, _, _, err := route.ConfigOps.Snapshot(source)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := config.Parse([]byte(text)); err != nil {
			t.Fatalf("cannot reuse patched config (source=%t): %v", source, err)
		}
	}
}
