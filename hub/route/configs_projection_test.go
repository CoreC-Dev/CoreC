package route

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/CoreC-Dev/CoreC/core"
)

// projectionConfig builds a configuration whose secrets live at every level the
// projection has to handle: a typed field, a driver setting, a nested driver
// setting, a transport auth block, and a rule transform.
func projectionConfig() *core.Config {
	return &core.Config{
		Global: core.GlobalConfig{
			LogLevel: "info",
			API:      core.APIConfig{Listen: "0.0.0.0:9090", Secret: "api-secret-value"},
		},
		Drivers: []core.DriverConfig{{
			Name: "plc-1",
			Type: "modbus",
			Settings: map[string]any{
				"address":  "192.168.1.10:502",
				"password": "driver-password-value",
				"nested": map[string]any{
					"apiKey":  "nested-key-value",
					"timeout": 5,
				},
			},
			Tags: []core.TagConfig{{Name: "temp", Address: "40001", Type: "float32", Protect: "read-only"}},
		}},
		Transports: []core.TransportConfig{{
			Name: "mqtt-1",
			Type: "mqtt",
			Settings: map[string]any{
				"broker": "ssl://broker:8883",
				"auth":   map[string]any{"username": "operator", "password": "mqtt-password-value"},
			},
		}},
		Rules: []core.RuleConfig{{
			Name:      "r1",
			Match:     "tag == 'temp'",
			Action:    "forward",
			Transform: &core.TransformConfig{Expression: "value * 2", TagRename: "temp_scaled"},
		}},
	}
}

func withProjectionAuth(t *testing.T) *httptest.Server {
	t.Helper()
	GetConfigFunc = projectionConfig
	t.Cleanup(func() { GetConfigFunc = nil })
	return httptest.NewServer(router(context.Background(), "secret-123", nil, 0, false, false))
}

func TestGetConfigProjectionRedactsSecrets(t *testing.T) {
	ts := withProjectionAuth(t)
	defer ts.Close()

	// Unauthenticated requests must be rejected: the projection sits in the
	// same authenticated group as the rest of /configs.
	resp, err := http.Get(ts.URL + "/configs/projection")
	if err != nil {
		t.Fatalf("GET /configs/projection: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no-auth projection: got %d, want 401", resp.StatusCode)
	}

	body := getAuthedBody(t, ts, "/configs/projection")
	assertNoSecrets(t, body)

	var proj configProjection
	if err := json.Unmarshal([]byte(body), &proj); err != nil {
		t.Fatalf("decode projection: %v", err)
	}
	if proj.SchemaVersion != configProjectionSchemaVersion {
		t.Errorf("schema_version: got %q, want %q", proj.SchemaVersion, configProjectionSchemaVersion)
	}
	if !strings.HasPrefix(proj.ConfigDigest, "sha256:") {
		t.Errorf("config_digest: got %q, want sha256: prefix", proj.ConfigDigest)
	}
	if proj.Global == nil || !proj.Global.API.SecretSet {
		t.Fatalf("global.api.secret_set: got %+v, want true", proj.Global)
	}

	assertRedacted(t, proj.Redacted, []string{
		"global.api.secret",
		"drivers[plc-1].settings.password",
		"drivers[plc-1].settings.nested.apiKey",
		"transports[mqtt-1].settings.auth",
	})

	// Non-secret structure must survive, or the projection cannot be used to
	// reason about the installation.
	if len(proj.Drivers) != 1 || len(proj.Drivers[0].Tags) != 1 {
		t.Fatalf("drivers projection: %+v", proj.Drivers)
	}
	if got := proj.Drivers[0].Settings["address"]; got != "192.168.1.10:502" {
		t.Errorf("driver address: got %v", got)
	}
	nested, ok := proj.Drivers[0].Settings["nested"].(map[string]any)
	if !ok {
		t.Fatalf("nested settings: %T", proj.Drivers[0].Settings["nested"])
	}
	if nested["timeout"] != float64(5) {
		t.Errorf("nested timeout: got %v", nested["timeout"])
	}
	if got := proj.Transports[0].Settings["broker"]; got != "ssl://broker:8883" {
		t.Errorf("transport broker: got %v", got)
	}
	if proj.Rules[0].Transform == nil {
		t.Fatalf("rule transform missing")
	}
	if got := proj.Rules[0].Transform.Expression; got != "value * 2" {
		t.Errorf("rule transform expression: got %q", got)
	}
	if got := proj.Rules[0].Transform.TagRename; got != "temp_scaled" {
		t.Errorf("rule transform tag_rename: got %q", got)
	}
}

