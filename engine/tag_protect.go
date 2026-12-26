package engine

import (
	"fmt"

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
