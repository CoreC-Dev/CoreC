package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// toolDef is one MCP tool: a name, a description, and a JSON Schema for its
// arguments. write marks control verbs that are hidden entirely in read-only
// mode -- the listing itself is the authorization.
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
	"list_tags":            {title: "List latest tag values", danger: "none", rest: restMapping{Method: http.MethodGet, Path: "/tags"}},
	"read_tag":             {title: "Read one tag", danger: "none", rest: restMapping{Method: http.MethodGet, Path: "/tags"}},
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
			description: "Report one driver's status: connection state, last read/error, tag count and error/reconnect counters.",
			schema:      obj(map[string]any{"name": strProp("driver name")}, []string{"name"}),
		},
		{
			name:        "list_tags",
			description: "List the latest collected values (value, type, quality, timestamp) of configured points, optionally filtered by driver or tag name substring.",
			schema: obj(map[string]any{
				"driver": strProp("optional driver name to filter by"),
				"tag":    strProp("optional tag name substring to filter by"),
			}, nil),
		},
		{
			name:        "read_tag",
			description: "Return the latest cached value of one point on one driver.",
			schema: obj(map[string]any{
				"driver": strProp("driver name"),
				"tag":    strProp("tag (point) name"),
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
			description: "List configured rules with their match expression, action, priority, enabled state and hit/miss counters.",
		},
		{
			name:        "failed_writes",
			description: "List write commands that failed after all retries (dead letters), optionally filtered by driver, tag or source (engine or ingress).",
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
			description: "Dry-run a candidate configuration against CoreC's validator without applying it (POST /configs/validate). Reports valid/invalid plus a fixed error summary; detailed error text is withheld from MCP output.",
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
				description: "Write a value to a point. The engine enforces per-tag write protection and device write pacing: a read-only point, or a write inside the pacing window, is refused with the reason rather than queued.",
				schema: obj(map[string]any{
					"driver": strProp("driver name"),
					"tag":    strProp("tag (point) name"),
					"type":   strProp("data type: bool, int8, int16, int32, int64, uint8, uint16, uint32, uint64, float32, float64, string, bytes"),
					"value":  map[string]any{"description": "value to write, matching the declared type"},
					"raw":    map[string]any{"type": "boolean", "description": "optional: skip scale/offset inversion and write the raw device value"},
				}, []string{"driver", "tag", "type", "value"}),
				write: true,
			},
			toolDef{
				name:        "pause_driver",
				description: "Pause a driver's collection. The connection is kept; no data points are produced until resumed.",
				schema:      obj(map[string]any{"name": strProp("driver name")}, []string{"name"}),
				write:       true,
			},
			toolDef{
				name:        "resume_driver",
				description: "Resume a paused driver's collection.",
				schema:      obj(map[string]any{"name": strProp("driver name")}, []string{"name"}),
				write:       true,
			},
			toolDef{
				name:        "ack_alert",
				description: "Acknowledge an active alert by key (the key is returned by list_alerts). Acknowledgement does not clear it; only silence for the active window does.",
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

func (s *server) hasTool(name string) bool {
	for _, t := range s.toolDefs() {
		if t["name"] == name {
			return true
		}
	}
	return false
}

// handleToolCall validates the envelope, then dispatches. Unknown tool names
// (including control verbs while read-only) are invalid-params errors, so a
// read-only server is indistinguishable from one that never had them.
func (s *server) handleToolCall(req rpcRequest) any {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil || p.Name == "" {
		return s.fail(req.ID, codeInvalidParams, "tools/call requires name and arguments")
	}
	args := map[string]any{}
	if len(p.Arguments) > 0 && string(p.Arguments) != "null" {
		decoder := json.NewDecoder(bytes.NewReader(p.Arguments))
		decoder.UseNumber()
		if err := decoder.Decode(&args); err != nil {
			return s.fail(req.ID, codeInvalidParams, "arguments must be an object: "+err.Error())
		}
	}
	if !s.hasTool(p.Name) {
		return s.fail(req.ID, codeInvalidParams, fmt.Sprintf("unknown tool %q", p.Name))
	}

	text, isErr := s.callTool(p.Name, args)
	result := map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
	}
	if isErr {
		result["isError"] = true
	}
	return s.ok(req.ID, result)
}

func (s *server) callTool(name string, args map[string]any) (string, bool) {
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
	case "list_tags":
		q := url.Values{}
		if d := argStr(args, "driver"); d != "" {
			q.Set("driver", d)
		}
		if t := argStr(args, "tag"); t != "" {
			q.Set("tag", t)
		}
		return s.get("/tags" + withQuery(q))
	case "read_tag":
		driver, tag := argStr(args, "driver"), argStr(args, "tag")
		if driver == "" || tag == "" {
			return "read_tag requires non-empty driver and tag", true
		}
		q := url.Values{}
		q.Set("driver", driver)
		q.Set("tag", tag)
		text, isErr := s.get("/tags" + withQuery(q))
		if isErr {
			return text, true
		}
		return exactTag(text, driver, tag), false
	case "list_alerts":
		q := url.Values{}
		if d := argStr(args, "driver"); d != "" {
			q.Set("driver", d)
		}
		return s.get("/alerts" + withQuery(q))
	case "list_paused_drivers":
		return s.get("/drivers/paused")
	default:
		return "unknown tool " + name, true
	}
}

func (s *server) callControl(name string, args map[string]any) (string, bool) {
	switch name {
	case "write_tag":
		body := map[string]any{
			"driver": argStr(args, "driver"),
			"tag":    argStr(args, "tag"),
			"type":   argStr(args, "type"),
			"value":  args["value"],
		}
		if v, ok := args["raw"].(bool); ok {
			body["raw"] = v
		}
		return s.post("/write", body)
	case "pause_driver":
		return s.post("/drivers/"+url.PathEscape(argStr(args, "name"))+"/pause", nil)
	case "resume_driver":
		return s.post("/drivers/"+url.PathEscape(argStr(args, "name"))+"/resume", nil)
	case "ack_alert":
		return s.post("/alerts/ack", map[string]any{"key": argStr(args, "key")})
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
		return s.get("/write/failed" + withQuery(q))
	case "diagnostics_snapshot":
		q := url.Values{}
		for _, key := range []string{"driver", "transport", "tag", "since", "until", "include"} {
			if v := argStr(args, key); v != "" {
				q.Set(key, v)
			}
		}
		if limit := argInt(args, "limit"); limit > 0 {
			q.Set("limit", strconv.Itoa(limit))
		}
		return s.get("/diagnostics/snapshot" + withQuery(q))
	}
	return "unknown tool " + name, true
}

// callConfig answers the config-inspection verbs: read the running config as
// YAML, or dry-run a candidate through the server's validator. Applying
// changes is not exposed.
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
		payload := argStr(args, "payload")
		if payload == "" {
			return "validate_configs requires a non-empty payload", true
		}
		// Dry run: the server parses and checks but keeps no copy. An INVALID
		// config comes back as 400 {"error":...,"valid":false} -- that is this
		// tool's result, not this tool failing. post() marks every non-2xx as
		// isErr, which would make the agent retry a config it should fix, so a
		// 400 is downgraded to a plain answer carrying the validation verdict;
		// the stdio egress sanitizer replaces free-form error detail. Any
		// other status (401/429/5xx) stays in the error channel: those are "the
		// call did not happen", not "here is your verdict".
		text, bad := s.post("/configs/validate", map[string]any{"payload": payload})
		if bad && strings.HasPrefix(text, "HTTP 400") {
			return text, false
		}
		return text, bad
	}
	return "unknown tool " + name, true
}

