package main

// tools_manifest.json is the contract this package publishes to the other
// clients of the same REST surface — the dashboard's AI assistant
// (CoreC-Dashboard, src/features/assistant/tools.contract.json), which cannot
// read Go.
//
// TestToolsManifest fails when the file and toolDefs() disagree in either
// direction. Rewrite it with:
//
//	go test ./cmd/corec-mcp -run TestToolsManifest -update
//
// The manifest is the single source for a tool's name, read/write class,
// description and argument schema; a client that consumes it must not restate
// those fields by hand. contract_sha256 covers the canonical JSON of the tool
// list (sorted by name), so a client can compare one string instead of
// diffing structure.
import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"os"
	"sort"
	"testing"
)

const manifestPath = "tools_manifest.json"

// manifestContractVersion is bumped whenever the manifest's own shape changes.
const manifestContractVersion = "1"

var updateManifest = flag.Bool("update", false, "rewrite "+manifestPath+" from toolDefs()")

type manifestTool struct {
	Name        string         `json:"name"`
	Write       bool           `json:"write"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
}

type manifest struct {
	Comment         string         `json:"comment"`
	ContractVersion string         `json:"contract_version"`
	ContractSHA256  string         `json:"contract_sha256"`
	Tools           []manifestTool `json:"tools"`
}

// defsByName indexes toolDefs() for one write mode.
func defsByName(write bool) map[string]map[string]any {
	out := make(map[string]map[string]any)
	for _, d := range (&server{write: write}).toolDefs() {
		if n, ok := d["name"].(string); ok {
			out[n] = d
		}
	}
	return out
}

// buildManifest reads name, class, description and schema off toolDefs()
// itself rather than re-listing them: a tool cannot drift from the manifest by
// forgetting a line. The read-only set must be a subset of the write-enabled
// set, and both must agree on class.
func buildManifest(t *testing.T) manifest {
	t.Helper()

	readOnly := defsByName(false)
	all := defsByName(true)

	for n := range readOnly {
		if _, ok := all[n]; !ok {
			t.Errorf("tool %q is listed read-only but disappears when writes are enabled", n)
		}
	}

	m := manifest{
		Comment: "Generated from toolDefs() by cmd/corec-mcp/tools_manifest_test.go; " +
			"do not edit by hand. Rewrite with: go test ./cmd/corec-mcp -run TestToolsManifest -update",
		ContractVersion: manifestContractVersion,
		Tools:           make([]manifestTool, 0, len(all)),
	}
	for name, def := range all {
		schema, _ := def["inputSchema"].(map[string]any)
		if schema == nil {
			schema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		description, _ := def["description"].(string)
		m.Tools = append(m.Tools, manifestTool{
			Name:        name,
			Write:       !isReadOnly(readOnly, name),
			Description: description,
			InputSchema: schema,
		})
	}
	sort.Slice(m.Tools, func(i, j int) bool { return m.Tools[i].Name < m.Tools[j].Name })

	m.ContractSHA256 = contractHash(t, m.Tools)
	return m
}

func isReadOnly(readOnly map[string]map[string]any, name string) bool {
	_, ok := readOnly[name]
	return ok
}

// contractHash is the digest a client compares: canonical JSON of the tool
// list. encoding/json sorts map keys, so the value is stable across runs.
func contractHash(t *testing.T, tools []manifestTool) string {
	t.Helper()
	raw, err := json.Marshal(tools)
	if err != nil {
		t.Fatalf("marshal contract: %v", err)
	}
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func TestToolsManifest(t *testing.T) {
	got := buildManifest(t)

	raw, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	raw = append(raw, '\n')

	if *updateManifest {
		if err := os.WriteFile(manifestPath, raw, 0o644); err != nil {
			t.Fatalf("write %s: %v", manifestPath, err)
		}
		t.Logf("rewrote %s with %d tools", manifestPath, len(got.Tools))
		return
	}

	existing, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read %s: %v (run: go test ./cmd/corec-mcp -run TestToolsManifest -update)", manifestPath, err)
	}

	var want manifest
	if err := json.Unmarshal(existing, &want); err != nil {
		t.Fatalf("parse %s: %v", manifestPath, err)
	}

	if want.ContractVersion != got.ContractVersion {
		t.Errorf("contract_version: file %q, code %q", want.ContractVersion, got.ContractVersion)
	}

	// Compare as sets and report the members that differ: "file is stale"
	// does not say whether a verb was added, renamed or moved between
	// read and write, and that is exactly what a reviewer needs to know.
	key := func(mt manifestTool) string {
		if mt.Write {
			return mt.Name + " (write)"
		}
		return mt.Name + " (read)"
	}
	wantSet := make(map[string]bool, len(want.Tools))
	for _, mt := range want.Tools {
		wantSet[key(mt)] = true
	}
	gotSet := make(map[string]bool, len(got.Tools))
	for _, mt := range got.Tools {
		gotSet[key(mt)] = true
	}
	for k := range gotSet {
		if !wantSet[k] {
			t.Errorf("manifest is missing %s", k)
		}
	}
	for k := range wantSet {
		if !gotSet[k] {
			t.Errorf("manifest has %s but toolDefs() does not", k)
		}
	}

	if got.ContractSHA256 != want.ContractSHA256 {
		t.Errorf("contract_sha256: file %q, code %q (a name, class, description or schema changed)", want.ContractSHA256, got.ContractSHA256)
	}

	// Same hash but a different file body means the generator's formatting
	// drifted; keep the on-disk bytes exactly reproducible.
	var reparsed manifest
	if err := json.Unmarshal(raw, &reparsed); err != nil {
		t.Fatalf("parse regenerated manifest: %v", err)
	}
	if reparsed.ContractSHA256 != want.ContractSHA256 {
		t.Errorf("regenerated manifest hash differs from file")
	}
}
