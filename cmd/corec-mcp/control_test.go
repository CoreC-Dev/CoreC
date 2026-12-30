package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func checkReceipt(t *testing.T, text string, bad bool, outcome string) controlReceipt {
	t.Helper()
	var receipt controlReceipt
	if json.Unmarshal([]byte(text), &receipt) != nil || receipt.Outcome != outcome || receipt.Note == "" || bad != (outcome != "confirmed") {
		t.Fatalf("want outcome %s, got %s isError=%t", outcome, text, bad)
	}
	if strings.Contains(text, "backend-detail") || strings.Contains(text, `"success":`) {
		t.Fatalf("untrusted backend fields in receipt: %s", text)
	}
	return receipt
}

func TestWriteBindsDeviceUnitsAndRevision(t *testing.T) {
	f := newWriteFixture()
	f.drivers = strings.Replace(f.drivers, "driver-tag", "device-tag", 1)
	f.snapshot = sampleSnapshot("plc", samplePoint("plc", "A", "temp", "int16", "11"), samplePoint("plc", "B", "temp", "int16", "22"))
	f.nextPage = `{"total":2,"tags":[` + testTag + `]}`
	f.catalog = `{"total":2,"tags":[` + strings.Replace(testTag, "temp", "other", 1) + `],"next_cursor":"1"}`
	s := f.server(t)
	var previous string
	for i, args := range []string{
		`{"driver":"plc","device":"A","tag":"temp","type":"int16","raw":true,"value":10,"write_revision":"rev1"}`,
		`{"driver":"plc","device":"B","tag":"temp","type":"float64","raw":false,"value":10.5,"write_revision":"rev1"}`,
	} {
		text, bad := stdioTool(t, s, "write_tag", args)
		receipt := checkReceipt(t, text, bad, "confirmed")
		if len(f.posts) != i+1 || receipt.RequestID == previous || !revisionPattern.MatchString(receipt.RequestID) || !strings.Contains(receipt.Note, "not field readback") {
			t.Fatalf("unexpected request count or receipt: %v %s", f.paths, text)
		}
		previous = receipt.RequestID
		var wanted map[string]json.RawMessage
		if err := json.Unmarshal([]byte(args), &wanted); err != nil {
			t.Fatal(err)
		}
		wanted["request_id"], _ = json.Marshal(receipt.RequestID)
		want, _ := json.Marshal(wanted)
		got, _ := json.Marshal(f.posts[i])
		if !bytes.Equal(want, got) {
			t.Fatalf("POST = %s; want %s", got, want)
		}
	}
}

func TestWriteReceiptsNeverInferSuccessFromHTTP(t *testing.T) {
	for _, tc := range []struct {
		name          string
		status        int
		body, outcome string
	}{
		{"ack", 200, `{"request_id":$ID,"success":true,"outcome_unknown":false}`, "confirmed"},
		{"refused", 200, `{"request_id":$ID,"success":false,"error":"backend-detail"}`, "rejected"},
		{"unknown", 200, `{"request_id":$ID,"success":false,"outcome_unknown":true}`, "unknown"},
		{"conflicting", 200, `{"request_id":$ID,"success":true,"outcome_unknown":true}`, "unknown"},
		{"conflicting error", 200, `{"request_id":$ID,"success":true,"error":"backend-detail"}`, "unknown"},
		{"old acknowledgement", 200, `{"success":true}`, "unknown"},
		{"unbound refusal", 200, `{"success":false}`, "unknown"},
		{"wrong request", 200, `{"success":true,"request_id":"wrong"}`, "unknown"},
		{"wrong id type", 200, `{"success":true,"request_id":1}`, "unknown"},
		{"missing success", 200, `{"request_id":$ID}`, "unknown"},
		{"null flag", 200, `{"request_id":$ID,"success":true,"outcome_unknown":null}`, "unknown"},
		{"string flag", 200, `{"request_id":$ID,"success":"true"}`, "unknown"},
		{"case alias", 200, `{"request_id":$ID,"success":true,"Success":false}`, "unknown"},
		{"duplicate", 200, `{"request_id":$ID,"success":false,"success":true}`, "unknown"},
		{"trailing", 200, `{"request_id":$ID,"success":true}{}`, "unknown"},
		{"broken JSON", 200, `{`, "unknown"},
		{"empty", 204, "", "unknown"},
		{"queued", 202, `{"success":true,"request_id":$ID}`, "unknown"},
		{"invalid write", 400, `{"error":"backend-detail"}`, "rejected"},
		{"unauthorized", 401, `{"error":"backend-detail"}`, "rejected"},
		{"changed after check", 412, `{"error":"backend-detail"}`, "unsent"},
		{"paced", 429, `{"error":"backend-detail"}`, "rejected"},
		{"untrusted refusal", 400, `{"error":"backend-detail","outcome_unknown":true}`, "unknown"},
		{"server error", 500, `{"error":"backend-detail"}`, "unknown"},
		{"gateway timeout", 504, `{"success":true,"request_id":$ID}`, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWriteFixture()
			f.status, f.response = tc.status, tc.body
			text, bad := stdioTool(t, f.server(t), "write_tag", testWrite)
			receipt := checkReceipt(t, text, bad, tc.outcome)
			if len(f.posts) != 1 || receipt.Status != tc.status || receipt.RequestID == "" || string(f.posts[0]["request_id"]) != `"`+receipt.RequestID+`"` {
				t.Fatalf("correlation failure: %s %v", text, f.paths)
			}
			if tc.outcome == "unknown" && !strings.Contains(receipt.Note, "Do not retry") {
				t.Errorf("missing next step: %s", text)
			}
		})
	}
}

