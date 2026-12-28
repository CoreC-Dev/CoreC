package engine

import (
	"fmt"
	"slices"

	"github.com/CoreC-Dev/CoreC/core"
)

// Write protection is a configuration-boundary invariant, not a driver
// feature: TagConfig.Protect declares whether a point may be written at
// all. It is enforced in the engine, the single choke point every write
// path funnels through, for every driver.
//
// Two values are meaningful:
//   - "read-only"  → every write command is rejected before the driver is
//     touched (API single write, /write/batch, MQTT command channel).
//   - "write-only" → writes are allowed, but the point is excluded from
//     scheduling, so it is never collected and never reaches the cache or
//     the rule engine.
//
// Empty and "read-write" mean writable. Config load rejects any other
// spelling (config/validate.go), so a typo can never widen permissions
// silently.

type installedTags struct {
	tags      []core.TagConfig
	positions map[string]int
	grouped   bool
}

func indexDriverTags(tags []core.TagConfig) installedTags {
	// An embedder may reorder or edit its own draft without installing it.
	idx := installedTags{tags: slices.Clone(tags), positions: make(map[string]int, len(tags))}
	for i := range idx.tags {
		t := &idx.tags[i]
		if _, exists := idx.positions[t.Name]; exists {
			idx.positions[t.Name] = -1
		} else {
			idx.positions[t.Name] = i
		}
		idx.grouped = idx.grouped || t.Group != ""
	}
	return idx
}

func (idx installedTags) group(name string) string {
	if !idx.grouped {
		return ""
	}
	i, ok := idx.positions[name]
	if !ok {
		return ""
	}
	if i >= 0 {
		return idx.tags[i].Group
	}
	// Programmatically supplied duplicates use the last nonempty group.
	var group string
	for i := range idx.tags {
		if idx.tags[i].Name == name && idx.tags[i].Group != "" {
			group = idx.tags[i].Group
		}
	}
	return group
}

func (idx installedTags) writable(name string) (*core.TagConfig, error) {
	i, ok := idx.positions[name]
	if !ok {
		return writableTag(nil, name)
	}
	if i < 0 {
		return writableTag(idx.tags, name)
	}
	return writableTag(idx.tags[i:i+1], name)
}

// writableTag returns nil for an unconfigured name. Drivers can address
// dynamic tags and supply their own per-command not-found refusal.
func writableTag(tags []core.TagConfig, tagName string) (*core.TagConfig, error) {
	var tag *core.TagConfig
	for i := range tags {
		if tags[i].Name != tagName {
			continue
		}
		if tag != nil {
			return nil, fmt.Errorf("ambiguous tag %q", tagName)
		}
		tag = &tags[i]
		switch tag.Protect {
		case "", "read-write", "write-only":
		case "read-only":
			return nil, fmt.Errorf("tag %q is read-only (protect: read-only)", tagName)
		default:
			return nil, fmt.Errorf("unknown protection for tag %q", tagName)
		}
	}
	return tag, nil
}
