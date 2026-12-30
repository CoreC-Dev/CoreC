package main

import (
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Run in-process so we can also detect logging setup on non-starting paths.
func runCLI(t *testing.T, wantCode int, args ...string) (stdout, stderr string) {
	t.Helper()
	oldArgs, flags, out, errOut, logger := os.Args, flag.CommandLine, os.Stdout, os.Stderr, slog.Default()
	defer func() {
		os.Args, flag.CommandLine, os.Stdout, os.Stderr = oldArgs, flags, out, errOut
		slog.SetDefault(logger)
	}()
	dir := t.TempDir()
	capture := func(name string) *os.File {
		f, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		return f
	}
	os.Stdout, os.Stderr = capture("stdout"), capture("stderr")
	os.Args = append([]string{"corec"}, args...)
	resetFlags()
	code := runWithTimeout(t, 5*time.Second)
	stdout, stderr = readText(t, os.Stdout.Name()), readText(t, os.Stderr.Name())
	if code != wantCode {
		t.Fatalf("run(%v) = %d, want %d; stdout=%q stderr=%q", args, code, wantCode, stdout, stderr)
	}
	if slog.Default() != logger || strings.Contains(stdout+stderr, "IIoT Data Collection") || strings.Contains(stdout+stderr, "CoreC is running") {
		t.Fatal("unexpected startup on non-starting path")
	}
	return stdout, stderr
}

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestCheckIsReadOnly(t *testing.T) {
	// Binding the configured API would fail. Dialling the PLC would leave
	// a pending connection. Opening the buffer would create a directory.
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	dir := t.TempDir()
	path := filepath.Join(dir, "local.yaml")
	tags := filepath.Join(dir, "tags.yaml")
	buffer := filepath.Join(dir, "offline")
	const secret = "private-check-secret"
	t.Setenv("CHECK_SECRET", secret)
	content := fmt.Sprintf(`global:
  api:
    listen: %s
    secret: ${CHECK_SECRET}
  buffer:
    enabled: true
    path: '%s'
drivers:
  - name: local
    type: modbus-tcp
    settings: {host: 127.0.0.1, port: %d, slave-id: 1}
    tags-file: tags.yaml
`, listener.Addr(), buffer, listener.Addr().(*net.TCPAddr).Port)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	_, errOut := runCLI(t, 1, "-check", "-c", path)
	if !strings.Contains(errOut, "tags.yaml") || strings.Contains(errOut, "create a new config") {
		t.Fatalf("misleading missing tags-file recovery: %s", errOut)
	}
	const tag = "- {name: counter, address: '40003', type: uint16, protect: read-only}\n"
	if err := os.WriteFile(tags, []byte(tag), 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut := runCLI(t, 0, "-config", path, "-check")
	if !strings.Contains(out, "Configuration valid") || !strings.Contains(out, "not started") || !strings.Contains(errOut, "no transport configured") || strings.Contains(out+errOut, secret) {
		t.Fatalf("unexpected check output: %s / %s", out, errOut)
	}
	if readText(t, path) != content || readText(t, tags) != tag {
		t.Fatal("check rewrote the configuration or tags")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 2 {
		t.Fatalf("expected only the original config and tags: %v, %v", entries, err)
	}
	if err := listener.SetDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if conn, err := listener.Accept(); err == nil {
		_ = conn.Close()
		t.Fatal("check connected to a driver endpoint")
	} else if !os.IsTimeout(err) {
		t.Fatal(err)
	}
}

func TestCheckCompilesRulesWithoutStarting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rules.yaml")
	for _, tc := range []struct {
		match string
		code  int
	}{
		{`ALL && driver == "plc"`, 1},
		{`driver == "plc" && value > 50`, 0},
	} {
		content := fmt.Sprintf("rules:\n  - {name: filter, match: '%s', action: drop}\n", tc.match)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		out, errOut := runCLI(t, tc.code, "-check", "-c", path)
		if tc.code != 0 && (out != "" || !strings.Contains(errOut, "rule validation failed")) {
			t.Fatalf("invalid rule was not explained: %s / %s", out, errOut)
		}
	}
}

func TestMissingConfigRecoveryAndCheck(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, args := range [][]string{nil, {"-check"}, {"-check", "-c", "other.yaml"}} {
		out, errOut := runCLI(t, 1, args...)
		if out != "" || !strings.Contains(errOut, "-c <file>") || !strings.Contains(errOut, "127.0.0.1:9090") || !strings.Contains(errOut, "${COREC_API_SECRET}") || !strings.Contains(errOut, "-check -c config.yaml") {
			t.Fatalf("missing local recovery path: %s / %s", out, errOut)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("missing file must not create anything: %v, %v", entries, err)
	}
	if err := os.WriteFile("config.yaml", []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut := runCLI(t, 0, "-check")
	if !strings.Contains(out, "config.yaml") || !strings.Contains(errOut, "no data source") || !strings.Contains(errOut, "control plane") {
		t.Fatalf("missing idle check feedback: %s / %s", out, errOut)
	}
	runCLI(t, 2, "other.yaml", "-check") // a misplaced flag must never start the default config
	out, errOut = runCLI(t, 0, "-check", "-version", "-c", "missing.yaml")
	if out != version+"\n" || errOut != "" {
		t.Fatalf("version output changed: %q / %q", out, errOut)
	}
}

func TestCheckAndStartupRejectUnresolvedSecret(t *testing.T) {
	const sensitive = "private-prefix-not-for-output"
	t.Setenv("CHECK_PREFIX", sensitive)
	t.Setenv("CHECK_MISSING", "")
	if err := os.Unsetenv("CHECK_MISSING"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	const content = "global:\n  api:\n    listen: 127.0.0.1:0\n    secret: ${CHECK_PREFIX}-${CHECK_MISSING}\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-check", "-c", path}, {"-c", path}} {
		out, errOut := runCLI(t, 1, args...)
		if out != "" || !strings.Contains(errOut, "global.api.secret") || !strings.Contains(errOut, "CHECK_MISSING") || strings.Contains(errOut, sensitive) {
			t.Fatalf("expected only field and variable in failure: %q / %q", out, errOut)
		}
		if readText(t, path) != content {
			t.Fatal("failed validation rewrote configuration")
		}
	}
}
