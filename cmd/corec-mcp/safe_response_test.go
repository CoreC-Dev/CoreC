package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSafeMCPResponseSanitizesEmbeddedJSONAndPreservesTelemetry(t *testing.T) {
	const knownSecret = "synthetic-api-secret"
	s := &server{secret: knownSecret}
	body := `{"endpoint":"opc.tcp://user:endpoint-password@example.test:4840/private/path?token=query-secret#fragment","last_error":"dial failed Authorization: Bearer error-secret","value":9007199254740993,"state":"RUNNING","headers":{"Authorization":"Bearer header-secret"},"alert":{"value":{"password":"alert-secret","state":"RUNNING"}}}`
	response := s.ok(json.RawMessage(`1`), map[string]any{
		"content": []map[string]any{{"type": "text", "text": body}},
	})
	raw := s.safeMCPResponse(response)
	if strings.Contains(string(raw), knownSecret) || strings.Contains(string(raw), "endpoint-password") || strings.Contains(string(raw), "query-secret") || strings.Contains(string(raw), "error-secret") || strings.Contains(string(raw), "header-secret") || strings.Contains(string(raw), "alert-secret") {
		t.Fatalf("credential material survived safe egress: %s", raw)
	}
	var outer struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &outer); err != nil || len(outer.Result.Content) != 1 {
		t.Fatalf("safe response decode = %v, %+v", err, outer)
	}
	var projected map[string]any
	decoder := json.NewDecoder(strings.NewReader(outer.Result.Content[0].Text))
	decoder.UseNumber()
	if err := decoder.Decode(&projected); err != nil {
		t.Fatal(err)
	}
	if projected["endpoint"] != "opc.tcp://example.test:4840" {
		t.Errorf("endpoint projection = %v", projected["endpoint"])
	}
	if projected["last_error"] != "error details redacted" {
		t.Errorf("last_error = %v", projected["last_error"])
	}
	if projected["value"] != json.Number("9007199254740993") {
		t.Errorf("large integer changed: %#v", projected["value"])
	}
	if projected["state"] != "RUNNING" {
		t.Errorf("ordinary telemetry string changed: %v", projected["state"])
	}
	if projected["headers"] != "[redacted]" {
		t.Errorf("headers = %v", projected["headers"])
	}
	alert := projected["alert"].(map[string]any)
	alertValue := alert["value"].(map[string]any)
	if alertValue["password"] != "[redacted]" || alertValue["state"] != "RUNNING" {
		t.Errorf("nested alert value = %#v", alertValue)
	}
}

func TestServeReservedTagNames(t *testing.T) {
	const maxUint64 = "18446744073709551615"
	point := samplePoint("plc", "A", "error", "uint64", maxUint64)
	point = strings.Replace(point, `"quality":0`, `"quality":2,"is_stale":true,"metadata":{"password":"private-password","error":"private-error","id":"private-id","endpoint":"https://private-host/private-path","note":"Bearer private-token"}`, 1)
	endpoint := samplePoint("plc", "A", "endpoint", "int16", "3.5")
	endpoint = strings.Replace(endpoint, `"group":""`, `"group":"Authorization: Bearer private-group","metadata":{"headers":"private-header"}`, 1)
	srv, _ := fakeCoreC(t, 200, sampleSnapshot("plc", point, endpoint,
		samplePoint("plc", "B", "error", "int16", "5"),
		samplePoint("plc", "A", "Last-Error", "int16", "3"),
		samplePoint("plc", "A", "compile_error", "bool", "true")))
	s := &server{base: srv.URL, client: srv.Client(), secret: "sekrit"}
	text, bad := stdioTool(t, s, "read_tag", `{"driver":"plc","device":"A","tag":"error"}`)
	var result snapshotResult
	if bad || strings.Contains(text, "private-") || json.Unmarshal([]byte(text), &result) != nil || len(result.Tags) != 1 {
		t.Fatalf("unsafe or missing read result: %s", text)
	}
	p := result.Tags["error"]
	if p.Driver != "plc" || p.Device != "A" || p.Tag != "error" || string(p.Value) != maxUint64 || p.Quality != 2 || !p.Stale || p.Timestamp != "2026-01-01T00:00:00.123456789Z" {
		t.Fatalf("lost point identity, value or freshness: %s", text)
	}
	text, bad = stdioTool(t, s, "list_tags", `{"driver":"plc","device":"A"}`)
	if bad || strings.Contains(text, "private-") || json.Unmarshal([]byte(text), &result) != nil || len(result.Tags) != 4 {
		t.Fatalf("unsafe or missing list result: %s", text)
	}
	for name, want := range map[string]string{"error": maxUint64, "endpoint": "3.5", "Last-Error": "3", "compile_error": "true"} {
		if p := result.Tags[name]; p.Tag != name || string(p.Value) != want {
			t.Errorf("lost %q: %s", name, text)
		}
	}
}

