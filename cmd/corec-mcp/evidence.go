package main

import "encoding/json"

// CoreC versions differ in the filters applied by REST. Narrow evidence at
// the tool boundary and preserve exact numbers, including 64-bit counters.
func evidenceJSON(value any) (string, bool) {
	b, err := json.Marshal(value)
	if err != nil {
		return "could not encode tool evidence", true
	}
	return string(b), false
}

type pointIdentity struct {
	Driver string `json:"driver"`
	Tag    string `json:"tag"`
}

func exactTag(raw, driver, tag string) (string, bool) {
	var body struct {
		Tags json.RawMessage `json:"tags"`
	}
	var tags map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &body) != nil || json.Unmarshal(body.Tags, &tags) != nil {
		return "invalid tag response", true
	}
	point, found := tags[tag]
	if !found {
		return `{"tags":{}}`, false
	}
	var id pointIdentity
	if json.Unmarshal(point, &id) != nil || id.Driver != driver || (id.Tag != "" && id.Tag != tag) {
		return "inconsistent point identity", true
	}
	return evidenceJSON(map[string]any{"tags": map[string]json.RawMessage{tag: point}})
}

func scopedFailures(raw, driver, tag string) (string, bool) {
	var body struct {
		Entries json.RawMessage `json:"failed_writes"`
		Count   *int            `json:"count"`
	}
	var entries []json.RawMessage
	if json.Unmarshal([]byte(raw), &body) != nil || json.Unmarshal(body.Entries, &entries) != nil || body.Count == nil || *body.Count != len(entries) {
		return "invalid failed write response", true
	}
	filtered := make([]json.RawMessage, 0, len(entries))
	for _, entry := range entries {
		var row struct {
			Command *pointIdentity `json:"command"`
		}
		if json.Unmarshal(entry, &row) != nil || row.Command == nil {
			return "invalid failed write entry", true
		}
		if (driver == "" || row.Command.Driver == driver) && (tag == "" || row.Command.Tag == tag) {
			filtered = append(filtered, entry)
		}
	}
	return evidenceJSON(map[string]any{"failed_writes": filtered, "count": len(filtered)})
}

func scopedAlerts(raw, driver string) (string, bool) {
	var body struct {
		Alerts json.RawMessage `json:"alerts"`
		Active *int            `json:"active_count"`
		Acked  *int            `json:"acked_count"`
	}
	var alerts []json.RawMessage
	if json.Unmarshal([]byte(raw), &body) != nil || json.Unmarshal(body.Alerts, &alerts) != nil || body.Active == nil || *body.Active != len(alerts) || body.Acked == nil {
		return "invalid alert response", true
	}
	filtered := make([]json.RawMessage, 0, len(alerts))
	acked, totalAcked := 0, 0
	for _, item := range alerts {
		var alert struct {
			Driver string `json:"driver"`
			Acked  *bool  `json:"acked"`
		}
		if json.Unmarshal(item, &alert) != nil || alert.Acked == nil {
			return "invalid active alert", true
		}
		if *alert.Acked {
			totalAcked++
		}
		if driver != "" && driver != alert.Driver {
			continue
		}
		filtered = append(filtered, item)
		if *alert.Acked {
			acked++
		}
	}
	if *body.Acked != totalAcked {
		return "inconsistent alert counts", true
	}
	return evidenceJSON(map[string]any{
		"alerts": filtered, "active_count": len(filtered), "acked_count": acked,
		"unacked_count": len(filtered) - acked, "total_active": len(alerts), "total_acked": totalAcked,
	})
}
