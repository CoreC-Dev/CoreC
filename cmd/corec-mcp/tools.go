package main

import (
	"bytes"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// toolDef is one MCP tool: a name, a description, and a JSON Schema for its
// arguments. Control verbs are hidden and non-callable in read-only mode.
type toolDef struct {
	name        string
	title       string
	description string
	schema      map[string]any
	write       bool
	danger      string
	rest        restMapping
}

type restMapping struct {
	Method string `json:"method"`
	Path   string `json:"path"`
}

type toolMetadata struct {
	title  string
	danger string
	rest   restMapping
}

var toolMetadataByName = map[string]toolMetadata{
	"list_drivers":         {title: "List drivers", danger: "none", rest: restMapping{Method: http.MethodGet, Path: "/drivers"}},
	"driver_status":        {title: "Get driver status", danger: "none", rest: restMapping{Method: http.MethodGet, Path: "/drivers/{name}"}},
	"list_tags":            {title: "List latest tag values", danger: "none", rest: restMapping{Method: http.MethodGet, Path: "/tags/snapshot"}},
	"read_tag":             {title: "Read one tag", danger: "none", rest: restMapping{Method: http.MethodGet, Path: "/tags/snapshot"}},
	"list_alerts":          {title: "List alerts", danger: "none", rest: restMapping{Method: http.MethodGet, Path: "/alerts"}},
	"list_paused_drivers":  {title: "List paused drivers", danger: "none", rest: restMapping{Method: http.MethodGet, Path: "/drivers/paused"}},
	"get_configs":          {title: "Get configuration projection", danger: "none", rest: restMapping{Method: http.MethodGet, Path: "/configs/projection"}},
	"validate_configs":     {title: "Validate configuration", danger: "none", rest: restMapping{Method: http.MethodPost, Path: "/configs/validate"}},
	"list_transports":      {title: "List transports", danger: "none", rest: restMapping{Method: http.MethodGet, Path: "/transports"}},
	"transport_status":     {title: "Get transport status", danger: "none", rest: restMapping{Method: http.MethodGet, Path: "/transports/{name}"}},
	"get_stats":            {title: "Get engine statistics", danger: "none", rest: restMapping{Method: http.MethodGet, Path: "/stats"}},
	"list_rules":           {title: "List rules", danger: "none", rest: restMapping{Method: http.MethodGet, Path: "/rules"}},
	"failed_writes":        {title: "List failed writes", danger: "none", rest: restMapping{Method: http.MethodGet, Path: "/write/failed"}},
	"diagnostics_snapshot": {title: "Get diagnostics snapshot", danger: "none", rest: restMapping{Method: http.MethodGet, Path: "/diagnostics/snapshot"}},
	"get_tags_catalog":     {title: "Get configured tag catalog", danger: "none", rest: restMapping{Method: http.MethodGet, Path: "/tags/catalog"}},
	"preview_rules_batch":  {title: "Preview rule cases", danger: "none", rest: restMapping{Method: http.MethodPost, Path: "/rules/preview/batch"}},
	"write_tag":            {title: "Write tag value", danger: "high", rest: restMapping{Method: http.MethodPost, Path: "/write"}},
	"pause_driver":         {title: "Pause driver", danger: "medium", rest: restMapping{Method: http.MethodPost, Path: "/drivers/{name}/pause"}},
	"resume_driver":        {title: "Resume driver", danger: "medium", rest: restMapping{Method: http.MethodPost, Path: "/drivers/{name}/resume"}},
	"ack_alert":            {title: "Acknowledge alert", danger: "medium", rest: restMapping{Method: http.MethodPost, Path: "/alerts/ack"}},
}

func obj(props map[string]any, required []string) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	m := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		m["required"] = required
	}
	return m
}

