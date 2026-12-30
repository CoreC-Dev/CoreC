package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func previewToolCall(t *testing.T, s *server, tool, args string) (string, bool) {
	t.Helper()
	request := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, tool, args)
	raw, err := json.Marshal(s.handleLine([]byte(request)))
	if err != nil {
		t.Fatal(err)
	}
	var reply struct {
		Error  *rpcError `json:"error"`
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatal(err)
	}
	if reply.Error != nil || len(reply.Result.Content) != 1 {
		t.Fatalf("unexpected MCP reply: %s", raw)
	}
	return reply.Result.Content[0].Text, reply.Result.IsError
}

func TestPreviewToolsReadOnlyContract(t *testing.T) {
	for _, write := range []bool{false, true} {
		defs := defsByName(write)
		for _, name := range []string{"get_tags_catalog", "preview_rules_batch"} {
			if defs[name] == nil {
				t.Fatalf("write=%v missing %s", write, name)
			}
		}
		catalog := defs["get_tags_catalog"]["inputSchema"].(map[string]any)
		limit := catalog["properties"].(map[string]any)["limit"].(map[string]any)
		if limit["type"] != "integer" || limit["minimum"] != 1 || limit["maximum"] != 500 {
			t.Errorf("catalog limit schema = %v", limit)
		}
		preview := defs["preview_rules_batch"]["inputSchema"].(map[string]any)
		if got := strings.Join(preview["required"].([]string), ","); got != "match,cases" {
			t.Errorf("required = %q", got)
		}
		cases := preview["properties"].(map[string]any)["cases"].(map[string]any)
		if cases["type"] != "array" || cases["minItems"] != 1 || cases["maxItems"] != 20 {
			t.Errorf("cases schema = %v", cases)
		}
		item := cases["items"].(map[string]any)
		if got := strings.Join(item["required"].([]string), ","); got != "point" {
			t.Errorf("case required = %q", got)
		}
	}
}

func TestGetTagsCatalogForwardsPage(t *testing.T) {
	body := `{"tags":[{"driver":"plc 1&2","name":"temp","address":"40001","type":"float32","protect":"read-only"}],"total":3,"next_cursor":"2"}`
	for _, args := range []string{`{}`, `{"driver":"plc 1&2","limit":2,"cursor":"1+&"}`} {
		t.Run(args, func(t *testing.T) {
			var gotPath, gotMethod string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath, gotMethod = r.URL.RequestURI(), r.Method
				if r.Header.Get("Authorization") != "Bearer sekrit" {
					t.Error("missing bearer secret")
				}
				_, _ = io.WriteString(w, body)
			}))
			defer srv.Close()
			s := &server{base: srv.URL, secret: "sekrit", client: srv.Client()}
			text, bad := previewToolCall(t, s, "get_tags_catalog", args)
			if bad || text != body {
				t.Fatalf("catalog reply = %q, error=%v", text, bad)
			}
			want := "/tags/catalog"
			if args == `{"driver":"plc 1&2","limit":2,"cursor":"1+&"}` {
				want += "?cursor=1%2B%26&driver=plc+1%262&limit=2"
			}
			if gotPath != want || gotMethod != http.MethodGet {
				t.Errorf("request = %s %s, want GET %s", gotMethod, gotPath, want)
			}
		})
	}
}

func TestGetTagsCatalogRejectsMalformedArguments(t *testing.T) {
	srv, paths := fakeCoreC(t, 200, `{}`)
	s := &server{base: srv.URL, secret: "sekrit", client: srv.Client()}
	for _, args := range []string{
		`{"limit":0}`, `{"limit":-1}`, `{"limit":1.5}`, `{"limit":1.2}`, `{"limit":1e0}`,
		`{"limit":1.00000000000000001}`, `{"limit":501}`, `{"limit":"2"}`, `{"limit":null}`,
		`{"limit":true}`, `{"limit":1e1000}`, `{"limit":9223372036854775808}`,
		`{"limit":18446744073709551615}`, `{"limit":-9223372036854775809}`, `{"driver":42}`, `{"cursor":0}`,
	} {
		t.Run(args, func(t *testing.T) {
			if text, bad := previewToolCall(t, s, "get_tags_catalog", args); !bad {
				t.Fatalf("accepted invalid arguments: %s", text)
			}
		})
	}
	if len(*paths) != 0 {
		t.Fatalf("invalid arguments issued HTTP requests: %v", *paths)
	}
}

