package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CoreC-Dev/CoreC/config"

	_ "github.com/CoreC-Dev/CoreC/driver/all"
	_ "github.com/CoreC-Dev/CoreC/transport/all"
)

func findModuleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not find module root (go.mod)")
		}
		dir = parent
	}
}

func TestDemoConfigsValid(t *testing.T) {
	root := findModuleRoot(t)

	t.Setenv("COREC_API_SECRET", "demo-token")
	t.Setenv("COREC_COMMAND_SECRET", "demo-command-secret")
	t.Setenv("COREC_CLOUD_SECRET", "demo-cloud-secret")
	t.Setenv("WEBHOOK_INGEST_SECRET", "demo-webhook-secret")

	pattern := filepath.Join(root, "demo", "chained", "scenario*", "*.yaml")
	files, err := filepath.Glob(pattern)
	if err != nil {
		t.Fatalf("glob error: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("no demo config files found")
	}

	for _, f := range files {
		rel, _ := filepath.Rel(root, f)
		t.Run(rel, func(t *testing.T) {
			cfg, err := config.Load(f)
			if err != nil {
				t.Fatal(err)
			}
			checkDemoMQTT(t, filepath.ToSlash(rel), cfg)
		})
	}
}

func TestExampleConfigValid(t *testing.T) {
	t.Setenv("COREC_API_SECRET", "demo-token")
	root := findModuleRoot(t)
	example := filepath.Join(root, "config.example.yaml")
	if _, err := config.Load(example); err != nil {
		t.Errorf("config.example.yaml failed validation: %v", err)
	}
}

func TestNoHardcodedDemoTokenInConfigs(t *testing.T) {
	// Guard: no demo YAML may hardcode the secret "demo-token".
	root := findModuleRoot(t)
	pattern := filepath.Join(root, "demo", "chained", "scenario*", "*.yaml")
	files, _ := filepath.Glob(pattern)
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Errorf("read %s: %v", f, err)
			continue
		}
		if strings.Contains(string(data), `secret: "demo-token"`) {
			t.Errorf("regression: %s still contains hardcoded secret \"demo-token\"", f)
		}
	}
}