func TestWriteRejectsInvalidArgumentsBeforeHTTP(t *testing.T) {
	f := newWriteFixture()
	s := f.server(t)
	for _, pair := range [][2]string{
		{`"raw":true,`, ""}, {`"raw":true`, `"raw":"true"`}, {`"raw":true`, `"raw":null`},
		{`"raw":true`, `"Raw":true`}, {`"raw":true`, `"raw":1`}, {`"raw":true`, `"raw":false,"request_id":"mine"`},
		{`"raw":true`, `"raw":true,"source":"api"`}, {`"raw":true`, `"raw":true,"device":" "`},
		{`"raw":true`, `"raw":true,"device":null`}, {`"raw":true`, `"raw":true,"device":5`},
		{`,"write_revision":"rev1"`, ""}, {`"rev1"`, `"bad id"`}, {`"rev1"`, `1`}, {`"plc"`, `true`}, {`"temp"`, `"  "`},
		{`"int16"`, `"int"`}, {`"int16"`, `"bool"`}, {`"int16"`, `"bytes"`}, {`"int16"`, `2`},
		{`10`, `32768`}, {`10`, `-32769`}, {`10`, `1e1`}, {`10`, `10.0`}, {`10`, `"10"`}, {`10`, `null`}, {`10`, `[]`},
		{`"int16","value":10`, `"uint64","value":18446744073709551616`},
		{`"int16","value":10`, `"uint64","value":-0`},
		{`"int16","value":10`, `"float32","value":1e100`},
		{`"int16","value":10`, `"float64","value":1e-500`},
		{`"int16","value":10`, `"bytes","value":"AB=="`},
	} {
		args := strings.Replace(testWrite, pair[0], pair[1], 1)
		text, bad := stdioTool(t, s, "write_tag", args)
		if receipt := checkReceipt(t, text, bad, "unsent"); receipt.RequestID != "" || len(f.paths) != 0 {
			t.Fatalf("issued request with invalid args %s: %v", args, f.paths)
		}
	}
}