func strProp(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func (s *server) toolDefinitionSpecs() []toolDef {
	defs := []toolDef{
		{
			name:        "list_drivers",
			description: "List every configured southbound driver with its type, connection state and tag count.",
		},
		{
			name:        "driver_status",
			description: "Report one driver's status including connection state, counters and, when available, can_write, write_route and write_revision. Review the exact target and revision before requesting a write.",
			schema:      obj(map[string]any{"name": strProp("driver name")}, []string{"name"}),
		},
		{
			name:        "list_tags",
			description: "List cached points with device, quality and timestamp. Filter by exact driver/device and tag substring. A partial snapshot (complete:false) cannot establish uniqueness or absence; cached data is not a live read.",
			schema: obj(map[string]any{
				"driver": strProp("optional exact driver name"),
				"device": strProp("optional exact nonblank device name"),
				"tag":    strProp("optional tag name substring"),
				"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": maxTagList, "description": "Optional maximum rows after filtering (1–50). Omit for the existing client default. Check matched, returned and complete before drawing conclusions."},
			}, nil),
		},
		{
			name:        "read_tag",
			description: "Read a cached point by exact driver and tag; specify device if ambiguous. Check quality, timestamp and staleness. A partial snapshot (complete:false) cannot establish uniqueness or absence.",
			schema: obj(map[string]any{
				"driver": strProp("exact driver name"),
				"device": strProp("optional exact nonblank device name"),
				"tag":    strProp("exact tag name"),
			}, []string{"driver", "tag"}),
		},
		{
			name:        "list_alerts",
			description: "List active alerts with their key, message, occurrence count and acknowledgement state, optionally filtered by driver.",
			schema: obj(map[string]any{
				"driver": strProp("optional driver name to filter by"),
			}, nil),
		},
		{
			name:        "list_paused_drivers",
			description: "List drivers whose collection is currently paused.",
		},
		{
			// Config verbs are read-only: get_configs and validate_configs;
			// applying changes is not exposed.
			name:        "get_configs",
			description: "Read the running configuration as a secret-free projection (GET /configs/projection): global settings, drivers, transports and rules with structure intact, while every credential is replaced by a placeholder and named in redacted. Applying a change is not exposed here.",
			schema: obj(map[string]any{
				"scope": strProp("optional: all (default), global, drivers, transports, or rules"),
				"name":  strProp("optional: restrict drivers, transports or rules to one entity name"),
			}, nil),
		},
		{
			name:        "list_transports",
			description: "List every configured northbound transport with its type, connection state, publish/failure counters and queue depth.",
		},
		{
			name:        "transport_status",
			description: "Report one transport's status: connection state, published/failed counts, queue depth, dropped commands and last publish time.",
			schema:      obj(map[string]any{"name": strProp("transport name")}, []string{"name"}),
		},
		{
			name:        "get_stats",
			description: "Engine-wide counters: status, uptime, driver/transport/rule counts, read/publish/error/drop totals and points per second.",
		},
		{
			name:        "list_rules",
			description: "List runtime rules with match, action, target, mirror targets, continue, priority, disabled and counters. Missing fields are unknown. Rule intent and counters do not prove delivery.",
		},
		{
			name:        "failed_writes",
			description: "List dead letters by driver, tag or source (engine or ingress). This is not a receipt for a particular write and cannot prove its outcome.",
			schema: obj(map[string]any{
				"driver": strProp("optional driver name to filter by"),
				"tag":    strProp("optional tag name to filter by"),
				"source": strProp("optional: engine (default) or ingress"),
			}, nil),
		},
		{
			name:        "diagnostics_snapshot",
			description: "Collect bounded status, scheduler, latest-value, alert, rule-counter, dead-letter, write-history, latency and data-age evidence. Logs are reported unavailable because the log stream has no retained historical snapshot.",
			schema: obj(map[string]any{
				"driver":    strProp("optional driver name"),
				"transport": strProp("optional transport name"),
				"tag":       strProp("optional tag name"),
				"since":     strProp("optional RFC 3339 start of the observation window"),
				"until":     strProp("optional RFC 3339 end of the observation window"),
				"include":   strProp("optional comma list: stats (engine_stats), driver_status, transport_status, engine_stats, scheduler_health, tag_value, alerts, rules, dlq (dead_letters), dead_letters, write_history, logs, latency, data_age"),
				"limit":     map[string]any{"type": "integer", "description": "optional per-kind cap (default 50, max 200)"},
			}, nil),
		},
		{
			name:        "validate_configs",
			description: "Dry-run a configuration without applying it. Only a structured validation verdict establishes valid or invalid. A failed request is not a verdict; error details are withheld.",
			schema: obj(map[string]any{
				"payload": strProp("full configuration as YAML text"),
			}, []string{"payload"}),
		},
	}
	defs = append(defs, previewToolDefs()...)

	if s.write {
		defs = append(defs,
			toolDef{
				name:        "write_tag",
				description: "Request one reviewed write. Requires current route, complete target evidence, explicit units and the reviewed revision. MCP -allow-write is not human approval. Check outcome and request_id: confirmed is a driver acknowledgement, not readback; never automatically retry, especially if unknown.",
				schema: obj(map[string]any{
					"driver":         strProp("exact driver name"),
					"device":         strProp("exact nonblank device name; required for device-tag, forbidden for driver-tag"),
					"tag":            strProp("exact tag name"),
					"type":           strProp("data type: bool, int8, int16, int32, int64, uint8, uint16, uint32, uint64, float32, float64, string, bytes"),
					"value":          map[string]any{"description": "typed JSON scalar; exact integer token for integers, canonical base64 for bytes"},
					"raw":            map[string]any{"type": "boolean", "description": "true: raw device units; false: engineering units with inverse scale/offset"},
					"write_revision": strProp("write_revision from the reviewed driver status; never substitute a newer revision"),
				}, []string{"driver", "tag", "type", "value", "raw", "write_revision"}),
				write: true,
			},
			toolDef{
				name:        "pause_driver",
				description: "Pause future collection scheduling; in-flight reads may still complete. Requires verified driver identity. MCP refuses name-only control.",
				schema:      obj(map[string]any{"name": strProp("driver name")}, []string{"name"}),
				write:       true,
			},
			toolDef{
				name:        "resume_driver",
				description: "Resume scheduling for a verified paused driver; this does not prove data has resumed. MCP refuses name-only control.",
				schema:      obj(map[string]any{"name": strProp("driver name")}, []string{"name"}),
				write:       true,
			},
			toolDef{
				name:        "ack_alert",
				description: "Acknowledge a verified active alert occurrence, not recovery. MCP refuses key-only control.",
				schema:      obj(map[string]any{"key": strProp("alert key")}, []string{"key"}),
				write:       true,
			},
		)
	}

	for i := range defs {
		metadata, ok := toolMetadataByName[defs[i].name]
		if !ok {
			panic("missing tool contract metadata for " + defs[i].name)
		}
		defs[i].title = metadata.title
		defs[i].danger = metadata.danger
		defs[i].rest = metadata.rest
	}

	return defs
}

