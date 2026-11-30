package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strconv"
)

// previewToolDefs describes read-only configured-point discovery and isolated
// expression evaluation. Neither tool opens device connections or applies config.
func previewToolDefs() []toolDef {
	point := obj(map[string]any{
		"driver":    strProp("sample driver name"),
		"device":    strProp("sample device name"),
		"group":     strProp("sample group name"),
		"tag":       strProp("sample tag name"),
		"value":     map[string]any{"description": "sample JSON value; supply type for exact int64/uint64 values"},
		"type":      strProp("data type: bool, int8, int16, int32, int64, uint8, uint16, uint32, uint64, float32, float64, string, bytes"),
		"quality":   map[string]any{"type": "integer", "description": "sample quality: 0 good, 1 bad, 2 uncertain"},
		"timestamp": strProp("optional RFC 3339 sample timestamp"),
		"metadata":  map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
	}, nil)
	return []toolDef{
		{
			name:        "get_tags_catalog",
			description: "Read one page of configured points (not latest values): driver, name, address, type, group, sampling interval, transforms and write protection, without connection settings or credentials. Continue with next_cursor from the response; keep the same driver filter and configuration across pages.",
			schema: obj(map[string]any{
				"driver": strProp("optional driver name to filter by"),
				"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": 500, "description": "optional page size (default 200, max 500)"},
				"cursor": strProp("optional next_cursor from the previous page; omit for the first page"),
			}, nil),
		},
		{
			name:        "preview_rules_batch",
			description: "Evaluate one match expression against 1–20 sample points in an isolated engine (POST /rules/preview/batch), optionally comparing each result with expected. Returns per-case matched/ok/error and compile_error; mismatches and expression errors are results, not failed calls. Does not change active rules, publish data or execute actions.",
			schema: obj(map[string]any{
				"match": map[string]any{"type": "string", "minLength": 1, "description": "match expression to evaluate"},
				"cases": map[string]any{
					"type": "array", "minItems": 1, "maxItems": 20,
					"items": obj(map[string]any{
						"point":    point,
						"expected": map[string]any{"type": "boolean", "description": "optional expected match result, including false"},
					}, []string{"point"}),
				},
			}, []string{"match", "cases"}),
		},
	}
}

func (s *server) callPreview(name string, args map[string]any) (string, bool) {
	switch name {
	case "get_tags_catalog":
		q := url.Values{}
		for _, key := range []string{"driver", "cursor"} {
			if value, exists := args[key]; exists {
				text, ok := value.(string)
				if !ok {
					return "get_tags_catalog requires " + key + " to be a string", true
				}
				if text != "" {
					q.Set(key, text)
				}
			}
		}
		if value, exists := args["limit"]; exists {
			limit, ok := catalogLimit(value)
			if !ok {
				return "get_tags_catalog requires limit to be an integer from 1 to 500", true
			}
			q.Set("limit", strconv.Itoa(limit))
		}
		return s.get("/tags/catalog" + withQuery(q))
	case "preview_rules_batch":
		match, ok := args["match"].(string)
		if !ok || match == "" {
			return "preview_rules_batch requires a non-empty match", true
		}
		cases, ok := args["cases"].([]any)
		if !ok || len(cases) == 0 || len(cases) > 20 {
			return "preview_rules_batch requires cases to contain 1 to 20 samples", true
		}
		for i, value := range cases {
			c, ok := value.(map[string]any)
			if !ok {
				return fmt.Sprintf("preview_rules_batch requires cases[%d] to be an object", i), true
			}
			if point, ok := c["point"].(map[string]any); !ok || point == nil {
				return fmt.Sprintf("preview_rules_batch requires cases[%d].point to be an object", i), true
			}
			if expected, exists := c["expected"]; exists {
				if _, ok := expected.(bool); !ok {
					return fmt.Sprintf("preview_rules_batch requires cases[%d].expected to be a boolean", i), true
				}
			}
		}
		return s.post("/rules/preview/batch", map[string]any{"match": match, "cases": cases})
	}
	return "unknown tool " + name, true
}

func catalogLimit(value any) (int, bool) {
	switch v := value.(type) {
	case int:
		if v < 1 || v > 500 {
			return 0, false
		}
		return v, true
	case float64:
		if math.IsNaN(v) || v < 1 || v > 500 || math.Trunc(v) != v {
			return 0, false
		}
		return int(v), true
	case json.Number:
		n, err := v.Int64()
		if err != nil || n < 1 || n > 500 {
			return 0, false
		}
		return int(n), true
	default:
		return 0, false
	}
}