func TestInvalidRPCAndUnsupportedControlsNeverSend(t *testing.T) {
	f := newWriteFixture()
	s := f.server(t)
	for tool, args := range map[string]string{"pause_driver": `{"name":"plc"}`, "resume_driver": `{"name":"plc"}`, "ack_alert": `{"key":"x"}`} {
		text, bad := stdioTool(t, s, tool, args)
		checkReceipt(t, text, bad, "unsent")
	}
	line := rpcTool("write_tag", testWrite)
	for _, invalid := range []string{
		strings.Replace(line, `"raw":true`, `"raw":false,"raw":true`, 1),
		strings.Replace(line, `"raw":true`, `"raw":false,"r\u0061w":true`, 1),
		strings.Replace(line, `"plc"`, `"plc\ud800"`, 1),
		strings.Replace(line, `"params":`, `"params":{},"params":`, 1),
		strings.Replace(line, `"arguments":`, `"arguments":{},"arguments":`, 1),
		strings.Replace(line, `"id":1,`, "", 1),
		strings.Replace(line, `"id":1`, `"id":null`, 1),
	} {
		var out bytes.Buffer
		if err := s.serve(strings.NewReader(invalid), &out); err != nil || strings.Contains(out.String(), "confirmed") {
			t.Fatalf("unexpected response: %s, %v", out.String(), err)
		}
	}
	s.write = false
	if result := s.handleLine([]byte(line)).(rpcResponse); result.Error == nil || result.Error.Code != codeInvalidParams {
		t.Fatal("control visible in default mode")
	}
	if len(f.paths) != 0 {
		t.Fatal(f.paths)
	}
}

func TestWritePreflightFailsClosed(t *testing.T) {
	deviceArgs := strings.Replace(testWrite, `"tag":`, `"device":"A","tag":`, 1)
	withDevice := func(f *writeFixture) { f.drivers = strings.ReplaceAll(f.drivers, "driver-tag", "device-tag") }
	for _, tc := range []struct {
		name, args string
		change     func(*writeFixture)
	}{
		{"missing route", testWrite, func(f *writeFixture) { f.drivers = strings.ReplaceAll(f.drivers, `"write_route":"driver-tag",`, "") }},
		{"not writable", testWrite, func(f *writeFixture) { f.drivers = strings.ReplaceAll(f.drivers, "true", "false") }},
		{"not connected", testWrite, func(f *writeFixture) { f.drivers = strings.ReplaceAll(f.drivers, `"state":2`, `"state":1`) }},
		{"ambiguous driver", testWrite, func(f *writeFixture) { f.drivers = `{"drivers":[` + testDriver + `,` + testDriver + `]}` }},
		{"no revision", testWrite, func(f *writeFixture) { f.drivers = strings.ReplaceAll(f.drivers, `,"write_revision":"rev1"`, "") }},
		{"revision drift", testWrite, func(f *writeFixture) { f.drivers = strings.ReplaceAll(f.drivers, "rev1", "rev2") }},
		{"missing device", testWrite, withDevice},
		{"wrong device", deviceArgs, func(f *writeFixture) {
			withDevice(f)
			f.snapshot = sampleSnapshot("plc", samplePoint("plc", "B", "temp", "int16", "2"))
		}},
		{"device forbidden", deviceArgs, nil},
		{"snapshot device", testWrite, func(f *writeFixture) {
			f.snapshot = sampleSnapshot("plc", samplePoint("plc", "B", "temp", "int16", "2"))
		}},
		{"no observation", testWrite, func(f *writeFixture) { f.snapshot = sampleSnapshot("plc") }},
		{"partial", testWrite, func(f *writeFixture) { f.snapshot = strings.ReplaceAll(f.snapshot, "true", "false") }},
		{"no legacy fallback", testWrite, func(f *writeFixture) { f.snapshotStatus = 501 }},
		{"wrong type", testWrite, func(f *writeFixture) { f.snapshot = strings.ReplaceAll(f.snapshot, "int16", "uint16") }},
		{"wrong register", testWrite, func(f *writeFixture) { f.catalog = strings.ReplaceAll(f.catalog, "int16", "uint16") }},
		{"read-only", testWrite, func(f *writeFixture) { f.catalog = strings.ReplaceAll(f.catalog, "read-write", "read-only") }},
		{"unknown protection", testWrite, func(f *writeFixture) { f.catalog = strings.ReplaceAll(f.catalog, `"read-write"`, `null`) }},
		{"underflow scale", testWrite, func(f *writeFixture) { f.catalog = strings.ReplaceAll(f.catalog, "0.5", "1e-800") }},
		{"fractional inverse", strings.ReplaceAll(testWrite, "true", "false"), func(f *writeFixture) { f.catalog = strings.ReplaceAll(f.catalog, "0.5", "2") }},
		{"unsafe scaled integer", strings.ReplaceAll(strings.ReplaceAll(testWrite, "true", "false"), "10", "10000"), func(f *writeFixture) { f.catalog = strings.ReplaceAll(f.catalog, "0.5", "1e-12") }},
		{"clipped table", testWrite, func(f *writeFixture) { f.catalog = strings.ReplaceAll(f.catalog, `"total":1`, `"total":2`) }},
		{"duplicate later page", testWrite, func(f *writeFixture) {
			f.catalog = `{"tags":[` + testTag + `],"total":2,"next_cursor":"1"}`
			f.nextPage = `{"tags":[` + testTag + `],"total":2}`
		}},
		{"cursor loop", testWrite, func(f *writeFixture) { f.catalog = `{"tags":[` + testTag + `],"total":2,"next_cursor":"0"}` }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWriteFixture()
			if tc.change != nil {
				tc.change(f)
			}
			text, bad := stdioTool(t, f.server(t), "write_tag", tc.args)
			if receipt := checkReceipt(t, text, bad, "unsent"); receipt.RequestID != "" || len(f.posts) != 0 {
				t.Fatalf("unsafe request: %v %s", f.paths, text)
			}
		})
	}
}

