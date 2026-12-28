package main

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var revisionPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

type catalogTag struct {
	Driver   string  `json:"driver"`
	Name     string  `json:"name"`
	Type     string  `json:"type"`
	Address  string  `json:"address"`
	Protect  string  `json:"protect"`
	Scale    float64 `json:"scale"`
	Offset   float64 `json:"offset"`
	Group    string  `json:"group"`
	Interval string  `json:"interval"`
	DeadBand float64 `json:"deadband"`
}

func (s *server) verifyWrite(args map[string]any) string {
	driver, tag := argStr(args, "driver"), argStr(args, "tag")
	revision, device := argStr(args, "write_revision"), argStr(args, "device")
	kind, value := argStr(args, "type"), args["value"]
	raw, ok := args["raw"].(bool)
	if !ok || !revisionPattern.MatchString(revision) || !validScalar(kind, value) {
		return "invalid write_revision, raw, type or value; verify the typed JSON scalar and units"
	}
	if strings.TrimSpace(driver) != driver {
		return "driver cannot be matched exactly by catalog"
	}
	if why := s.verifyDriver(driver, revision, device); why != "" {
		return why
	}
	target, issue := s.writeTarget(driver, tag)
	if issue != "" {
		return issue
	}
	if !target.accepts(kind, value, raw) {
		return "type or inverse scale/offset does not fit the configured register"
	}
	data, issue := s.snapshot(driver, writeSnapshot)
	if issue != "" {
		return "cannot verify tag snapshot: " + issue
	}
	if !data.complete {
		return "complete tag snapshot required"
	}
	found := false
	for _, point := range data.points {
		if point.tag != tag {
			continue
		}
		if point.kind != target.Type || (device == "") != (point.device == "") {
			return "snapshot does not match configured route or type"
		}
		if point.device == device {
			found = true
		}
	}
	if !found && (target.Protect != "write-only" || device != "") {
		return "no exact cached target for this device and tag"
	}
	return ""
}

func (s *server) verifyDriver(name, revision, device string) string {
	var list struct {
		Drivers []struct {
			Name     string `json:"name"`
			State    int    `json:"state"`
			CanWrite bool   `json:"can_write"`
			Route    string `json:"write_route"`
			Revision string `json:"write_revision"`
		} `json:"drivers"`
	}
	r := s.exchange(http.MethodGet, "/drivers", nil)
	if r.issue != "" || r.status != http.StatusOK {
		return "cannot verify driver: " + r.problem()
	}
	if jsonv2.Unmarshal(r.body, &list) != nil {
		return "invalid driver status"
	}
	found := false
	for _, d := range list.Drivers {
		if d.Name != name {
			continue
		}
		if found || !d.CanWrite || d.State != 2 {
			return "driver ambiguous, disconnected or not writable"
		}
		if d.Revision != revision {
			return "missing or changed write_revision; review the target again"
		}
		switch d.Route {
		case "driver-tag":
			if device != "" {
				return "driver-tag forbids device"
			}
		case "device-tag":
			if device == "" {
				return "device-tag requires device"
			}
		default:
			return "missing or unsupported write route"
		}
		found = true
	}
	if !found {
		return "driver not found"
	}
	return ""
}

// A cursor is the next config offset. Do not infer uniqueness from one
// page, repeated pages, a changed total, or an early end to the inventory.
func (s *server) writeTarget(driver, name string) (target catalogTag, issue string) {
	const invalid = "incomplete or inconsistent tag catalog"
	q := url.Values{"driver": {driver}, "limit": {"500"}}
	var offset, total int
	seen := make(map[string]bool)
	for range 128 {
		r := s.exchange(http.MethodGet, "/tags/catalog"+withQuery(q), nil)
		if r.issue != "" || r.status != http.StatusOK {
			return catalogTag{}, "cannot verify tag catalog: " + r.problem()
		}
		var page struct {
			Tags  []json.RawMessage `json:"tags"`
			Total *int              `json:"total"`
			Next  string            `json:"next_cursor"`
		}
		if jsonv2.Unmarshal(r.body, &page, jsonv2.RejectUnknownMembers(true)) != nil || page.Total == nil ||
			(offset > 0 && *page.Total != total) || len(page.Tags) == 0 || len(page.Tags) > 500 {
			return catalogTag{}, invalid
		}
		total = *page.Total
		for _, raw := range page.Tags {
			tag, ok := decodeCatalogTag(raw)
			if !ok || tag.Driver != driver || seen[tag.Name] {
				return catalogTag{}, invalid
			}
			seen[tag.Name] = true
			if tag.Name == name {
				target = tag
			}
		}
		offset += len(page.Tags)
		if page.Next == "" && offset == total {
			return target, target.writable()
		}
		if offset >= total || page.Next != strconv.Itoa(offset) {
			return catalogTag{}, invalid
		}
		q.Set("cursor", page.Next)
	}
	return catalogTag{}, invalid
}

func decodeCatalogTag(raw json.RawMessage) (catalogTag, bool) {
	var tag catalogTag
	if jsonv2.Unmarshal(raw, &tag, jsonv2.RejectUnknownMembers(true)) != nil || strings.TrimSpace(tag.Name) == "" {
		return catalogTag{}, false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || string(fields["protect"]) == "null" {
		return catalogTag{}, false
	}
	for _, k := range []string{"scale", "offset"} {
		if v := fields[k]; v != nil && !validScalar("float64", json.Number(v)) {
			return catalogTag{}, false
		}
	}
	return tag, true
}

func (t catalogTag) writable() string {
	if strings.TrimSpace(t.Address) == "" || !knownType(t.Type) {
		return "missing configured target, address or type"
	}
	switch t.Protect {
	case "", "read-write", "write-only":
		return ""
	default:
		return "read-only or unsupported tag protection"
	}
}
