package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// decodeResult re-marshals a result into a typed struct: handleLine returns
// rpcResponse with Result as any.
func decodeResult(t *testing.T, res, out any) {
	t.Helper()
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal response: %v", err)
	}
	var envelope struct {
		Result json.RawMessage `json:"result"`
		Error  *rpcError       `json:"error"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	if envelope.Error != nil {
		t.Fatalf("unexpected error: %+v", envelope.Error)
	}
	if err := json.Unmarshal(envelope.Result, out); err != nil {
		t.Fatalf("decode result: %v (%s)", err, envelope.Result)
	}
}

func TestInitializeDeclaresResourcesAndPrompts(t *testing.T) {
	srv, _ := fakeCoreC(t, 200, `{}`)
	s := &server{base: srv.URL, secret: "sekrit", client: srv.Client()}

	res := s.handleLine([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
	var init struct {
		Capabilities map[string]any `json:"capabilities"`
	}
	decodeResult(t, res, &init)
	for _, want := range []string{"tools", "resources", "prompts"} {
		if _, ok := init.Capabilities[want]; !ok {
			t.Errorf("initialize does not declare %q", want)
		}
	}
}

func TestResourcesListIsNotEmpty(t *testing.T) {
	srv, _ := fakeCoreC(t, 200, `{}`)
	s := &server{base: srv.URL, secret: "sekrit", client: srv.Client()}

	res := s.handleLine([]byte(`{"jsonrpc":"2.0","id":2,"method":"resources/list"}`))
	var out struct {
		Resources []mcpResource `json:"resources"`
	}
	decodeResult(t, res, &out)
	if len(out.Resources) != 2 {
		t.Fatalf("resources = %d, want 2", len(out.Resources))
	}
	uris := map[string]bool{}
	for _, r := range out.Resources {
		uris[r.URI] = true
		if r.MimeType != "application/json" {
			t.Errorf("%s mimeType = %q", r.URI, r.MimeType)
		}
	}
	for _, want := range []string{resourceConfigProjection, resourceDiagnostics} {
		if !uris[want] {
			t.Errorf("missing resource %q", want)
		}
	}
}

func TestResourcesReadConfigProjection(t *testing.T) {
	srv, paths := fakeCoreC(t, 200, `{"schema_version":"1","redacted":[]}`)
	s := &server{base: srv.URL, secret: "sekrit", client: srv.Client()}

	res := s.handleLine([]byte(`{"jsonrpc":"2.0","id":3,"method":"resources/read","params":{"uri":"corec://config/projection"}}`))
	var out struct {
		Contents []resourceContent `json:"contents"`
	}
	decodeResult(t, res, &out)
	if len(out.Contents) != 1 {
		t.Fatalf("contents = %d", len(out.Contents))
	}
	if !strings.Contains(out.Contents[0].Text, "schema_version") {
		t.Errorf("text = %q", out.Contents[0].Text)
	}
	if got := (*paths)[0]; got != "/configs/projection?scope=all" {
		t.Errorf("path = %q", got)
	}
}

func TestResourcesReadDiagnosticsCarriesQuery(t *testing.T) {
	srv, paths := fakeCoreC(t, 200, `{"schema_version":"1","evidence":[]}`)
	s := &server{base: srv.URL, secret: "sekrit", client: srv.Client()}

	uri := `corec://diagnostics/snapshot?driver=plc2&limit=10`
	body := `{"jsonrpc":"2.0","id":4,"method":"resources/read","params":{"uri":"` + uri + `"}}`
	res := s.handleLine([]byte(body))
	var out struct {
		Contents []resourceContent `json:"contents"`
	}
	decodeResult(t, res, &out)
	got := (*paths)[0]
	if got != "/diagnostics/snapshot?driver=plc2&limit=10" {
		t.Errorf("path = %q", got)
	}
	if out.Contents[0].URI != uri {
		t.Errorf("echoed uri = %q", out.Contents[0].URI)
	}
}

func TestResourcesReadUnknownURI(t *testing.T) {
	srv, _ := fakeCoreC(t, 200, `{}`)
	s := &server{base: srv.URL, secret: "sekrit", client: srv.Client()}

	res := s.handleLine([]byte(`{"jsonrpc":"2.0","id":5,"method":"resources/read","params":{"uri":"corec://nope"}}`))
	raw, _ := json.Marshal(res)
	if !strings.Contains(string(raw), "unknown resource") {
		t.Errorf("expected an unknown-resource error, got %s", raw)
	}
}

func TestPromptsListAndGet(t *testing.T) {
	srv, _ := fakeCoreC(t, 200, `{}`)
	s := &server{base: srv.URL, secret: "sekrit", client: srv.Client()}

	res := s.handleLine([]byte(`{"jsonrpc":"2.0","id":6,"method":"prompts/list"}`))
	var list struct {
		Prompts []mcpPrompt `json:"prompts"`
	}
	decodeResult(t, res, &list)
	if len(list.Prompts) != 1 || list.Prompts[0].Name != promptDiagnoseNoData {
		t.Fatalf("prompts = %+v", list.Prompts)
	}

	body := `{"jsonrpc":"2.0","id":7,"method":"prompts/get","params":{"name":"diagnose_no_data","arguments":{"driver":"plc 2"}}}`
	res = s.handleLine([]byte(body))
	var got struct {
		Messages []struct {
			Content struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"messages"`
	}
	decodeResult(t, res, &got)
	if len(got.Messages) != 1 {
		t.Fatalf("messages = %d", len(got.Messages))
	}
	text := got.Messages[0].Content.Text
	if !strings.Contains(text, "plc 2") {
		t.Errorf("prompt text does not name the driver: %q", text)
	}
	if !strings.Contains(text, "evidence id") {
		t.Errorf("prompt text lost the evidence requirement: %q", text)
	}
}

func TestPromptsGetRequiresDriver(t *testing.T) {
	srv, _ := fakeCoreC(t, 200, `{}`)
	s := &server{base: srv.URL, secret: "sekrit", client: srv.Client()}

	res := s.handleLine([]byte(`{"jsonrpc":"2.0","id":8,"method":"prompts/get","params":{"name":"diagnose_no_data","arguments":{}}}`))
	raw, _ := json.Marshal(res)
	if !strings.Contains(string(raw), "requires a driver") {
		t.Errorf("expected a driver-argument error, got %s", raw)
	}
}