// argInt accepts the lossless JSON number used at the MCP boundary.
func argInt(args map[string]any, key string) int {
	switch v := args[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case json.Number:
		n, err := v.Int64()
		if err != nil {
			return 0
		}
		return int(n)
	default:
		return 0
	}
}

func argStr(args map[string]any, key string) string {
	v, ok := args[key]
	if !ok || v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return t
	default:
		b, err := json.Marshal(t)
		if err != nil {
			return ""
		}
		return string(b)
	}
}

func withQuery(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	return "?" + q.Encode()
}

func (s *server) get(path string) (string, bool) {
	req, err := http.NewRequest(http.MethodGet, s.base+path, http.NoBody)
	if err != nil {
		return err.Error(), true
	}
	return s.do(req)
}

func (s *server) post(path string, body any) (string, bool) {
	var rdr io.Reader = http.NoBody
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err.Error(), true
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(http.MethodPost, s.base+path, rdr)
	if err != nil {
		return err.Error(), true
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return s.do(req)
}

// do performs one authenticated request. Non-2xx responses retain their HTTP
// status and validation shape; the stdio egress sanitizer withholds free-form
// error details while preserving the distinction between client and server
// failures.
func (s *server) do(req *http.Request) (string, bool) {
	req.Header.Set("Authorization", "Bearer "+s.secret)
	resp, err := s.client.Do(req)
	if err != nil {
		return "request failed: " + err.Error(), true
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "read response failed: " + err.Error(), true
	}
	text := strings.TrimSpace(string(body))
	if text == "" {
		text = "(empty body)"
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Sprintf("HTTP %d %s: %s", resp.StatusCode, http.StatusText(resp.StatusCode), text), true
	}
	return text, false
}

// exactTag narrows a GET /tags substring result to the single point the caller
// named. The REST endpoint matches the tag parameter as a SUBSTRING, so without
// this filter read_tag("temp") would also return "temp_in" and "temp_out" -- and
// the agent would silently reason about the wrong values.
//
// An unparseable body, or a match whose driver differs, is passed through
// unchanged: the adapter relays what the engine said, it does not turn a
// response into a prettier lie.
func exactTag(raw, driver, tag string) string {
	var body struct {
		Tags map[string]json.RawMessage `json:"tags"`
	}
	if err := json.Unmarshal([]byte(raw), &body); err != nil || body.Tags == nil {
		return raw
	}
	want, ok := body.Tags[tag]
	if !ok {
		return raw
	}
	var identity struct {
		Driver string `json:"driver"`
	}
	if err := json.Unmarshal(want, &identity); err != nil || (identity.Driver != "" && identity.Driver != driver) {
		return raw
	}
	out := map[string]any{"tags": map[string]json.RawMessage{tag: want}}
	b, err := json.Marshal(out)
	if err != nil {
		return raw
	}
	return string(b)
}