func (s *server) toolDefs() []map[string]any {
	defs := s.toolDefinitionSpecs()
	out := make([]map[string]any, 0, len(defs))
	for _, d := range defs {
		in := d.schema
		if in == nil {
			in = obj(nil, nil)
		}
		out = append(out, map[string]any{
			"name":        d.name,
			"title":       d.title,
			"description": d.description,
			"inputSchema": in,
		})
	}
	return out
}

func (s *server) findTool(name string) (toolDef, bool) {
	for _, t := range s.toolDefinitionSpecs() {
		if t.name == name {
			return t, true
		}
	}
	return toolDef{}, false
}

// Check selectors before building a URL or command. A malformed optional
// filter must not silently broaden a query.
func (d toolDef) validate(args map[string]any) string {
	props, _ := d.schema["properties"].(map[string]any)
	required, _ := d.schema["required"].([]string)
	for _, key := range required {
		if args[key] == nil {
			return "missing " + key
		}
	}
	for key, value := range args {
		prop, ok := props[key].(map[string]any)
		if !ok {
			return "unknown argument"
		}
		switch prop["type"] {
		case "string":
			if text, ok := value.(string); !ok || strings.TrimSpace(text) == "" {
				return "invalid " + key
			}
		case "boolean":
			if _, ok := value.(bool); !ok {
				return "invalid " + key
			}
		}
	}
	return ""
}

// handleToolCall validates the envelope, then dispatches. Unknown tool names
// (including control verbs while read-only) are invalid-params errors, so a
// read-only server is indistinguishable from one that never had them.
func (s *server) handleToolCall(req rpcRequest) any {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		Meta      json.RawMessage `json:"_meta"`
	}
	if err := jsonv2.Unmarshal(req.Params, &p, jsonv2.RejectUnknownMembers(true)); err != nil || p.Name == "" {
		return s.fail(req.ID, codeInvalidParams, "tools/call requires name and arguments")
	}
	args := map[string]any{}
	if len(p.Arguments) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(p.Arguments))
		decoder.UseNumber()
		if err := decoder.Decode(&args); err != nil || args == nil {
			return s.fail(req.ID, codeInvalidParams, "arguments must be an object")
		}
	}
	def, ok := s.findTool(p.Name)
	if !ok {
		return s.fail(req.ID, codeInvalidParams, fmt.Sprintf("unknown tool %q", p.Name))
	}

	text, isErr := s.runTool(def, args)
	result := map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
	}
	if isErr {
		result["isError"] = true
	}
	return s.ok(req.ID, result)
}

