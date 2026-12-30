package main

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"time"
)

var sampleTime = regexp.MustCompile(`^\d{4}-\d\d-\d\dT([01]\d|2[0-3]):[0-5]\d:[0-5]\d(\.\d{1,9})?(Z|[+-]([01]\d|2[0-3]):[0-5]\d)$`)

func validSample(point map[string]any) bool {
	for key, value := range point {
		if !validSampleField(key, value) {
			return false
		}
	}
	value, supplied := point["value"]
	if supplied && value == nil {
		return point["quality"] == json.Number("1")
	}
	if kind, declared := point["type"].(string); declared {
		return validScalar(kind, value)
	}
	switch v := value.(type) {
	case nil, bool, string:
		return true
	case json.Number:
		f, ok := finiteFloat(v, "float64")
		return ok && math.Abs(f) < 1<<53
	}
	return false
}

func validSampleField(key string, value any) bool {
	text, isString := value.(string)
	switch key {
	case "driver", "device", "group", "tag":
		return isString
	case "value":
		return true
	case "type":
		return knownType(text)
	case "timestamp":
		_, err := time.Parse(time.RFC3339Nano, text)
		return err == nil && sampleTime.MatchString(text)
	case "is_stale":
		_, ok := value.(bool)
		return ok
	case "quality":
		return value == json.Number("0") || value == json.Number("1") || value == json.Number("2")
	case "metadata":
		entries, ok := value.(map[string]any)
		for _, entry := range entries {
			if _, valid := entry.(string); !valid {
				return false
			}
		}
		return ok
	}
	return false
}

// Verify the response against the submitted batch before interpreting ok.
// A compile failure leaves placeholders, not evaluated observations.
func previewVerdict(r restReply, cases []any) (string, bool) {
	if r.issue != "" || r.status != http.StatusOK {
		return r.problem(), true
	}
	var result struct {
		Compile json.RawMessage `json:"compile_error"`
		Errors  *int            `json:"errors"`
		Results []previewRow    `json:"results"`
	}
	const invalid = "invalid or mismatched preview response; no reliable verdict"
	if jsonv2.Unmarshal(r.body, &result, jsonv2.RejectUnknownMembers(true)) != nil || result.Errors == nil || len(result.Results) != len(cases) {
		return invalid, true
	}
	compile := result.Compile != nil
	if compile && (result.Compile[0] != '"' || len(result.Compile) == 2) {
		return invalid, true
	}
	failures := 0
	for i, row := range result.Results {
		if !row.consistent(i, cases[i].(map[string]any), compile) {
			return invalid, true
		}
		if compile || row.Error != nil {
			failures++
		}
	}
	if failures != *result.Errors {
		return invalid, true
	}
	if compile {
		return evidenceJSON(map[string]any{"compile_error": "error details redacted", "evaluated": 0, "unavailable": len(cases)})
	}
	return string(r.body), false
}

type previewRow struct {
	Index    *int            `json:"index"`
	Matched  *bool           `json:"matched"`
	OK       *bool           `json:"ok"`
	Expected json.RawMessage `json:"expected"`
	Error    json.RawMessage `json:"error"`
}

func (row previewRow) consistent(i int, sample map[string]any, compile bool) bool {
	if row.Index == nil || *row.Index != i || row.Matched == nil || row.OK == nil {
		return false
	}
	expected, set := sample["expected"].(bool)
	if set != (row.Expected != nil) || (set && string(row.Expected) != strconv.FormatBool(expected)) {
		return false
	}
	if row.Error != nil && (row.Error[0] != '"' || len(row.Error) == 2) {
		return false
	}
	if compile || row.Error != nil {
		return !*row.Matched && !*row.OK
	}
	return *row.OK == (!set || expected == *row.Matched)
}
