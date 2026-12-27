package main

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type pointKey struct{ driver, device, tag string }

type observedPoint struct {
	pointKey
	kind string
	data json.RawMessage
}

type snapshot struct {
	points   []observedPoint
	complete bool
	source   string
}

func (s *server) snapshot(driver string, allowLegacy bool) (data snapshot, issue string) {
	var suffix string
	if driver != "" {
		suffix = "?driver=" + url.QueryEscape(driver)
	}
	r := s.exchange(http.MethodGet, "/tags/snapshot"+suffix, nil)
	if allowLegacy && r.issue == "" && (r.status == http.StatusNotFound || r.status == http.StatusNotImplemented) {
		return legacySnapshot(s.exchange(http.MethodGet, "/tags"+suffix, nil), driver)
	}
	if r.issue != "" || r.status != http.StatusOK {
		return snapshot{}, r.problem()
	}
	var body struct {
		Scope struct {
			Driver *string `json:"driver"`
		} `json:"scope"`
		Complete *bool             `json:"complete"`
		Points   []json.RawMessage `json:"points"`
	}
	if jsonv2.Unmarshal(r.body, &body, jsonv2.RejectUnknownMembers(true)) != nil || body.Scope.Driver == nil ||
		*body.Scope.Driver != driver || body.Complete == nil || body.Points == nil {
		return snapshot{}, "invalid or mismatched tag snapshot scope"
	}
	out := snapshot{complete: *body.Complete, source: "/tags/snapshot"}
	seen := make(map[pointKey]bool, len(body.Points))
	for _, raw := range body.Points {
		p, ok := decodePoint(raw, driver)
		if !ok {
			return snapshot{}, "invalid or out-of-scope point in tag snapshot"
		}
		if seen[p.pointKey] {
			return snapshot{}, "ambiguous duplicate point identity in tag snapshot"
		}
		seen[p.pointKey] = true
		out.points = append(out.points, p)
	}
	return out, ""
}

func legacySnapshot(r restReply, driver string) (data snapshot, issue string) {
	if r.issue != "" || r.status != http.StatusOK {
		return snapshot{}, r.problem()
	}
	var response struct {
		Tags json.RawMessage `json:"tags"`
	}
	var tags map[string]json.RawMessage
	if jsonv2.Unmarshal(r.body, &response) != nil || jsonv2.Unmarshal(response.Tags, &tags) != nil {
		return snapshot{}, "invalid legacy tag response"
	}
	out := snapshot{source: "/tags"} // a name-keyed map cannot prove completeness
	for name, raw := range tags {
		p, ok := decodePoint(raw, driver)
		if !ok || p.tag != name {
			return snapshot{}, "inconsistent legacy point identity"
		}
		out.points = append(out.points, p)
	}
	return out, ""
}

// Preserve the original value token. A scaled integer register may have a
// fractional engineering value; never narrow telemetry to the register width.
func decodePoint(raw json.RawMessage, driver string) (observedPoint, bool) {
	var p struct {
		Driver    string            `json:"driver"`
		Device    json.RawMessage   `json:"device"`
		Tag       string            `json:"tag"`
		Type      string            `json:"type"`
		Group     string            `json:"group"`
		Value     json.RawMessage   `json:"value"`
		Quality   *int              `json:"quality"`
		Timestamp *time.Time        `json:"timestamp"`
		Stale     json.RawMessage   `json:"is_stale"`
		Metadata  map[string]string `json:"metadata"`
	}
	if jsonv2.Unmarshal(raw, &p, jsonv2.RejectUnknownMembers(true)) != nil || strings.TrimSpace(p.Driver) == "" ||
		(driver != "" && driver != p.Driver) || strings.TrimSpace(p.Tag) == "" || !knownType(p.Type) ||
		p.Value == nil || p.Timestamp == nil || p.Quality == nil || *p.Quality < 0 || *p.Quality > 2 {
		return observedPoint{}, false
	}
	var device string
	if p.Device != nil && (p.Device[0] != '"' || json.Unmarshal(p.Device, &device) != nil || (device != "" && strings.TrimSpace(device) == "")) {
		return observedPoint{}, false
	}
	if p.Stale != nil && string(p.Stale) != "true" && string(p.Stale) != "false" {
		return observedPoint{}, false
	}
	return observedPoint{pointKey{p.Driver, device, p.Tag}, p.Type, raw}, true
}

func (s *server) tagResults(args map[string]any, exact bool) (string, bool) {
	driver, tag, device := argStr(args, "driver"), argStr(args, "tag"), argStr(args, "device")
	data, issue := s.snapshot(driver, true)
	if issue != "" {
		return issue, true
	}
	var matches []observedPoint
	names := make(map[string]bool)
	unique := true
	for _, p := range data.points {
		if (device != "" && device != p.device) || !strings.Contains(p.tag, tag) || (exact && p.tag != tag) {
			continue
		}
		if names[p.tag] {
			unique = false
		}
		names[p.tag] = true
		matches = append(matches, p)
	}
	if exact && len(matches) > 1 {
		return "ambiguous point: multiple devices match; specify device", true
	}
	tags := make(map[string]json.RawMessage, len(matches))
	for _, p := range matches {
		name := p.tag
		if !unique {
			identity, _ := json.Marshal([3]string{p.driver, p.device, p.tag})
			name = string(identity)
		}
		tags[name] = p.data
	}
	result := map[string]any{"tags": tags, "complete": data.complete, "matched": len(matches), "returned": len(tags), "source": data.source}
	if !data.complete {
		result["note"] = "partial snapshot: cannot establish uniqueness or absence; not write evidence"
	} else if len(matches) == 0 {
		result["note"] = "no matching cached observation; this is not the configured inventory"
	}
	return evidenceJSON(result)
}