func TestPreviewRulesBatchPostsCasesLosslessly(t *testing.T) {
	var gotBody, gotPath, gotMethod string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod = r.URL.Path, r.Method
		if r.Header.Get("Authorization") != "Bearer sekrit" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("missing authentication or JSON content type")
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		gotBody = string(raw)
		_, _ = io.WriteString(w, `{"results":[{"index":0,"matched":true,"expected":false,"ok":false},{"index":1,"matched":false,"ok":true}],"errors":0}`)
	}))
	defer srv.Close()
	s := &server{base: srv.URL, secret: "sekrit", client: srv.Client()}
	args := `{"match":"value > 1","cases":[{"point":{"driver":"plc","tag":"counter","type":"uint64","value":18446744073709551615,"metadata":{"unit":"count"}},"expected":false},{"point":{"type":"int64","value":-9223372036854775808}}]}`
	text, bad := previewToolCall(t, s, "preview_rules_batch", args)
	if bad || !strings.Contains(text, `"ok":false`) {
		t.Fatalf("a mismatching verdict must be a result: %s, error=%v", text, bad)
	}
	if gotMethod != http.MethodPost || gotPath != "/rules/preview/batch" {
		t.Errorf("request = %s %s", gotMethod, gotPath)
	}
	var want, got any
	decode := func(raw string, out *any) {
		t.Helper()
		d := json.NewDecoder(strings.NewReader(raw))
		d.UseNumber()
		if err := d.Decode(out); err != nil {
			t.Fatal(err)
		}
	}
	decode(args, &want)
	decode(gotBody, &got)
	wantJSON, _ := json.Marshal(want)
	gotJSON, _ := json.Marshal(got)
	if !bytes.Equal(wantJSON, gotJSON) {
		t.Errorf("posted body = %s, want %s", gotJSON, wantJSON)
	}
}

func TestPreviewRulesBatchCompileErrorsAreResults(t *testing.T) {
	body := `{"compile_error":"unexpected token","results":[{"index":0,"matched":false,"ok":false,"error":"unexpected token"}],"errors":1}`
	srv, paths := fakeCoreC(t, 200, body)
	s := &server{base: srv.URL, secret: "sekrit", client: srv.Client()}
	text, bad := previewToolCall(t, s, "preview_rules_batch", `{"match":"value >","cases":[{"point":{}}]}`)
	if bad || !strings.Contains(text, `"compile_error":"error details redacted"`) || !strings.Contains(text, `"evaluated":0`) || strings.Contains(text, "matched") || len(*paths) != 1 {
		t.Fatalf("compile verdict = %s, error=%v, paths=%v", text, bad, *paths)
	}
}

func TestPreviewRulesBatchRejectsMalformedArguments(t *testing.T) {
	srv, paths := fakeCoreC(t, 200, `{}`)
	s := &server{base: srv.URL, secret: "sekrit", client: srv.Client()}
	for _, args := range []string{
		`{}`, `{"match":42,"cases":[{"point":{}}]}`, `{"match":"","cases":[{"point":{}}]}`,
		`{"match":"ALL"}`, `{"match":"ALL","cases":null}`, `{"match":"ALL","cases":{}}`,
		`{"match":"ALL","cases":[]}`, `{"match":"ALL","cases":[null]}`, `{"match":"ALL","cases":[{}]}`,
		`{"match":"ALL","cases":[{"point":null}]}`, `{"match":"ALL","cases":[{"point":[]}]}`,
		`{"match":"ALL","cases":[{"point":{},"expected":"false"}]}`,
		`{"match":"ALL","cases":[{"point":{},"expected":null}]}`,
		`{"match":"ALL","cases":[` + strings.Repeat(`{"point":{}},`, 20) + `{"point":{}}]}`,
	} {
		t.Run(args, func(t *testing.T) {
			if text, bad := previewToolCall(t, s, "preview_rules_batch", args); !bad {
				t.Fatalf("accepted invalid arguments: %s", text)
			}
		})
	}
	if len(*paths) != 0 {
		t.Fatalf("invalid arguments issued HTTP requests: %v", *paths)
	}
}

func TestPreviewToolsKeepHTTPFailuresAsErrors(t *testing.T) {
	for _, tool := range []string{"get_tags_catalog", "preview_rules_batch"} {
		for _, status := range []int{400, 401, 429, 501, 503} {
			t.Run(fmt.Sprintf("%s/%d", tool, status), func(t *testing.T) {
				srv, _ := fakeCoreC(t, status, `{"error":"engine reason"}`)
				s := &server{base: srv.URL, secret: "sekrit", client: srv.Client()}
				args := `{}`
				if tool == "preview_rules_batch" {
					args = `{"match":"ALL","cases":[{"point":{}}]}`
				}
				text, bad := previewToolCall(t, s, tool, args)
				if !bad || !strings.Contains(text, fmt.Sprintf("HTTP %d", status)) || strings.Contains(text, "engine reason") {
					t.Fatalf("failure lost status or leaked backend text: %s, error=%v", text, bad)
				}
			})
		}
	}
}
