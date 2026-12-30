package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestValidationVerdictRequiresBusinessEvidence(t *testing.T) {
	for _, tc := range []struct {
		status        int
		body, verdict string
	}{
		{200, `{"valid":true,"warnings":["risk"],"restart_required":["api"],"env_materialization":false}`, "true"},
		{200, `{"valid":false,"error":"private-detail"}`, "false"},
		{400, `{"valid":false,"error":"private-detail","warnings":null}`, "false"},
		{400, `{"valid":false}`, "false"},
		{400, `{"error":"private-detail"}`, ""},
		{400, `{"valid":true}`, ""},
		{400, `{"valid":"false"}`, ""},
		{400, `{"valid":false,"warnings":"private-detail"}`, ""},
		{400, `{"valid":false,"warnings":[null]}`, ""},
		{400, `{"valid":false,"error":null}`, ""},
		{400, `{"valid":false,"valid":true}`, ""},
		{200, `{"valid":true,"error":"private-detail"}`, ""},
		{200, `{"valid":true,"env_materialization":null}`, ""},
		{200, `{"valid":true,"Valid":false}`, ""},
		{200, `{"valid":null}`, ""},
		{200, `{"valid":true}{}`, ""},
		{200, `not JSON`, ""},
		{401, `{"valid":false}`, ""},
		{412, `{"valid":false}`, ""},
		{500, `{"valid":false}`, ""},
	} {
		t.Run(fmt.Sprintf("%d/%s", tc.status, tc.body), func(t *testing.T) {
			srv, paths := fakeCoreC(t, tc.status, tc.body)
			s := &server{base: srv.URL, secret: "sekrit", client: srv.Client()}
			text, bad := stdioTool(t, s, "validate_configs", `{"payload":"global: {}"}`)
			if len(*paths) != 1 || (*paths)[0] != "/configs/validate" || bad != (tc.verdict == "") || strings.Contains(text, "private-detail") {
				t.Fatalf("unexpected validation: %v %s isError=%t", *paths, text, bad)
			}
			if !bad && !strings.Contains(text, `"valid":`+tc.verdict) {
				t.Errorf("lost verdict: %s", text)
			}
			if tc.verdict == "true" && (!strings.Contains(text, `"env_materialization":false`) || !strings.Contains(text, `"restart_required":["api"]`) || !strings.Contains(text, `"warnings":["risk"]`)) {
				t.Errorf("lost validation evidence: %s", text)
			}
		})
	}
}

func TestListRulesPreservesMirrorAndExecutionFields(t *testing.T) {
	const body = `{"rules":[{"name":"mirror","match":"value > 0","action":"mirror","targets":["out1","out2"],"target":"","priority":-1,"continue":true,"disabled":true,"hit_count":9007199254740993,"miss_count":0,"eval_errors":2},{"name":"legacy"}]}`
	srv, paths := fakeCoreC(t, 200, body)
	s := &server{base: srv.URL, secret: "sekrit", client: srv.Client()}
	text, bad := stdioTool(t, s, "list_rules", `{}`)
	if bad || len(*paths) != 1 || (*paths)[0] != "/rules" {
		t.Fatal(text, *paths)
	}
	var want, got map[string][]map[string]any
	for _, pair := range []struct {
		text string
		dest any
	}{{body, &want}, {text, &got}} {
		d := json.NewDecoder(strings.NewReader(pair.text))
		d.UseNumber()
		if err := d.Decode(pair.dest); err != nil {
			t.Fatal(err)
		}
	}
	wantJSON, _ := json.Marshal(want)
	gotJSON, _ := json.Marshal(got)
	if !bytes.Equal(gotJSON, wantJSON) {
		t.Fatalf("lost or invented rule evidence: %s", text)
	}
}

