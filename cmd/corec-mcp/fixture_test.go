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

func rpcTool(tool, args string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, tool, args) + "\n"
}

// Exercise the same line framing and sanitization as an MCP client.
func stdioTool(t *testing.T, s *server, tool, args string) (string, bool) {
	t.Helper()
	var out bytes.Buffer
	if err := s.serve(strings.NewReader(rpcTool(tool, args)), &out); err != nil {
		t.Fatal(err)
	}
	return toolResult(t, out.Bytes())
}

func toolResult(t *testing.T, data []byte) (string, bool) {
	t.Helper()
	var response struct {
		ID     int       `json:"id"`
		Error  *rpcError `json:"error"`
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			Bad bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(data, &response); err != nil || response.ID != 1 || response.Error != nil || len(response.Result.Content) != 1 {
		t.Fatalf("invalid tool envelope: %s (%v)", data, err)
	}
	return response.Result.Content[0].Text, response.Result.Bad
}

func sampleSnapshot(driver string, points ...string) string {
	return fmt.Sprintf(`{"scope":{"driver":%q},"complete":true,"points":[%s]}`, driver, strings.Join(points, ","))
}

func samplePoint(driver, device, tag, kind, value string) string {
	return fmt.Sprintf(`{"driver":%q,"device":%q,"tag":%q,"group":"","type":%q,"value":%s,"quality":0,"timestamp":"2026-01-01T00:00:00.123456789Z"}`, driver, device, tag, kind, value)
}

const testWrite = `{"driver":"plc","tag":"temp","type":"int16","value":10,"raw":true,"write_revision":"rev1"}`

const testDriver = `{"name":"plc","state":2,"can_write":true,"write_route":"driver-tag","write_revision":"rev1"}`

const testTag = `{"driver":"plc","name":"temp","address":"42","type":"int16","scale":0.5,"offset":1,"protect":"read-write"}`

type writeFixture struct {
	drivers, catalog, nextPage, snapshot string
	status, snapshotStatus               int
	response                             string
	paths                                []string
	posts                                []map[string]json.RawMessage
	intercept                            func(http.ResponseWriter, *http.Request) bool
}

func newWriteFixture() *writeFixture {
	return &writeFixture{
		drivers:  `{"drivers":[` + testDriver + `]}`,
		catalog:  `{"tags":[` + testTag + `],"total":1}`,
		snapshot: sampleSnapshot("plc", samplePoint("plc", "", "temp", "int16", "10.5")),
		status:   200, snapshotStatus: 200, response: `{"request_id":$ID,"success":true}`,
	}
}

func (f *writeFixture) server(t *testing.T) *server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-secret" {
			t.Error("missing auth")
		}
		uri := r.Method + " " + r.URL.RequestURI()
		f.paths = append(f.paths, uri)
		if r.Method == http.MethodPost {
			var body map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("invalid command body or headers: %v", err)
			}
			f.posts = append(f.posts, body)
		}
		if f.intercept != nil && f.intercept(w, r) {
			return
		}
		switch uri {
		case "GET /drivers":
			_, _ = io.WriteString(w, f.drivers)
		case "GET /tags/catalog?driver=plc&limit=500":
			_, _ = io.WriteString(w, f.catalog)
		case "GET /tags/catalog?cursor=1&driver=plc&limit=500":
			_, _ = io.WriteString(w, f.nextPage)
		case "GET /tags/snapshot?driver=plc":
			w.WriteHeader(f.snapshotStatus)
			_, _ = io.WriteString(w, f.snapshot)
		case "POST /write":
			w.WriteHeader(f.status)
			id := f.posts[len(f.posts)-1]["request_id"]
			_, _ = io.WriteString(w, strings.ReplaceAll(f.response, "$ID", string(id)))
		default:
			t.Errorf("unexpected request: %s", uri)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return &server{base: srv.URL, secret: "fixture-secret", client: srv.Client(), write: true}
}
