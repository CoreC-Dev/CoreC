package main

import (
	"bytes"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"io"
	"net/url"
	"regexp"
	"strings"
)

const (
	maxSafeResponseBytes = 8 << 20
	maxSafeJSONDepth     = 32
)

var (
	mcpSecretKeyRE   = regexp.MustCompile(`(?i)(password|passwd|secret|token|credential|api[-_]?key|private[-_]?key|client[-_]?key|access[-_]?key|authorization|proxy[-_]?authorization|bearer|hmac|cookie|headers)`)
	mcpAuthValueRE   = regexp.MustCompile(`(?i)\b(authorization|proxy-authorization|x-api-key|api-key|cookie|set-cookie)\s*["']?\s*[:=]\s*(?:bearer\s+|basic\s+)?(?:"[^"]*"|'[^']*'|[^\s,;}'"\]]+)`)
	mcpBearerValueRE = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[^\s,;}'"\]]+`)
	mcpCredentialRE  = regexp.MustCompile(`(?i)\b(password|passwd|secret|token|credential|api[-_]?key|private[-_]?key|client[-_]?key|access[-_]?key)\s*["']?\s*[:=]\s*(?:"[^"]*"|'[^']*'|[^\s,;}'"\]]+)`)
	mcpURLUserInfoRE = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^/\s"'<>@]+@`)
	mcpURLQueryRE    = regexp.MustCompile(`(?i)([?&](?:access[-_]?token|token|password|passwd|secret|api[-_]?key|client[-_]?secret|authorization)=)[^&#\s"'<>]+`)
)

// safeMCPResponse sanitizes every value crossing the stdio boundary, including
// JSON embedded in tool and resource text. Numbers in embedded JSON are parsed
// with UseNumber, preserving large integer tokens exactly.
func (s *server) safeMCPResponse(response any) json.RawMessage {
	return s.safeMCPResponseFor(rpcRequest{}, response)
}

func (s *server) safeMCPResponseFor(req rpcRequest, response any) json.RawMessage {
	raw, err := json.Marshal(response)
	if err != nil || len(raw) > maxSafeResponseBytes {
		return safeMCPSerializationError(response)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return safeMCPSerializationError(response)
	}
	if original, ok := response.(rpcResponse); ok && len(original.ID) > 0 {
		if object, ok := value.(map[string]any); ok {
			object["id"] = json.RawMessage(original.ID)
			if original.Error == nil && req.Method == "tools/call" && bytes.Equal(req.ID, original.ID) {
				s.markTagToolResult(req.Params, object)
			}
		}
	}
	safe := s.sanitizeMCPValue(value, 0)
	encoded, err := json.Marshal(safe)
	if err != nil || len(encoded) > maxSafeResponseBytes {
		return safeMCPSerializationError(response)
	}
	return json.RawMessage(encoded)
}

// Only the dispatched tag tools produce these markers. Embedded JSON, including
// strings inside points, always enters the ordinary sanitizer unmarked.
type tagResultJSON map[string]any
type reservedTagPoint map[string]any

func (s *server) markTagToolResult(params json.RawMessage, response map[string]any) {
	var tool struct {
		Name string `json:"name"`
	}
	if jsonv2.Unmarshal(params, &tool) != nil || (tool.Name != "read_tag" && tool.Name != "list_tags") {
		return
	}
	result, _ := response["result"].(map[string]any)
	content, _ := result["content"].([]any)
	if len(result) != 1 || len(content) != 1 { // successful tool results contain only content
		return
	}
	item, _ := content[0].(map[string]any)
	text, ok := item["text"].(string)
	if !ok || item["type"] != "text" {
		return
	}
	decoded, _ := decodeSafeJSON(text)
	body, _ := decoded.(map[string]any)
	tags, _ := body["tags"].(map[string]any)
	if tags == nil {
		return
	}
	for name, child := range tags {
		switch normalizedMCPKey(name) {
		case "error", "last_error", "compile_error", "endpoint":
			if point, ok := child.(map[string]any); ok && s.projectReservedPoint(name, point) {
				tags[name] = reservedTagPoint(point)
			}
		case "secret_set":
			// The configuration presence flag is not a telemetry field.
			tags[name] = redactCredentialValue(child)
		}
	}
	item["text"] = tagResultJSON(body)
}

func (s *server) projectReservedPoint(name string, point map[string]any) bool {
	raw, err := json.Marshal(point)
	if err != nil {
		return false
	}
	p, valid := decodePoint(raw, "")
	if !valid || p.tag != name {
		return false
	}
	// Integer registers may carry fractional engineering values. Only expose
	// scalar telemetry, not free-form text, metadata or nested payloads.
	value := point["value"]
	if n, ok := value.(json.Number); ok && integerBits[p.kind] != 0 {
		if _, finite := finiteFloat(n, "float64"); !finite {
			return false
		}
	} else if !validScalar(p.kind, value) && (value != nil || point["quality"] != json.Number("1")) {
		return false
	}
	if _, text := value.(string); text {
		point["value"] = "[redacted]"
	}
	delete(point, "metadata")
	delete(point, "group")
	for _, key := range []string{"driver", "device"} {
		id, _ := point[key].(string)
		if strings.Contains(id, "//") || (s.secret != "" && strings.Contains(id, s.secret)) {
			point[key] = "[redacted]"
		}
	}
	return true
}

func normalizedMCPKey(key string) string {
	return strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(key, "-", "_"), " ", "_"))
}

func safeMCPSerializationError(response any) json.RawMessage {
	version := "2.0"
	var id json.RawMessage
	if original, ok := response.(rpcResponse); ok {
		if original.JSONRPC != "" {
			version = original.JSONRPC
		}
		id = original.ID
	}
	fallback := rpcResponse{
		JSONRPC: version,
		ID:      id,
		Error:   &rpcError{Code: codeInternalError, Message: "response could not be safely serialized"},
	}
	raw, _ := json.Marshal(fallback)
	return json.RawMessage(raw)
}