func (s *server) callTool(name string, args map[string]any) (string, bool) {
	def, ok := s.findTool(name)
	if !ok {
		return "unknown tool " + name, true
	}
	return s.runTool(def, args)
}

func (s *server) runTool(def toolDef, args map[string]any) (string, bool) {
	name := def.name
	if why := def.validate(args); why != "" {
		if def.write {
			return unsent(why)
		}
		return name + ": " + why, true
	}
	switch name {
	case "get_tags_catalog", "preview_rules_batch":
		return s.callPreview(name, args)
	case "list_transports", "transport_status", "get_stats", "list_rules", "failed_writes", "diagnostics_snapshot":
		return s.callEvidence(name, args)
	case "get_configs", "validate_configs":
		return s.callConfig(name, args)
	case "list_drivers", "driver_status", "list_tags", "read_tag", "list_alerts", "list_paused_drivers":
		return s.callCoreRead(name, args)
	case "write_tag", "pause_driver", "resume_driver", "ack_alert":
		return s.callControl(name, args)
	default:
		return "unknown tool " + name, true
	}
}

func (s *server) callCoreRead(name string, args map[string]any) (string, bool) {
	switch name {
	case "list_drivers":
		return s.get("/drivers")
	case "driver_status":
		return s.get("/drivers/" + url.PathEscape(argStr(args, "name")))
	case "list_tags", "read_tag":
		return s.tagResults(args, name == "read_tag")
	case "list_alerts":
		q := url.Values{}
		if d := argStr(args, "driver"); d != "" {
			q.Set("driver", d)
		}
		text, bad := s.get("/alerts" + withQuery(q))
		if bad {
			return text, true
		}
		return scopedAlerts(text, q.Get("driver"))
	case "list_paused_drivers":
		return s.get("/drivers/paused")
	default:
		return "unknown tool " + name, true
	}
}

// callEvidence answers the read-only evidence verbs: transport, rule and
// statistic listings plus the bounded diagnostics bundle.
func (s *server) callEvidence(name string, args map[string]any) (string, bool) {
	switch name {
	case "list_transports":
		return s.get("/transports")
	case "transport_status":
		name := argStr(args, "name")
		if name == "" {
			return "transport_status requires a non-empty name", true
		}
		return s.get("/transports/" + url.PathEscape(name))
	case "get_stats":
		return s.get("/stats")
	case "list_rules":
		return s.get("/rules")
	case "failed_writes":
		q := url.Values{}
		for _, key := range []string{"driver", "tag", "source"} {
			if v := argStr(args, key); v != "" {
				q.Set(key, v)
			}
		}
		text, bad := s.get("/write/failed" + withQuery(q))
		if bad {
			return text, true
		}
		return scopedFailures(text, q.Get("driver"), q.Get("tag"))
	case "diagnostics_snapshot":
		q := url.Values{}
		for _, key := range []string{"driver", "transport", "tag", "since", "until", "include"} {
			if v := argStr(args, key); v != "" {
				q.Set(key, v)
			}
		}
		if v, exists := args["limit"]; exists {
			limit, ok := catalogLimit(v)
			if !ok || limit > 200 {
				return "diagnostics_snapshot requires an integer limit from 1 to 200", true
			}
			q.Set("limit", strconv.Itoa(limit))
		}
		return s.get("/diagnostics/snapshot" + withQuery(q))
	}
	return "unknown tool " + name, true
}

func (s *server) callConfig(name string, args map[string]any) (string, bool) {
	switch name {
	case "get_configs":
		// The projection is JSON: structure without secrets. /configs/raw
		// (plaintext credentials) is deliberately not reachable from here.
		path := "/configs/projection?scope=all"
		if scope := argStr(args, "scope"); scope != "" {
			path = "/configs/projection?scope=" + url.QueryEscape(scope)
		}
		if name := argStr(args, "name"); name != "" {
			path += "&name=" + url.QueryEscape(name)
		}
		return s.get(path)
	case "validate_configs":
		body, _ := json.Marshal(map[string]string{"payload": argStr(args, "payload")})
		return validationVerdict(s.exchange(http.MethodPost, "/configs/validate", body))
	}
	return "unknown tool " + name, true
}

func argStr(args map[string]any, key string) string {
	text, _ := args[key].(string)
	return text
}

func withQuery(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	return "?" + q.Encode()
}

func (s *server) get(path string) (string, bool) {
	return s.exchange(http.MethodGet, path, nil).result()
}
