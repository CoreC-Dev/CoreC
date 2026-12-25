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
// COREC_DELIVERY_FIXTURES=/tmp/delivery go test ./e2e -run '^TestE2E_OutageReplay$' -count=1
func exportDeliveryFixtures(t *testing.T, eng core.Engine, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// ReCreateServer binds its own listener and takes an address, not a socket.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	route.SetEngine(eng)
	defer route.SetEngine(nil)
	secret := rand.Text()
	route.ReCreateServer(&route.Config{Addr: addr, Secret: secret, PprofDisabled: true})
	defer route.CloseServer()
	client := &http.Client{Timeout: 3 * time.Second}
	for _, fixture := range []struct{ path, file string }{
		{"/transports", "transports.json"},
		{"/stats", "stats.json"},
		{"/diagnostics/snapshot?include=transport_status", "diagnostics.json"},
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+fixture.path, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+secret)
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != http.StatusOK || !json.Valid(data) {
			t.Fatalf("GET %s: status=%s err=%v body=%s", fixture.path, res.Status, err, data)
		}
		if err := os.WriteFile(filepath.Join(dir, fixture.file), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
