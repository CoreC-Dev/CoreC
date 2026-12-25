// Package main builds and checks the same release archives locally and on CI.
// Run from the repo root:
//
//	go run ./.github/scripts/release build vX.Y.Z DIR [TARGET]
//	(cd DIR && sha256sum ./*.tar.gz ./*.zip > checksums.txt)
//	go run ./.github/scripts/release verify vX.Y.Z DIR
package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"errors"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// The suffix is part of the public download URL, including linux-arm-arm7.
var targets = []string{
	"linux-amd64", "linux-arm64", "linux-arm-arm7",
	"darwin-amd64", "darwin-arm64", "windows-amd64", "windows-arm64",
}

var tagPattern = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

type target struct {
	goos, goarch, goarm string
	binary, archive     string
}

func platform(name, tag string) target {
	goos, rest, _ := strings.Cut(name, "-")
	arch, arm, _ := strings.Cut(rest, "-arm")
	t := target{goos: goos, goarch: arch, goarm: arm, binary: "corec"}
	t.archive = "corec-" + tag + "-" + name
	if goos == "windows" {
		t.binary += ".exe"
		t.archive += ".zip"
	} else {
		t.archive += ".tar.gz"
	}
	return t
}

func main() {
	log.SetFlags(0)
	args := os.Args[1:]
	if len(args) < 3 || !tagPattern.MatchString(args[1]) {
		log.Fatal("usage: release build vX.Y.Z DIR [TARGET] | release verify vX.Y.Z DIR")
	}
	tag, dir := args[1], args[2]
	switch {
	case args[0] == "build" && len(args) <= 4:
		selected := targets
		if len(args) == 4 {
			if !slices.Contains(targets, args[3]) {
				log.Fatal("unknown target: ", args[3])
			}
			selected = args[3:]
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			log.Fatal(err)
		}
		for _, name := range selected {
			t := platform(name, tag)
			log.Print("Building ", t.archive)
			if err := build(t, tag[1:], dir); err != nil {
				log.Fatal(err)
			}
		}
	case args[0] == "verify" && len(args) == 3:
		if err := verify(tag, dir); err != nil {
			log.Fatal(err)
		}
	default:
		log.Fatal("unexpected arguments: ", args)
	}
}

func build(t target, version, dir string) error {
	stage, err := os.MkdirTemp("", "corec-build-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)

	flags := "-s -w -X main.version=" + version + " -X github.com/CoreC-Dev/CoreC/hub/route.Version=" + version
	cmd := exec.Command("go", "build", "-mod=readonly", "-ldflags", flags, "-o", filepath.Join(stage, t.binary), "./cmd/corec")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+t.goos, "GOARCH="+t.goarch, "GOARM="+t.goarm)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return err
	}
	for _, name := range []string{"config.example.yaml", "README.md"} {
		data, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(stage, name), data, 0o644); err != nil {
			return err
		}
	}
	return pack(stage, filepath.Join(dir, t.archive))
}

func pack(stage, path string) error {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	if strings.HasSuffix(path, ".zip") {
		w := zip.NewWriter(file)
		return errors.Join(w.AddFS(os.DirFS(stage)), w.Close(), file.Close())
	}
	gz := gzip.NewWriter(file)
	w := tar.NewWriter(gz)
	return errors.Join(w.AddFS(os.DirFS(stage)), w.Close(), gz.Close(), file.Close())
}