func TestServeReservedTagRedaction(t *testing.T) {
	for _, tc := range []struct{ name, kind, value string }{
		{"error", "uint64", `{"value":1,"error":"private-detail"}`},
		{"endpoint", "int16", `{"password":"private-password"}`},
		{"error", "string", `"dial failed private-text"`},
		{"endpoint", "string", `"https://user:private-password@example.test/private-path"`},
		{"api_key", "string", `"private-credential"`},
		{"password", "uint64", `123456789`},
		{"secret_set", "string", `"private-flag"`},
	} {
		point := samplePoint("plc", "A", tc.name, tc.kind, tc.value)
		srv, _ := fakeCoreC(t, 200, sampleSnapshot("plc", point))
		s := &server{base: srv.URL, client: srv.Client(), secret: "sekrit"}
		text, bad := stdioTool(t, s, "read_tag", `{"driver":"plc","tag":"`+tc.name+`"}`)
		if bad || strings.Contains(text, "private-") || strings.Contains(text, `"value":123456789`) || !strings.Contains(text, "redacted") {
			t.Errorf("unsafe %s result: %s", tc.name, text)
		}
	}
}

func TestServeReservedTagRequiresActualTool(t *testing.T) {
	point := samplePoint("plc", "A", "error", "int16", "3377")
	endpoint := samplePoint("plc", "A", "endpoint", "string", `"private-url"`)
	body := `{"complete":true,"matched":2,"returned":2,"source":"/tags/snapshot","tags":{"error":` + point + `,"endpoint":` + endpoint + `}}`
	srv, _ := fakeCoreC(t, 200, body)
	s := &server{base: srv.URL, client: srv.Client(), secret: "sekrit"}
	text, bad := stdioTool(t, s, "get_stats", `{}`)
	if bad || !strings.Contains(text, `"error":"error details redacted"`) || strings.Contains(text, "3377") || strings.Contains(text, "private-url") {
		t.Fatalf("unrelated tool received tag exception: %s", text)
	}
	if text, bad = stdioTool(t, s, "read_tag", `{"driver":"plc","tag":"error"}`); !bad || strings.Contains(text, "3377") || strings.Contains(text, "private-url") {
		t.Fatalf("malformed snapshot treated as evidence: %s", text)
	}
}

func TestSafeMCPReservedTagRejectsUnverifiedPoints(t *testing.T) {
	s := &server{secret: "sekrit"}
	var req rpcRequest
	if err := json.Unmarshal([]byte(rpcTool("read_tag", `{"driver":"plc","tag":"error"}`)), &req); err != nil {
		t.Fatal(err)
	}
	point := samplePoint("plc", "A", "error", "int16", "3377")
	for _, tc := range []struct {
		point string
		bad   bool
	}{
		{point, true},
		{strings.Replace(point, `"tag":"error"`, `"tag":"other"`, 1), false},
		{strings.Replace(point, `"quality":0`, `"quality":4`, 1), false},
		{strings.Replace(point, `"quality":0`, `"quality":0,"message":"private-message"`, 1), false},
		{`{"tag":"error","value":3377}`, false},
		{`"private-text"`, false},
	} {
		result := map[string]any{"content": []map[string]any{{"type": "text", "text": `{"tags":{"error":` + tc.point + `}}`}}}
		if tc.bad {
			result["isError"] = true
		}
		text, bad := toolResult(t, s.safeMCPResponseFor(req, s.ok(req.ID, result)))
		if bad != tc.bad || text != `{"tags":{"error":"error details redacted"}}` {
			t.Errorf("unverified point exposed: %s", text)
		}
	}
}

