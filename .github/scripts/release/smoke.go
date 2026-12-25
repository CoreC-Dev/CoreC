package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

func smoke(binary []byte, version string) error {
	dir, err := os.MkdirTemp("", "corec-smoke-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "corec")
	if err := os.WriteFile(path, binary, 0o755); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cli := exec.CommandContext(ctx, path, "-version")
	cli.Dir = dir
	out, err := cli.Output()
	if err != nil {
		return fmt.Errorf("-version: %w", err)
	}
	if string(out) != version+"\n" {
		return fmt.Errorf("-version: got %q, want %q", out, version)
	}

	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	addr := listener.Addr().String()
	if err := listener.Close(); err != nil {
		return err
	}
	// An isolated API-only config cannot start any drivers or transports.
	config := "global:\n  api:\n    listen: " + addr + "\n    secret: ${COREC_API_SECRET}\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(config), 0o600); err != nil {
		return err
	}
	secret := rand.Text()
	server := exec.CommandContext(ctx, path, "-c", "config.yaml")
	server.Dir = dir
	server.Env = []string{"COREC_API_SECRET=" + secret}
	server.Stdout, server.Stderr = os.Stderr, os.Stderr
	if err := server.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = server.Wait()
		close(done)
	}()
	defer func() { cancel(); <-done }()

	client := &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	defer client.CloseIdleConnections()
	for {
		select {
		case <-done:
			return fmt.Errorf("server exited before probes completed: %v", waitErr)
		case <-time.After(100 * time.Millisecond):
		}
		err := probe(ctx, client, "http://"+addr, secret, version)
		if errors.Is(err, syscall.ECONNREFUSED) {
			continue
		}
		if err != nil {
			return err
		}
		break
	}
	if err := server.Process.Signal(syscall.SIGTERM); err != nil {
		return err
	}
	<-done
	if waitErr != nil {
		return fmt.Errorf("shutdown failed: %w", waitErr)
	}
	log.Print("Linux amd64 CLI, API and health probes passed: ", version)
	return nil
}

func probe(ctx context.Context, client *http.Client, base, secret, version string) error {
	for _, p := range []struct{ path, field, want string }{
		{"/version", "version", version},
		{"/healthz/live", "status", "alive"},
		{"/healthz/ready", "status", "ready"},
		{"/configs", "", ""}, // a fresh per-run secret identifies the new instance
	} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+p.path, http.NoBody)
		if err != nil {
			return err
		}
		if p.path == "/configs" {
			req.Header.Set("Authorization", "Bearer "+secret)
		}
		res, err := client.Do(req)
		if err != nil {
			return err
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil {
			return err
		}
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("%s: %s", p.path, res.Status)
		}
		var response map[string]any
		if err := json.Unmarshal(body, &response); err != nil {
			return fmt.Errorf("%s: %w", p.path, err)
		}
		if p.field != "" && response[p.field] != p.want {
			return fmt.Errorf("%s: got %s=%v, want %s", p.path, p.field, response[p.field], p.want)
		}
	}
	return nil
}
