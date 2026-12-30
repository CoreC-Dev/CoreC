package route

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

func postWriteJSON(t *testing.T, ts *httptest.Server, path, payload string, status int, result any) {
	t.Helper()
	resp, err := ts.Client().Post(ts.URL+path, "application/json", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	decodeJSON(t, resp, result)
	if resp.StatusCode != status {
		t.Fatalf("%s: got %d (%+v), want %d", path, resp.StatusCode, result, status)
	}
}

func getWriteJSON(t *testing.T, ts *httptest.Server, path string, result any) {
	t.Helper()
	resp := authedGet(t, ts, path, "")
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(result); err != nil || resp.StatusCode != 200 {
		t.Fatalf("GET %s: %d, err=%v", path, resp.StatusCode, err)
	}
}

func TestWriteRejectsUnsafeCommandsBeforeDispatch(t *testing.T) {
	eng := &mockEngineV2{}
	ts := newTestServer("", eng)
	defer ts.Close()
	for _, fields := range []string{
		`"type":"int8","value":128`, `"type":6,"value":65536`, `"type":2,"value":1.5`,
		`"type":"bool","value":"true"`, `"type":11,"value":1`, `"type":99,"value":1`,
		`"type":"uint64","value":18446744073709551616`, `"type":9,"value":1e80`,
		`"type":0,"value":true,"request_id":"bad id"`,
	} {
		cmd := `{"driver":"plc","tag":"t",` + fields + `}`
		var rejection struct {
			Error string `json:"error"`
		}
		postWriteJSON(t, ts, "/write", cmd, 400, &rejection)
		batch := `{"writes":[{"driver":"plc","tag":"ok","type":0,"value":true},` + cmd + `]}`
		postWriteJSON(t, ts, "/write/batch", batch, 400, &rejection)
		if !strings.Contains(rejection.Error, "writes[1]") || eng.writeCalls != 0 {
			t.Fatalf("%s: %+v, calls=%d", fields, rejection, eng.writeCalls)
		}
	}
}

func TestWriteCorrelationAndDriverRefusal(t *testing.T) {
	var seen []core.WriteCommand
	eng := &mockEngineV2{writeTagHook: func(_ context.Context, cmd core.WriteCommand) (*core.WriteResult, error) {
		seen = append(seen, cmd)
		if cmd.Tag == "yes" {
			return &core.WriteResult{Success: true}, nil
		}
		if cmd.Tag == "denied" {
			return nil, core.ErrInvalidWrite
		}
		return &core.WriteResult{Error: "tag not found", RequestID: "wrong"}, nil
	}}
	ts := newTestServer("", eng)
	defer ts.Close()
	cmd := `{"driver":"plc","tag":"t","type":"uint16","value":120,"raw":true,"request_id":"command","source":"command","remote":"spoofed"}`
	var result core.WriteResult
	postWriteJSON(t, ts, "/write", cmd, 200, &result)
	if result.Success || result.Error != "tag not found" || result.RequestID != "command" {
		t.Fatal(result)
	}
	var batch struct {
		Results           []core.WriteResult `json:"results"`
		Succeeded, Failed int
	}
	postWriteJSON(t, ts, "/write/batch", `{"writes":[`+cmd+`,{"driver":"plc","tag":"yes","type":0,"value":true,"request_id":"b"},{"driver":"plc","tag":"denied","type":0,"value":false,"request_id":"c"}]}`, 200, &batch)
	want := []core.WriteResult{result, {Success: true, RequestID: "b"}, {Error: core.ErrInvalidWrite.Error(), RequestID: "c"}}
	if batch.Succeeded != 1 || batch.Failed != 2 || !slices.Equal(batch.Results, want) {
		t.Fatal(batch)
	}
	if len(seen) != 4 || seen[0].Source != "api" || seen[1].Source != "api-batch" {
		t.Fatal(seen)
	}
	for i := range 2 {
		if seen[i].Remote == "" || seen[i].Remote == "spoofed" || seen[i].Value != uint16(120) || !seen[i].Raw || seen[i].RequestID != "command" {
			t.Fatal(seen[i])
		}
	}
}

func TestWriteUnconfirmedAfterDispatchIsNotARefusal(t *testing.T) {
	var missing *core.WriteResult
	eng := &mockEngineV2{writeTagHook: func(_ context.Context, cmd core.WriteCommand) (*core.WriteResult, error) {
		switch cmd.Tag {
		case "lost":
			return &core.WriteResult{OutcomeUnknown: true}, errors.New("not connected after dispatch")
		case "empty":
			return missing, nil
		default:
			return &core.WriteResult{OutcomeUnknown: true, Error: "timeout"}, nil
		}
	}}
	ts := newTestServer("", eng)
	defer ts.Close()
	const cmd = `{"driver":"plc","tag":"lost","type":"bool","value":true}`
	var single core.WriteResult
	postWriteJSON(t, ts, "/write", cmd, 500, &single)
	postWriteJSON(t, ts, "/write", strings.Replace(cmd, "lost", "timeout", 1), 200, &single)
	if single.Success || !single.OutcomeUnknown {
		t.Fatal(single)
	}
	var batch struct{ Results []core.WriteResult }
	postWriteJSON(t, ts, "/write/batch", `{"writes":[`+cmd+`,`+strings.Replace(cmd, "lost", "empty", 1)+`]}`, 422, &batch)
	if len(batch.Results) != 2 || !batch.Results[0].OutcomeUnknown || !batch.Results[1].OutcomeUnknown {
		t.Fatal(batch)
	}
}

func TestWriteNoReceiptAndServerErrors(t *testing.T) {
	errs := map[string]error{"unknown": errors.New("private details"), "denied": core.ErrInvalidWrite}
	eng := &mockEngineV2{writeTagHook: func(_ context.Context, cmd core.WriteCommand) (*core.WriteResult, error) {
		return nil, errs[cmd.Tag]
	}}
	ts := newTestServer("", eng)
	defer ts.Close()
	cmd := `{"driver":"plc","tag":"t","type":"bool","value":true}`
	for tag, status := range map[string]int{"missing": 500, "unknown": 500, "denied": 400} {
		var response map[string]string
		postWriteJSON(t, ts, "/write", strings.Replace(cmd, `"t"`, `"`+tag+`"`, 1), status, &response)
		if response["error"] == "" || strings.Contains(response["error"], "private") {
			t.Fatal(response)
		}
	}
	if eng.writeCalls != 3 {
		t.Fatalf("unexpected retries: %d", eng.writeCalls)
	}
}

type writeMetadataEngine struct{ *mockEngineV2 }

func (*writeMetadataEngine) WriteHistoryRetention() (int, bool) { return 27, true }
func (*writeMetadataEngine) CommandRetryCount() int             { return 5 }

func TestWriteHistoryRequestIDAndLimit(t *testing.T) {
	now := time.Now()
	eng := &writeMetadataEngine{&mockEngineV2{writeHistory: []core.WriteAuditEntry{
		{RequestID: "A1", Driver: "d", Tag: "t", Timestamp: now},
		{RequestID: "A", Driver: "d", Tag: "temp", Timestamp: now},
		{RequestID: "A", Driver: "other", Tag: "t", Timestamp: now},
		{RequestID: "A", Driver: "d", Tag: "t", Timestamp: now},
	}}}
	ts := newTestServer("", eng)
	defer ts.Close()
	const path = "/write/history?driver=d&tag=t&request_id=A&limit="
	for _, tc := range []struct {
		limit string
		count int
		more  bool
	}{{"1", 1, true}, {"0", 0, true}, {"2", 2, false}} {
		var got struct {
			Writes                 []core.WriteAuditEntry
			Count, Total, Capacity int
			Limit                  *int
			More                   bool `json:"has_more"`
			Configured             bool `json:"persistence_configured"`
		}
		getWriteJSON(t, ts, path+tc.limit, &got)
		if got.Count != tc.count || got.Total != 2 || got.More != tc.more || got.Limit == nil || *got.Limit != tc.count || got.Capacity != 27 || !got.Configured || got.Writes == nil || len(got.Writes) != tc.count || (tc.count > 0 && got.Writes[0].Tag != "temp") {
			t.Fatalf("%s: %+v", tc.limit, got)
		}
	}
	for _, v := range []string{"", "A&request_id=B", "a+b"} {
		resp := authedGet(t, ts, "/write/history?request_id="+v, "")
		resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Fatalf("request_id=%q: %d", v, resp.StatusCode)
		}
	}
}