func (s *server) sanitizeMCPValue(value any, depth int) any {
	if depth > maxSafeJSONDepth {
		return "[response omitted: nesting limit]"
	}
	switch v := value.(type) {
	case tagResultJSON:
		return s.sanitizeMCPJSON(map[string]any(v), depth+1)
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, child := range v {
			safeKey := s.sanitizeMCPText(key, depth+1)
			normalized := normalizedMCPKey(key)
			point, isPoint := child.(reservedTagPoint)
			switch {
			case isPoint:
				out[safeKey] = s.sanitizeMCPValue(map[string]any(point), depth+1)
			case normalized == "endpoint":
				out[safeKey] = safeMCPEndpoint(child)
			case normalized == "last_error" || normalized == "error" || normalized == "compile_error":
				if depth == 0 && normalized == "error" && protocolErrorObject(child) {
					out[safeKey] = s.sanitizeMCPValue(child, depth+1)
				} else {
					out[safeKey] = safeMCPErrorSummary(child)
				}
			case mcpSecretKeyRE.MatchString(normalized) && normalized != "secret_set":
				out[safeKey] = redactCredentialValue(child)
			default:
				out[safeKey] = s.sanitizeMCPValue(child, depth+1)
			}
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = s.sanitizeMCPValue(v[i], depth+1)
		}
		return out
	case string:
		return s.sanitizeMCPText(v, depth)
	default:
		return v
	}
}

func protocolErrorObject(value any) bool {
	object, ok := value.(map[string]any)
	if !ok {
		return false
	}
	_, hasCode := object["code"]
	_, hasMessage := object["message"]
	return hasCode && hasMessage
}

func safeMCPErrorSummary(value any) any {
	switch v := value.(type) {
	case nil:
		return nil
	case string:
		if v == "" {
			return ""
		}
		return "error details redacted"
	default:
		return "error details redacted"
	}
}

func redactCredentialValue(value any) any {
	switch v := value.(type) {
	case nil, bool:
		return v
	case string:
		if v == "" || v == "<secret:set>" || v == "<secret:unset>" {
			return v
		}
	default:
	}
	return "[redacted]"
}

func safeMCPEndpoint(value any) any {
	switch value.(type) {
	case map[string]any, []any:
		return "[redacted]"
	}
	text, ok := value.(string)
	if !ok || text == "" {
		return value
	}
	candidate := text
	hasScheme := strings.Contains(text, "://")
	if !hasScheme {
		candidate = "//" + text
	}
	parsed, err := url.Parse(candidate)
	if err != nil || parsed.Host == "" || parsed.Opaque != "" {
		return "[redacted]"
	}
	if hasScheme {
		return parsed.Scheme + "://" + parsed.Host
	}
	return parsed.Host
}

func (s *server) sanitizeMCPJSON(value any, depth int) string {
	encoded, err := json.Marshal(s.sanitizeMCPValue(value, depth))
	if err != nil {
		return "[response omitted: serialization failure]"
	}
	return string(encoded)
}

func (s *server) sanitizeMCPText(text string, depth int) string {
	if len(text) > maxSafeResponseBytes {
		return "[response omitted: size limit]"
	}
	if depth > maxSafeJSONDepth {
		return "[response omitted: nesting limit]"
	}
	if text == "<secret:set>" || text == "<secret:unset>" {
		return text
	}
	if structured, ok := decodeSafeJSON(text); ok {
		return s.sanitizeMCPJSON(structured, depth+1)
	}
	if prefix, body, ok := splitStatusBody(text); ok {
		if body[0] != '{' && body[0] != '[' {
			return s.sanitizeMCPPlainText(prefix) + "error details redacted"
		}
		structured, valid := decodeSafeJSON(body)
		if !valid {
			return s.sanitizeMCPPlainText(prefix) + "[response omitted: malformed JSON body]"
		}
		encoded, err := json.Marshal(s.sanitizeMCPValue(structured, depth+1))
		if err != nil {
			return s.sanitizeMCPPlainText(prefix) + "[response omitted: serialization failure]"
		}
		return s.sanitizeMCPPlainText(prefix) + string(encoded)
	}
	if strings.HasPrefix(text, "request failed: ") || strings.HasPrefix(text, "read response failed: ") {
		prefix, _, _ := strings.Cut(text, ": ")
		return prefix + ": error details redacted"
	}
	return s.sanitizeMCPPlainText(text)
}

func (s *server) sanitizeMCPPlainText(text string) string {
	if s.secret != "" {
		text = strings.ReplaceAll(text, s.secret, "[redacted]")
	}
	text = mcpURLUserInfoRE.ReplaceAllString(text, `${1}[redacted]@`)
	text = mcpURLQueryRE.ReplaceAllString(text, `${1}[redacted]`)
	text = mcpAuthValueRE.ReplaceAllString(text, `${1}: [redacted]`)
	text = mcpBearerValueRE.ReplaceAllString(text, `${1} [redacted]`)
	text = mcpCredentialRE.ReplaceAllString(text, `${1}=[redacted]`)
	return text
}

func decodeSafeJSON(text string) (any, bool) {
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, false
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, false
	}
	return value, true
}

func splitStatusBody(text string) (prefix, body string, ok bool) {
	if !strings.HasPrefix(text, "HTTP ") {
		return "", "", false
	}
	marker := strings.Index(text, ": ")
	if marker < 0 {
		return "", "", false
	}
	prefix = text[:marker+2]
	body = strings.TrimSpace(text[marker+2:])
	if body == "" {
		return "", "", false
	}
	return prefix, body, true
}
