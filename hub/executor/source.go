package executor

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/CoreC-Dev/CoreC/config"
	"github.com/CoreC-Dev/CoreC/core"
	"github.com/CoreC-Dev/CoreC/hub/route"
	"github.com/goccy/go-yaml"
)

// ParseWithPath parses configuration from a file path without validating.
func ParseWithPath(path string) (*core.Config, error) {
	return config.LoadNoValidate(path)
}

// ParseWithBytes parses YAML relative to the active path without validating.
func ParseWithBytes(buf []byte) (*core.Config, error) {
	mux.Lock()
	p := configPath
	mux.Unlock()
	return parseWithBasePath(buf, p)
}

func parseWithBasePath(buf []byte, p string) (*core.Config, error) {
	baseDir := ""
	if p != "" {
		baseDir = filepath.Dir(p)
	}
	return config.ParseNoValidateWithBase(buf, baseDir)
}

// Source is bound to the published revision, not reread on GET or retry.
// refs records each occurrence at its scalar path, never the expanded value.
type configSource struct {
	text    string
	refs    map[envRef]int
	unknown bool
}

type envRef struct{ path, token string }

var placeholder = regexp.MustCompile(`\$\{[A-Za-z_][A-Za-z0-9_]*\}`)

func initialSource(cfg *core.Config, path string) configSource {
	if cfg == nil || path == "" {
		return configSource{}
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return configSource{unknown: err != nil && !os.IsNotExist(err)}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return configSource{unknown: true}
	}
	src := newSource(string(data))
	// Startup callers can supply a config built in Go or modified by the
	// engine. Never present unrelated disk bytes as the active revision.
	parsed, err := parseWithBasePath(data, path)
	if err != nil || !reflect.DeepEqual(parsed, cfg) {
		return configSource{unknown: src.unknown || len(src.refs) != 0}
	}
	return src
}

func newSource(text string) configSource {
	s := configSource{text: text}
	if !strings.Contains(text, "${") {
		return s
	}
	var tree any
	if err := yaml.Unmarshal([]byte(text), &tree); err != nil {
		s.unknown = true
		return s
	}
	s.refs = make(map[envRef]int)
	collectRefs(tree, "", s.refs)
	return s
}

// Match the loader's tree walk: comments and mapping keys are not values.
func collectRefs(node any, path string, refs map[envRef]int) {
	switch v := node.(type) {
	case map[string]any:
		for key, child := range v {
			collectRefs(child, path+"/"+strconv.Quote(key), refs)
		}
	case []any:
		for i, child := range v {
			collectRefs(child, path+"/"+strconv.Itoa(i), refs)
		}
	case string:
		for _, token := range placeholder.FindAllString(v, -1) {
			refs[envRef{path, token}]++
		}
	}
}

func (s configSource) env() string {
	if s.unknown {
		return "unknown"
	}
	if len(s.refs) > 0 {
		return "references"
	}
	return "none"
}

func (s configSource) losesRefs(next configSource) bool {
	if s.unknown || next.unknown {
		return true
	}
	for ref, count := range s.refs {
		if next.refs[ref] < count {
			return true
		}
	}
	return false
}

// PATCH updates only these runtime keys. Keep protecting any overridden
// references until a reviewed payload actually changes the source on disk.
func (s configSource) patched(p runtimePatch) (configSource, error) {
	if s.text == "" || s.unknown {
		return s, nil
	}
	var root map[string]any
	if err := yaml.Unmarshal([]byte(s.text), &root); err != nil {
		return s, fmt.Errorf("cannot update configuration source")
	}
	if root == nil {
		root = make(map[string]any)
	}
	global := mapping(root, "global")
	if p.level != "" {
		global["log-level"] = p.level
	}
	if p.format != "" {
		global["log-format"] = p.format
	}
	if p.patcher != nil {
		tuning := mapping(global, "engine")
		if p.stale == "" {
			delete(tuning, "stale-threshold")
		} else {
			tuning["stale-threshold"] = p.stale
		}
	}
	text, err := yaml.Marshal(root)
	if err != nil {
		return s, fmt.Errorf("cannot encode configuration source")
	}
	s.text = string(text)
	return s, nil
}

// Delete by position in the verified source. Both resource names and
// credentials can be env-backed, so comparing authored names is insufficient.
func (s configSource) withoutResource(section string, index int, snapshot *core.Config) ([]byte, error) {
	if s.unknown || s.losesRefs(newSource(s.text)) {
		return nil, NewConfigError(route.ErrEnvMaterialization)
	}
	if len(s.refs) == 0 {
		return yaml.Marshal(sourceProjection(snapshot))
	}
	var root map[string]any
	if err := yaml.Unmarshal([]byte(s.text), &root); err != nil {
		return nil, NewConfigError(route.ErrSourceUnavailable)
	}
	items, _ := root[section].([]any)
	if index >= len(items) {
		return nil, NewConfigError(route.ErrSourceUnavailable)
	}
	root[section] = slices.Delete(items, index, index+1)
	return yaml.Marshal(root)
}

func mapping(parent map[string]any, key string) map[string]any {
	child, _ := parent[key].(map[string]any)
	if child == nil {
		child = make(map[string]any)
		parent[key] = child
	}
	return child
}