func TestFailedWritesExactFilterAndRetryBudget(t *testing.T) {
	entries := []core.DeadLetterEntry{
		{Command: core.WriteCommand{Driver: "d", Tag: "t", Raw: true, Type: core.TypeUint16, Value: uint16(120), RequestID: "id"}, Attempts: 1},
		{Command: core.WriteCommand{Driver: "d", Tag: "test"}}, {Command: core.WriteCommand{Driver: "d2", Tag: "t"}},
	}
	eng := &writeMetadataEngine{&mockEngineV2{deadLetters: entries, ingressDeadLetters: entries}}
	ts := newTestServer("", eng)
	defer ts.Close()
	for _, source := range []string{"engine", "ingress"} {
		var got struct {
			Entries []core.DeadLetterEntry `json:"failed_writes"`
			Count   int
			Retries int `json:"command_retry_count"`
		}
		getWriteJSON(t, ts, "/write/failed?driver=d&tag=t&source="+source, &got)
		if got.Count != 1 || got.Retries != 5 || len(got.Entries) != 1 || got.Entries[0].Command != entries[0].Command || got.Entries[0].Attempts != 1 {
			t.Fatal(got)
		}
	}
}

func TestWriteDriverStatusAndPartialTagMaps(t *testing.T) {
	ts := newTestServer("", &mockEngineV2{drivers: []core.DriverStatus{{Name: "d", CanWrite: true, WriteRoute: core.WriteRouteDriverTag}}})
	defer ts.Close()
	var status map[string]any
	getWriteJSON(t, ts, "/drivers/d", &status)
	if status["can_write"] != true || status["write_route"] != "driver-tag" {
		t.Fatal(status)
	}
	for _, path := range []string{"/tags", "/drivers/d/tags"} {
		var got map[string]any
		getWriteJSON(t, ts, path, &got)
		if got["complete"] != false {
			t.Fatalf("%s: %v", path, got)
		}
	}
}
