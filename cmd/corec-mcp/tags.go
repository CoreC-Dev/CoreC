package main

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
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
	omitted  int // only the unfiltered listing profile reports an unseen suffix
}

type snapshotUse uint8

const (
	writeSnapshot snapshotUse = iota // never use a legacy map or a listing for preflight
	readSnapshot
	boundedList
)

const maxTagList = 50

func (s *server) snapshot(driver string, use snapshotUse) (data snapshot, issue string) {
	var suffix string
	if driver != "" {
		suffix = "?driver=" + url.QueryEscape(driver)
	}
	var accept string
	if use == boundedList {
		accept = "application/json; profile=corec-point-list"
	}
	r := s.exchangeAccept(http.MethodGet, "/tags/snapshot"+suffix, nil, accept)
	if use != writeSnapshot && r.issue == "" && (r.status == http.StatusNotFound || r.status == http.StatusNotImplemented) {
		return legacySnapshot(s.exchange(http.MethodGet, "/tags"+suffix, nil), driver)
	}
	if r.issue != "" || r.status != http.StatusOK {
		return snapshot{}, r.problem()
	}
	if use == boundedList {
		var listing pointListing
		if jsonv2.Unmarshal(r.body, &listing, jsonv2.RejectUnknownMembers(true)) == nil {
			return listing.check(driver)
		}
		// Older servers ignore Accept. Only the original envelope can
		// match here; mixed representations fail both strict decoders.
	}
	var body struct {
		Scope    snapshotScope     `json:"scope"`
		Complete *bool             `json:"complete"`
		Points   []json.RawMessage `json:"points"`
	}
	if jsonv2.Unmarshal(r.body, &body, jsonv2.RejectUnknownMembers(true)) != nil || body.Scope.Driver == nil ||
		*body.Scope.Driver != driver || body.Complete == nil || body.Points == nil {
		return snapshot{}, "invalid or mismatched tag snapshot scope"
	}
	return checkedSnapshot(driver, body.Points, *body.Complete, 0)
}

type snapshotScope struct {
	Driver *string `json:"driver"`
}

type pointListing struct {
	Scope     snapshotScope     `json:"scope"`
	Matched   *int              `json:"matched"`
	Truncated *bool             `json:"truncated"`
	Items     []json.RawMessage `json:"items"`
}

func (list *pointListing) check(driver string) (data snapshot, issue string) {
	if list.Scope.Driver == nil || *list.Scope.Driver != driver || list.Matched == nil || list.Truncated == nil ||
		list.Items == nil || len(list.Items) != min(*list.Matched, maxTagList) || *list.Truncated != (*list.Matched > len(list.Items)) {
		return snapshot{}, "invalid or mismatched point list coverage"
	}
	return checkedSnapshot(driver, list.Items, !*list.Truncated, *list.Matched-len(list.Items))
}

func checkedSnapshot(driver string, points []json.RawMessage, complete bool, omitted int) (data snapshot, issue string) {
	out := snapshot{complete: complete, source: "/tags/snapshot", omitted: omitted}
	seen := make(map[pointKey]bool, len(points))
	for _, raw := range points {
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
	limit, use := 0, readSnapshot
	if value, specified := args["limit"]; specified {
		n, ok := catalogLimit(value)
		if exact || !ok || n > maxTagList {
			return "list_tags requires an integer limit from 1 to 50", true
		}
		limit = n
		if tag == "" && device == "" {
			use = boundedList
		}
	}
	data, issue := s.snapshot(driver, use)
	if issue != "" {
		return issue, true
	}
	return data.results(tag, device, exact, limit)
}

func (data snapshot) results(tag, device string, exact bool, limit int) (string, bool) {
	matched := data.omitted
	var matches []observedPoint
	names := make(map[string]bool)
	unique := true
	for _, p := range data.points {
		if (device != "" && device != p.device) || !strings.Contains(p.tag, tag) || (exact && p.tag != tag) {
			continue
		}
		matched++
		if limit > 0 && len(matches) == limit {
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
	complete := data.complete && matched == len(tags)
	result := map[string]any{"tags": tags, "complete": complete, "matched": matched, "returned": len(tags), "source": data.source}
	if !complete {
		note := "partial snapshot: cannot establish uniqueness or absence; not write evidence"
		if matched > len(tags) {
			note += fmt.Sprintf("; showing %d of %d; narrow by driver/tag", len(tags), matched)
		}
		result["note"] = note
	} else if len(matches) == 0 {
		result["note"] = "no matching cached observation; this is not the configured inventory"
	}
	return evidenceJSON(result)
}
