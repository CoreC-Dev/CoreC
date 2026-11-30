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
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
)

const manifestPath = "tools_manifest.json"

// manifestContractVersion is bumped whenever the manifest's own shape changes.
const manifestContractVersion = "2"

var updateManifest = flag.Bool("update", false, "rewrite "+manifestPath+" from toolDefs()")

type manifestTool struct {
	Name        string         `json:"name"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
	Class       string         `json:"class"`
	Write       bool           `json:"write"`
	Danger      string         `json:"danger"`
	REST        restMapping    `json:"rest"`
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
	validateToolDefinitions(t, readOnly, all)

	m := manifest{
		Comment: "Generated from toolDefs() by cmd/corec-mcp/tools_manifest_test.go; " +
			"do not edit by hand. Rewrite with: go test ./cmd/corec-mcp -run TestToolsManifest -update",
		ContractVersion: manifestContractVersion,
		Tools:           make([]manifestTool, 0, len(all)),
	}
	for _, def := range (&server{write: true}).toolDefinitionSpecs() {
		m.Tools = append(m.Tools, manifestToolFromDefinition(t, def, readOnly))
	}
	sort.Slice(m.Tools, func(i, j int) bool { return m.Tools[i].Name < m.Tools[j].Name })

	m.ContractSHA256 = contractHash(t, m.Tools)
	return m
}

func validateToolDefinitions(t *testing.T, readOnly, all map[string]map[string]any) {
	for name := range readOnly {
		if _, ok := all[name]; !ok {
			t.Errorf("tool %q is listed read-only but disappears when writes are enabled", name)
		}
	}
	for name := range toolMetadataByName {
		if _, ok := all[name]; !ok {
			t.Errorf("contract metadata has no tool definition for %q", name)
		}
	}
}

func manifestToolFromDefinition(t *testing.T, def toolDef, readOnly map[string]map[string]any) manifestTool {
	name := def.name
	schema := def.schema
	if schema == nil {
		schema = map[string]any{"type": "object", "properties": map[string]any{}}
	}
	write := def.write
	class := "read"
	if write {
		class = "write"
	}
	if def.title == "" || def.description == "" || def.danger == "" || def.rest.Method == "" || def.rest.Path == "" {
		t.Errorf("tool %q is missing title, danger, or REST contract metadata", name)
	}
	if class != "read" && class != "write" {
		t.Errorf("tool %q has invalid class %q", name, class)
	}
	if write != (class == "write") || isReadOnly(readOnly, name) == write {
		t.Errorf("tool %q class %q disagrees with read-only/legacy write classification", name, class)
	}
	if def.danger != "none" && def.danger != "medium" && def.danger != "high" {
		t.Errorf("tool %q has invalid danger level %q", name, def.danger)
	}
	if def.rest.Method != "GET" && def.rest.Method != "POST" {
		t.Errorf("tool %q has invalid REST method %q", name, def.rest.Method)
	}
	if !strings.HasPrefix(def.rest.Path, "/") || strings.Contains(def.rest.Path, "?") {
		t.Errorf("tool %q has non-canonical REST path %q", name, def.rest.Path)
	}
	return manifestTool{
		Name:        name,
		Title:       def.title,
		Description: def.description,
		InputSchema: schema,
		Class:       class,
		Write:       write,
		Danger:      def.danger,
		REST:        def.rest,
	}
}

func TestToolsManifestContractMetadata(t *testing.T) {
	got := buildManifest(t)
	byName := make(map[string]manifestTool, len(got.Tools))
	for _, tool := range got.Tools {
		byName[tool.Name] = tool
	}

	validate := byName["validate_configs"]
	if validate.Class != "read" || validate.Write || validate.Danger != "none" || validate.REST != (restMapping{Method: "POST", Path: "/configs/validate"}) {
		t.Errorf("validate_configs contract = %+v", validate)
	}
	for _, name := range []string{"pause_driver", "resume_driver", "ack_alert"} {
		tool := byName[name]
		if tool.Class != "write" || !tool.Write || tool.Danger != "medium" {
			t.Errorf("%s contract = %+v", name, tool)
		}
	}
	writeTag := byName["write_tag"]
	if writeTag.Class != "write" || !writeTag.Write || writeTag.Danger != "high" || writeTag.REST != (restMapping{Method: "POST", Path: "/write"}) {
		t.Errorf("write_tag contract = %+v", writeTag)
	}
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

// validateExistingManifest checks both the digest's binding to the actual
// stored tool payload and byte-for-byte reproducibility from the generator.
func validateExistingManifest(existing, generated []byte, want manifest) error {
	var got manifest
	if err := json.Unmarshal(existing, &got); err != nil {
		return fmt.Errorf("parse manifest: %w", err)
	}
	actualHash, err := canonicalToolHash(got.Tools)
	if err != nil {
		return fmt.Errorf("hash manifest tools: %w", err)
	}
	if got.ContractSHA256 != actualHash {
		return fmt.Errorf("contract_sha256 does not match the stored tools payload: stored %q, computed %q", got.ContractSHA256, actualHash)
	}
	if !bytes.Equal(existing, generated) {
		return fmt.Errorf("manifest bytes differ from generated contract")
	}
	if got.ContractVersion != want.ContractVersion {
		return fmt.Errorf("contract_version: file %q, code %q", got.ContractVersion, want.ContractVersion)
	}
	return nil
}

func canonicalToolHash(tools []manifestTool) (string, error) {
	raw, err := json.Marshal(tools)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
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

	if err := validateExistingManifest(existing, raw, got); err != nil {
		t.Errorf("%v", err)
	}
}

func TestToolsManifestRejectsEditedPayloadWithStaleHash(t *testing.T) {
	generated := buildManifest(t)
	generatedBytes, err := json.MarshalIndent(generated, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	generatedBytes = append(generatedBytes, '\n')

	var edited manifest
	if err := json.Unmarshal(generatedBytes, &edited); err != nil {
		t.Fatal(err)
	}
	edited.Tools[0].Title += " (edited)"
	editedBytes, err := json.MarshalIndent(edited, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	editedBytes = append(editedBytes, '\n')
	if err := validateExistingManifest(editedBytes, generatedBytes, generated); err == nil || !strings.Contains(err.Error(), "does not match the stored tools payload") {
		t.Fatalf("stale hash edit was accepted or misreported: %v", err)
	}
}

func TestToolsManifestRejectsRehashedEditedPayload(t *testing.T) {
	generated := buildManifest(t)
	generatedBytes, err := json.MarshalIndent(generated, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	generatedBytes = append(generatedBytes, '\n')

	var edited manifest
	if err := json.Unmarshal(generatedBytes, &edited); err != nil {
		t.Fatal(err)
	}
	edited.Tools[0].Danger = "high"
	edited.ContractSHA256 = contractHash(t, edited.Tools)
	editedBytes, err := json.MarshalIndent(edited, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	editedBytes = append(editedBytes, '\n')
	if err := validateExistingManifest(editedBytes, generatedBytes, generated); err == nil || !strings.Contains(err.Error(), "manifest bytes differ") {
		t.Fatalf("rehashed safety metadata edit was accepted or misreported: %v", err)
	}
}
