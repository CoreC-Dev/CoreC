package main

import (
	"strings"
	"testing"
)

func TestEvidenceScope(t *testing.T) {
	args := map[string]any{"driver": "a", "tag": "t"}
	for _, tc := range []struct {
		name, tool, body string
		want             []string
		bad              bool
	}{
		{"near match", "read_tag", `{"scope":{"driver":"a"},"complete":true,"points":[{"driver":"a","tag":"temp","type":"string","quality":0,"timestamp":"2026-01-01T00:00:00Z","value":"unrelated"}]}`, []string{`"tags":{}`}, false},
		{"no cache", "read_tag", `{"scope":{"driver":"a"},"complete":true,"points":[]}`, []string{`"tags":{}`}, false},
		{"wrong driver", "read_tag", `{"scope":{"driver":"a"},"complete":true,"points":[{"driver":"b","tag":"t","type":"string","quality":0,"timestamp":"2026-01-01T00:00:00Z","value":"unrelated"}]}`, nil, true},
		{"missing tag", "read_tag", `{"scope":{"driver":"a"},"complete":true,"points":[{"driver":"a","type":"string","quality":0,"timestamp":"2026-01-01T00:00:00Z","value":"unrelated"}]}`, nil, true},
		{"invalid", "read_tag", `{}`, nil, true},
		{"alerts", "list_alerts", `{"alerts":[{"driver":"a","acked":true},{"driver":"a","acked":false},{"driver":"unrelated","acked":true}],"active_count":3,"acked_count":2,"history":["unrelated"]}`, []string{`"active_count":2`, `"acked_count":1`, `"unacked_count":1`, `"total_active":3`, `"total_acked":2`}, false},
		{"empty alerts", "list_alerts", `{"alerts":null,"active_count":0,"acked_count":0}`, []string{`"alerts":[]`}, false},
		{"partial alerts", "list_alerts", `{"alerts":[],"active_count":1,"acked_count":0}`, nil, true},
		{"invalid ack", "list_alerts", `{"alerts":[{}],"active_count":1,"acked_count":0}`, nil, true},
		{"failures", "failed_writes", `{"count":3,"failed_writes":[{"command":{"driver":"a","tag":"t","value":18446744073709551615}},{"command":{"driver":"unrelated","tag":"t"}},{"command":{"driver":"a","tag":"unrelated"}}]}`, []string{`"count":1`, `18446744073709551615`}, false},
		{"empty failures", "failed_writes", `{"count":0,"failed_writes":null}`, []string{`"failed_writes":[]`}, false},
		{"malformed failures", "failed_writes", `{"count":1,"failed_writes":[{}]}`, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := fakeCoreC(t, 200, tc.body)
			s := &server{base: srv.URL, secret: "sekrit", client: srv.Client()}
			filters := args
			if tc.tool == "list_alerts" {
				filters = map[string]any{"driver": "a"}
			}
			text, bad := s.callTool(tc.tool, filters)
			if bad != tc.bad || strings.Contains(text, "unrelated") {
				t.Fatalf("unscoped or unexpected result: %s, bad=%t", text, bad)
			}
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Errorf("expected %s in %s", want, text)
				}
			}
		})
	}
}