func TestSafeMCPResponsePreservesJSONRPCErrorEnvelope(t *testing.T) {
	const knownSecret = "rpc-secret"
	s := &server{secret: knownSecret}
	raw := s.safeMCPResponse(s.fail(json.RawMessage(`"rpc-secret"`), codeInvalidParams, "unknown tool "+knownSecret))
	var response struct {
		JSONRPC string `json:"jsonrpc"`
		ID      string `json:"id"`
		Error   *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Data    any    `json:"data"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	if response.JSONRPC != "2.0" || response.ID != "rpc-secret" || response.Error == nil || response.Error.Code != codeInvalidParams {
		t.Fatalf("JSON-RPC id/error shape/code changed: %s", raw)
	}
	if strings.Contains(response.Error.Message, knownSecret) {
		t.Fatalf("known secret survived in JSON-RPC message: %s", response.Error.Message)
	}
}

func TestServeSanitizesResourcesAndValidationErrors(t *testing.T) {
	const knownSecret = "synthetic-api-secret"
	mux := http.NewServeMux()
	mux.HandleFunc("/configs/projection", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"endpoint":"https://user:url-password@example.test/private?access_token=url-token","api":{"secret":"<secret:set>","empty_secret":"<secret:unset>","secret_set":true},"value":9007199254740993}`)
	})
	mux.HandleFunc("/configs/validate", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"valid":false,"error":"rejected `+knownSecret+`"}`)
	})
	backend := httptest.NewServer(mux)
	defer backend.Close()

	s := &server{base: backend.URL, secret: knownSecret, client: backend.Client()}
	requests := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"corec://config/projection"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"validate_configs","arguments":{"payload":"candidate"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"prompts/get","params":{"name":"diagnose_no_data","arguments":{"driver":"` + knownSecret + `"}}}`,
	}, "\n") + "\n"
	var output bytes.Buffer
	if err := s.serve(strings.NewReader(requests), &output); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), knownSecret) || strings.Contains(output.String(), "url-password") || strings.Contains(output.String(), "url-token") {
		t.Fatalf("resource, tool, or prompt egress leaked a credential: %s", output.String())
	}
	lines := bufio.NewScanner(&output)
	var responses []map[string]any
	for lines.Scan() {
		var response map[string]any
		decoder := json.NewDecoder(strings.NewReader(lines.Text()))
		decoder.UseNumber()
		if err := decoder.Decode(&response); err != nil {
			t.Fatal(err)
		}
		responses = append(responses, response)
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	if len(responses) != 3 {
		t.Fatalf("got %d stdio responses", len(responses))
	}
	resourceResult := responses[0]["result"].(map[string]any)
	resourceText := resourceResult["contents"].([]any)[0].(map[string]any)["text"].(string)
	var projection map[string]any
	if err := json.Unmarshal([]byte(resourceText), &projection); err != nil {
		t.Fatalf("resource projection is not valid JSON: %v (%s)", err, resourceText)
	}
	apiProjection := projection["api"].(map[string]any)
	if apiProjection["secret"] != "<secret:set>" || apiProjection["empty_secret"] != "<secret:unset>" || apiProjection["secret_set"] != true {
		t.Fatalf("configuration projection placeholders drifted: %#v", apiProjection)
	}
	validateResult := responses[1]["result"].(map[string]any)
	if validateResult["isError"] == true {
		t.Fatal("HTTP 400 validation verdict became a failed MCP call")
	}
	content := validateResult["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(content, "\"valid\":false") || !strings.Contains(content, "error details redacted") {
		t.Fatalf("validation verdict/error summary lost: %s", content)
	}
}

func TestSafeMCPResponseSizeFailureRetainsRequestID(t *testing.T) {
	s := &server{}
	response := s.ok(json.RawMessage(`7`), map[string]any{"oversized": strings.Repeat("x", maxSafeResponseBytes)})
	raw := s.safeMCPResponse(response)
	var decoded struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Error   *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.JSONRPC != "2.0" || decoded.ID != 7 || decoded.Error == nil || decoded.Error.Code != codeInternalError {
		t.Fatalf("size failure lost JSON-RPC correlation or error code: %s", raw)
	}
}

func TestSafeMCPResponseBoundsNestingAndRejectsMalformedStructuredBody(t *testing.T) {
	s := &server{secret: "bounded-secret"}
	deep := strings.Repeat("[", maxSafeJSONDepth+8) + `"bounded-secret"` + strings.Repeat("]", maxSafeJSONDepth+8)
	response := s.ok(json.RawMessage(`1`), map[string]any{"content": []map[string]string{{"text": deep}}})
	raw := s.safeMCPResponse(response)
	if strings.Contains(string(raw), "bounded-secret") {
		t.Fatalf("depth-limited text leaked a secret: %s", raw)
	}
	malformed := `HTTP 503 Service Unavailable: {"error":"bounded-secret"`
	sanitized := s.sanitizeMCPText(malformed, 0)
	if strings.Contains(sanitized, "bounded-secret") || !strings.Contains(sanitized, "malformed JSON body") {
		t.Fatalf("malformed JSON fallback = %q", sanitized)
	}
}

func TestSafeMCPEndpointProjectsOnlyOrigin(t *testing.T) {
	for raw, want := range map[string]string{
		"opc.tcp://alice:password@plc.example:4840/private?token=secret#fragment": "opc.tcp://plc.example:4840",
		"broker.example:1883/private": "broker.example:1883",
		"https://[malformed/private":  "[redacted]",
	} {
		if got := safeMCPEndpoint(raw); got != want {
			t.Errorf("safeMCPEndpoint(%q) = %v, want %q", raw, got, want)
		}
	}
}

func TestSafeMCPTextSummarizesFreeFormFailures(t *testing.T) {
	s := &server{secret: "secret"}
	for input, want := range map[string]string{
		fmt.Sprintf(`HTTP 503 Service Unavailable: backend said %s`, s.secret): "HTTP 503 Service Unavailable: error details redacted",
		fmt.Sprintf(`request failed: dial error exposed %s`, s.secret):         "request failed: error details redacted",
		fmt.Sprintf(`read response failed: stream included %s`, s.secret):      "read response failed: error details redacted",
	} {
		if got := s.sanitizeMCPText(input, 0); got != want {
			t.Errorf("sanitizeMCPText(%q) = %q, want %q", input, got, want)
		}
	}
	jsonFailure := fmt.Sprintf(`HTTP 503 Service Unavailable: {"error":"%s"}`, s.secret)
	if got := s.sanitizeMCPText(jsonFailure, 0); strings.Contains(got, s.secret) || !strings.Contains(got, "error details redacted") {
		t.Fatalf("JSON status response sanitization = %q", got)
	}
}
