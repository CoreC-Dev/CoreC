package main

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func put(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestBundle(t *testing.T) {
	const tag = "v1.2.3"
	// The public filenames are independent of how the builder derives them.
	archives := []string{
		"corec-v1.2.3-linux-amd64.tar.gz", "corec-v1.2.3-linux-arm64.tar.gz", "corec-v1.2.3-linux-arm-arm7.tar.gz",
		"corec-v1.2.3-darwin-amd64.tar.gz", "corec-v1.2.3-darwin-arm64.tar.gz",
		"corec-v1.2.3-windows-amd64.zip", "corec-v1.2.3-windows-arm64.zip",
	}
	dir := t.TempDir()
	var lines []string
	for _, name := range archives {
		put(t, dir, name, name)
		lines = append(lines, fmt.Sprintf("%x  ./%s\n", sha256.Sum256([]byte(name)), name))
	}
	manifest := strings.Join(lines, "")
	put(t, dir, "checksums.txt", manifest)
	if _, err := readBundle(tag, dir); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{manifest + lines[0], strings.Join(lines[1:], ""), strings.Replace(manifest, lines[0], lines[1], 1)} {
		put(t, dir, "checksums.txt", invalid)
		if _, err := readBundle(tag, dir); err == nil {
			t.Fatal("accepted incomplete or duplicate manifest")
		}
	}
	put(t, dir, "checksums.txt", manifest)
	put(t, dir, archives[0], "corrupt")
	if _, err := readBundle(tag, dir); err == nil {
		t.Fatal("accepted corrupt archive")
	}
	put(t, dir, archives[0], archives[0])
	put(t, dir, "surprise.zip", "extra")
	if _, err := readBundle(tag, dir); err == nil {
		t.Fatal("accepted extra asset")
	}
}

func TestArchiveLayout(t *testing.T) {
	for _, name := range []string{"linux-amd64", "windows-arm64"} {
		t.Run(name, func(t *testing.T) {
			stage := t.TempDir()
			target := platform(name, "v1.2.3")
			archive := filepath.Join(t.TempDir(), target.archive)
			check := func(valid bool) {
				t.Helper()
				if err := pack(stage, archive); err != nil {
					t.Fatal(err)
				}
				data, err := os.ReadFile(archive)
				if err != nil {
					t.Fatal(err)
				}
				binary, err := unpack(target, data)
				if (err == nil) != valid || valid && string(binary) != "binary" {
					t.Fatalf("valid=%t: got %q, %v", valid, binary, err)
				}
			}
			put(t, stage, "README.md", "readme")
			put(t, stage, "config.example.yaml", "config")
			check(false)
			binary := "corec"
			if name == "windows-arm64" {
				binary += ".exe"
			}
			put(t, stage, binary, "binary")
			check(true)
			put(t, stage, "legacy-binary", "old")
			check(false)
		})
	}
}

func TestProbe(t *testing.T) {
	responses := map[string]string{
		"/version":       `{"version":"1.2.3"}`,
		"/healthz/live":  `{"status":"alive"}`,
		"/healthz/ready": `{"status":"ready"}`,
		"/configs":       `{}`,
	}
	for _, broken := range []string{"", "/version", "/healthz/live", "/healthz/ready", "/configs"} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/configs" && (broken == "/configs" || r.Header.Get("Authorization") != "Bearer test"):
				w.WriteHeader(http.StatusUnauthorized)
			case r.URL.Path == broken:
				io.WriteString(w, `{"version":"dev","status":"not_ready"}`)
			default:
				io.WriteString(w, responses[r.URL.Path])
			}
		}))
		err := probe(t.Context(), server.Client(), server.URL, "test", "1.2.3")
		server.Close()
		if (err == nil) != (broken == "") {
			t.Fatalf("broken endpoint %q: %v", broken, err)
		}
	}
}
