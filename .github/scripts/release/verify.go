package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"debug/buildinfo"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func readBundle(tag, dir string) (map[string][]byte, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	if len(entries) != len(targets)+1 {
		return nil, fmt.Errorf("expected %d archives and checksums.txt, got %d entries", len(targets), len(entries))
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			return nil, fmt.Errorf("not a regular file: %s", entry.Name())
		}
	}
	manifest, err := os.ReadFile(filepath.Join(dir, "checksums.txt"))
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSuffix(string(manifest), "\n"), "\n")
	if len(lines) != len(targets) {
		return nil, fmt.Errorf("expected %d checksum lines, got %d", len(targets), len(lines))
	}

	bundle := make(map[string][]byte)
	for _, name := range targets {
		archive := platform(name, tag).archive
		data, err := os.ReadFile(filepath.Join(dir, archive))
		if err != nil {
			return nil, err
		}
		if !slices.Contains(lines, fmt.Sprintf("%x  ./%s", sha256.Sum256(data), archive)) {
			return nil, fmt.Errorf("missing or incorrect checksum for %s", archive)
		}
		bundle[name] = data
	}
	return bundle, nil
}

func verify(tag, dir string) error {
	bundle, err := readBundle(tag, dir)
	if err != nil {
		return err
	}
	var linux []byte
	for _, name := range targets {
		t := platform(name, tag)
		binary, err := unpack(t, bundle[name])
		if err != nil {
			return fmt.Errorf("%s: %w", t.archive, err)
		}
		if err := checkBuild(t, binary); err != nil {
			return fmt.Errorf("%s: %w", t.archive, err)
		}
		if name == "linux-amd64" {
			linux = binary
		}
		log.Print("Verified ", t.archive)
	}
	return smoke(linux, tag[1:])
}

// Read only the three expected regular files. Never extract a path supplied by
// the archive. The smoke test writes just the verified Linux binary to disk.
func unpack(t target, data []byte) ([]byte, error) {
	files := map[string][]byte{t.binary: nil, "config.example.yaml": nil, "README.md": nil}
	add := func(name string, mode fs.FileMode, r io.Reader) error {
		if old, ok := files[name]; !ok || old != nil || !mode.IsRegular() {
			return fmt.Errorf("unexpected archive member: %q (%s)", name, mode)
		}
		if name == "corec" && mode&0o100 == 0 {
			return fmt.Errorf("%s is not executable", name)
		}
		body, err := io.ReadAll(r)
		if err != nil {
			return err
		}
		files[name] = body
		return nil
	}
	if t.goos == "windows" {
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return nil, err
		}
		for _, file := range zr.File {
			r, err := file.Open()
			if err != nil {
				return nil, err
			}
			err = add(file.Name, file.Mode(), r)
			r.Close()
			if err != nil {
				return nil, err
			}
		}
	} else {
		gz, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		tr := tar.NewReader(gz)
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, err
			}
			if err := add(h.Name, h.FileInfo().Mode(), tr); err != nil {
				return nil, err
			}
		}
		// tar EOF can precede the gzip footer; verify its CRC too.
		if _, err := io.Copy(io.Discard, gz); err != nil {
			return nil, err
		}
	}
	for name, body := range files {
		if len(body) == 0 {
			return nil, fmt.Errorf("missing or empty %s", name)
		}
	}
	return files[t.binary], nil
}

func checkBuild(t target, binary []byte) error {
	info, err := buildinfo.Read(bytes.NewReader(binary))
	if err != nil {
		return err
	}
	settings := make(map[string]string)
	for _, setting := range info.Settings {
		settings[setting.Key] = setting.Value
	}
	arm, _, _ := strings.Cut(settings["GOARM"], ",")
	if info.Path != "github.com/CoreC-Dev/CoreC/cmd/corec" || settings["CGO_ENABLED"] != "0" ||
		settings["GOOS"] != t.goos || settings["GOARCH"] != t.goarch || arm != t.goarm {
		return fmt.Errorf("unexpected build %s: GOOS=%s GOARCH=%s GOARM=%s CGO_ENABLED=%s",
			info.Path, settings["GOOS"], settings["GOARCH"], arm, settings["CGO_ENABLED"])
	}
	return nil
}