func TestPreviewDistinguishesRowVerdicts(t *testing.T) {
	const args = `{"match":"value > 1","cases":[{"point":{"value":2},"expected":true},{"point":{"value":2},"expected":false},{"point":{"value":0}},{"point":{"value":"bad"},"expected":false}]}`
	const rows = `{"results":[{"index":0,"matched":true,"expected":true,"ok":true},{"index":1,"matched":true,"expected":false,"ok":false},{"index":2,"matched":false,"ok":true},{"index":3,"matched":false,"expected":false,"ok":false,"error":"private-detail"}],"errors":1}`
	srv, _ := fakeCoreC(t, 200, rows)
	s := &server{base: srv.URL, secret: "sekrit", client: srv.Client()}
	text, bad := stdioTool(t, s, "preview_rules_batch", args)
	var report struct {
		Results []previewRow `json:"results"`
		Errors  int          `json:"errors"`
	}
	if bad || json.Unmarshal([]byte(text), &report) != nil || len(report.Results) != 4 || report.Errors != 1 || strings.Contains(text, "private-detail") {
		t.Fatalf("lost preview verdict: %s", text)
	}
	pass, mismatch, observed, failed := report.Results[0], report.Results[1], report.Results[2], report.Results[3]
	if !*pass.OK || *mismatch.OK || mismatch.Error != nil || !*mismatch.Matched || string(mismatch.Expected) != "false" || observed.Expected != nil || *observed.Matched || failed.Error == nil || *failed.OK {
		t.Fatalf("conflated row outcomes: %s", text)
	}
	for _, pair := range [][2]string{{`"index":2`, `"index":1`}, {`"expected":true`, `"expected":false`}, {`"ok":true`, `"ok":false`}, {`"errors":1`, `"errors":2`}, {`"matched":false`, `"matched":null`}, {`"results":`, `"compile_error":"oops","results":`}} {
		broken, _ := fakeCoreC(t, 200, strings.Replace(rows, pair[0], pair[1], 1))
		client := &server{base: broken.URL, secret: "sekrit", client: broken.Client()}
		if text, bad := stdioTool(t, client, "preview_rules_batch", args); !bad || strings.Contains(text, "private-detail") {
			t.Errorf("unverified verdict: %s", text)
		}
	}
}

func TestCompileFailureHasNoRowVerdicts(t *testing.T) {
	const body = `{"compile_error":"private-detail","results":[{"index":0,"matched":false,"expected":false,"ok":false},{"index":1,"matched":false,"ok":false}],"errors":2}`
	srv, _ := fakeCoreC(t, 200, body)
	s := &server{base: srv.URL, secret: "sekrit", client: srv.Client()}
	text, bad := stdioTool(t, s, "preview_rules_batch", `{"match":"value >","cases":[{"point":{"value":1},"expected":false},{"point":{}}]}`)
	if bad || text != `{"compile_error":"error details redacted","evaluated":0,"unavailable":2}` {
		t.Fatalf("compile failure counted as row results: %s", text)
	}
}

func TestInvalidPreviewNeverReachesBackend(t *testing.T) {
	srv, paths := fakeCoreC(t, 200, `{}`)
	s := &server{base: srv.URL, secret: "sekrit", client: srv.Client()}
	for _, point := range []string{
		`"type":"int","value":1`, `"type":"uint8","value":256`, `"value":9007199254740993`, `"type":"int64","value":1.5`,
		`"type":"uint64","value":"12"`, `"type":"float32","value":1e-100`, `"type":"bytes","value":"Z"`, `"type":"bool","value":0`,
		`"quality":3`, `"quality":1.0`, `"quality":0,"value":null`, `"timestamp":"2026-02-30T00:00:00Z"`, `"metadata":{"unit":1}`,
		`"tag":null`, `"Device":"A"`, `"value":[1]`, `"type":"int8"`, `"unknown":true`, `"value":{},"type":"string"`,
	} {
		if text, bad := stdioTool(t, s, "preview_rules_batch", `{"match":"ALL","cases":[{"point":{`+point+`}}]}`); !bad {
			t.Error(point, text)
		}
	}
	if len(*paths) > 0 {
		t.Fatalf("unsafe preview sent: %v", *paths)
	}
}