func TestGetConfigProjectionScopeAndName(t *testing.T) {
	ts := withProjectionAuth(t)
	defer ts.Close()

	body := getAuthedBody(t, ts, "/configs/projection?scope=drivers&name=plc-1")
	var proj configProjection
	if err := json.Unmarshal([]byte(body), &proj); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if proj.Global != nil || proj.Transports != nil || proj.Rules != nil {
		t.Errorf("scope=drivers returned other sections: %+v", proj)
	}
	if len(proj.Drivers) != 1 || proj.Drivers[0].Name != "plc-1" {
		t.Errorf("drivers: %+v", proj.Drivers)
	}

	body = getAuthedBody(t, ts, "/configs/projection?scope=drivers&name=missing")
	var empty configProjection
	if err := json.Unmarshal([]byte(body), &empty); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(empty.Drivers) != 0 {
		t.Errorf("unknown name returned drivers: %+v", empty.Drivers)
	}
}

func TestGetConfigProjectionRejectsUnknownScope(t *testing.T) {
	ts := withProjectionAuth(t)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/configs/projection?scope=everything", http.NoBody)
	req.Header.Set("Authorization", "Bearer secret-123")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("unknown scope: got %d, want 400", resp.StatusCode)
	}
}

func TestGetConfigProjectionWithoutConfig(t *testing.T) {
	GetConfigFunc = nil
	defer func() { GetConfigFunc = nil }()
	ts := httptest.NewServer(router(context.Background(), "secret-123", nil, 0, false, false))
	defer ts.Close()

	body, status := getAuthed(t, ts, "/configs/projection")
	if status != http.StatusServiceUnavailable {
		t.Fatalf("no config: got %d (%s), want 503", status, body)
	}
}

func TestConfigProjectionDigest(t *testing.T) {
	a, err := buildConfigProjection(projectionConfig(), "all", "")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	b, err := buildConfigProjection(projectionConfig(), "all", "")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	if a.ConfigDigest != b.ConfigDigest {
		t.Errorf("digest not stable: %q vs %q", a.ConfigDigest, b.ConfigDigest)
	}

	changed := projectionConfig()
	changed.Global.API.Secret = "rotated-secret"
	c, err := buildConfigProjection(changed, "all", "")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	if c.ConfigDigest == a.ConfigDigest {
		t.Error("digest does not change when a secret rotates")
	}
}

func getAuthedBody(t *testing.T, ts *httptest.Server, path string) string {
	t.Helper()
	body, status := getAuthed(t, ts, path)
	if status != http.StatusOK {
		t.Fatalf("GET %s: got %d (%s)", path, status, body)
	}
	return body
}

func getAuthed(t *testing.T, ts *httptest.Server, path string) (body string, status int) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+path, http.NoBody)
	req.Header.Set("Authorization", "Bearer secret-123")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data), resp.StatusCode
}

func assertNoSecrets(t *testing.T, body string) {
	t.Helper()
	for _, secret := range []string{
		"api-secret-value",
		"driver-password-value",
		"nested-key-value",
		"mqtt-password-value",
	} {
		if strings.Contains(body, secret) {
			t.Errorf("projection leaked secret %q", secret)
		}
	}
}

func assertRedacted(t *testing.T, got, want []string) {
	t.Helper()
	for _, path := range want {
		if !projectionContains(got, path) {
			t.Errorf("redacted missing %q; got %v", path, got)
		}
	}
}

func projectionContains(list []string, want string) bool {
	return slices.Contains(list, want)
}
