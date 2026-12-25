package route

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReCreateServerStartupFailure(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	invalid := filepath.Join(t.TempDir(), "invalid.pem")
	if err := os.WriteFile(invalid, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}

	const addr = "127.0.0.1:0"
	for _, tt := range []struct {
		name string
		cfg  Config
		want string
	}{
		{"bind", Config{Addr: busy.Addr().String(), Secret: "secret"}, busy.Addr().String()},
		{"empty secret", Config{Addr: addr}, "api.secret"},
		{"cert only", Config{Addr: addr, Secret: "secret", TLSCert: invalid}, "api.tls-key"},
		{"key only", Config{Addr: addr, Secret: "secret", TLSKey: invalid}, "api.tls-cert"},
		{"invalid PEM", Config{Addr: addr, Secret: "secret", TLSCert: invalid, TLSKey: invalid}, "TLS"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			defer CloseServer()
			tt.cfg.RateLimitPerSec = 10
			tt.cfg.PprofAddr, tt.cfg.MetricsAddr = addr, addr
			err := ReCreateServerWithError(&tt.cfg)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("startup error = %v, want %q", err, tt.want)
			}
			if httpServer != nil || serverListener != nil || serverCancel != nil || serverAddr != "" || handlerPtr.Load() != nil {
				t.Error("failed startup left active API state")
			}
			if pprofServer != nil || metricsServer != nil {
				t.Error("failed startup started auxiliary servers")
			}
		})
	}
}

func TestReCreateServerHotSwapAndFailedRebind(t *testing.T) {
	cfg := &Config{Addr: "127.0.0.1:0", Secret: "first"}
	ReCreateServer(cfg)
	defer CloseServer()
	ln, server, handler := serverListener, httpServer, handlerPtr.Load()
	if ln == nil {
		t.Fatal("missing listener")
	}
	cfg.Secret = "second"
	if err := ReCreateServerWithError(cfg); err != nil {
		t.Fatal(err)
	}
	if serverListener != ln || httpServer != server || handlerPtr.Load() == handler {
		t.Fatal("same-address reload must replace only the handler")
	}

	handler = handlerPtr.Load()
	cfg.Addr = ln.Addr().String()
	var opErr *net.OpError
	if err := ReCreateServerWithError(cfg); !errors.As(err, &opErr) {
		t.Fatalf("expected bind error on occupied port, got %v", err)
	}
	if serverListener != ln || httpServer != server || handlerPtr.Load() != handler {
		t.Fatal("failed rebind replaced the active API")
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://" + ln.Addr().String() + "/version")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET /version after failed rebind: %s", resp.Status)
	}
}

func TestReCreateServerTLS(t *testing.T) {
	fixture := httptest.NewTLSServer(http.NotFoundHandler())
	defer fixture.Close()
	pair := fixture.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writePEM := func(name, kind string, der []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	cfg := &Config{
		Addr:    "127.0.0.1:0",
		Secret:  "test-secret",
		TLSCert: writePEM("cert.pem", "CERTIFICATE", pair.Certificate[0]),
		TLSKey:  writePEM("key.pem", "PRIVATE KEY", key),
	}
	if err := ReCreateServerWithError(cfg); err != nil {
		t.Fatal(err)
	}
	defer CloseServer()
	client := fixture.Client()
	client.Timeout = 3 * time.Second
	resp, err := client.Get("https://" + serverListener.Addr().String() + "/version")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("HTTPS GET /version: %s", resp.Status)
	}
}