func TestCancellationBeforeAndAfterDispatch(t *testing.T) {
	for _, tc := range []struct {
		path, outcome string
		posts         int
	}{{"/tags/snapshot", "unsent", 0}, {"/write", "unknown", 1}} {
		t.Run(tc.path, func(t *testing.T) {
			started := make(chan struct{})
			stopped := make(chan struct{})
			f := newWriteFixture()
			f.intercept = func(_ http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != tc.path {
					return false
				}
				close(started)
				select {
				case <-r.Context().Done():
				case <-time.After(3 * time.Second):
					t.Error("HTTP not cancelled")
				}
				close(stopped)
				return true
			}
			s := f.server(t)
			reader, writer := io.Pipe()
			defer reader.Close()
			defer writer.Close()
			var output bytes.Buffer
			done := make(chan error, 1)
			go func() { done <- s.serve(reader, &output) }()
			if _, err := io.WriteString(writer, rpcTool("write_tag", testWrite)); err != nil {
				t.Fatal(err)
			}
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("request did not start")
			}
			if _, err := fmt.Fprintln(writer, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`); err != nil {
				t.Fatal(err)
			}
			_ = writer.Close()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			<-stopped
			text, bad := toolResult(t, output.Bytes())
			receipt := checkReceipt(t, text, bad, tc.outcome)
			if len(f.posts) != tc.posts || (receipt.RequestID == "") != (tc.posts == 0) {
				t.Fatal(f.paths, receipt)
			}
		})
	}
}

func TestWriteDoesNotFollowRedirectOrRetry(t *testing.T) {
	for _, mode := range []string{"redirect", "timeout", "truncated", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			f := newWriteFixture()
			finished := make(chan struct{})
			f.intercept = func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != "/write" {
					return false
				}
				defer close(finished)
				switch mode {
				case "redirect":
					http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
				case "timeout":
					select {
					case <-r.Context().Done():
					case <-time.After(2 * time.Second):
						t.Error("request did not time out")
					}
				case "truncated":
					w.Header().Set("Content-Length", "4096")
					_, _ = fmt.Fprintf(w, `{"success":true,"request_id":%s}`, f.posts[0]["request_id"])
				}
				return true
			}
			s := f.server(t)
			if mode == "timeout" {
				s.client.Timeout = 300 * time.Millisecond
			}
			if mode == "cancelled" {
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				s.ctx = ctx
				text, bad := toolResult(t, s.safeMCPResponse(s.handleLine([]byte(rpcTool("write_tag", testWrite)))))
				checkReceipt(t, text, bad, "unsent")
				if len(f.paths) != 0 {
					t.Fatal(f.paths)
				}
				return
			}
			text, bad := stdioTool(t, s, "write_tag", testWrite)
			checkReceipt(t, text, bad, "unknown")
			<-finished
			if len(f.posts) != 1 || len(f.paths) != 4 {
				t.Fatal(f.paths)
			}
		})
	}
}
