package e2e

import (
	"crypto/rand"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
	"github.com/CoreC-Dev/CoreC/hub/route"
)

// exportDeliveryFixtures saves the authenticated HTTP responses verbatim.
func exportDeliveryFixtures(t *testing.T, eng core.Engine, dir string) {
	t.Helper()
	api := startAPIListener(t, eng)
	defer api.close(t)
	for _, fixture := range []struct{ path, file string }{
		{"/transports", "transports.json"},
		{"/stats", "stats.json"},
		{"/diagnostics/snapshot?transport=primary", "diagnostics.json"},
		{"/diagnostics/snapshot?include=transport_status", "diagnostics-instance.json"},
	} {
		writeFixture(t, dir, fixture.file, api.get(t, fixture.path))
	}
}

func writeFixture(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

type fixtureAPI struct {
	addr, secret string
}

func startAPIListener(t *testing.T, eng core.Engine) fixtureAPI {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	api := fixtureAPI{addr: ln.Addr().String(), secret: rand.Text()}
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	route.SetEngine(eng)
	if err := route.ReCreateServerWithError(&route.Config{
		Addr:          api.addr,
		Secret:        api.secret,
		PprofDisabled: true,
	}); err != nil {
		route.SetEngine(nil)
		t.Fatal(err)
	}
	return api
}

func (api fixtureAPI) close(t *testing.T) {
	t.Helper()
	if err := route.CloseServer(); err != nil {
		t.Errorf("close API: %v", err)
	}
	route.SetEngine(nil)
}

func (api fixtureAPI) get(t *testing.T, path string) []byte {
	t.Helper()
	client := &http.Client{Timeout: 3 * time.Second}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+api.addr+path, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+api.secret)
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != http.StatusOK || !json.Valid(data) {
		t.Fatalf("GET %s: status=%s err=%v body=%s", path, res.Status, err, data)
	}
	return data
}
