package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

type snapshotResult struct {
	Tags map[string]struct {
		Driver    string          `json:"driver"`
		Device    string          `json:"device"`
		Tag       string          `json:"tag"`
		Quality   int             `json:"quality"`
		Stale     bool            `json:"is_stale"`
		Value     json.RawMessage `json:"value"`
		Timestamp string          `json:"timestamp"`
	} `json:"tags"`
	Complete *bool  `json:"complete"`
	Source   string `json:"source"`
	Matched  int    `json:"matched"`
	Returned int    `json:"returned"`
	Note     string `json:"note"`
}

func tagsFromStdio(t *testing.T, s *server, tool, args string, count int, complete bool) snapshotResult {
	t.Helper()
	text, bad := stdioTool(t, s, tool, args)
	var result snapshotResult
	if bad || json.Unmarshal([]byte(text), &result) != nil || result.Tags == nil || len(result.Tags) != count || result.Matched != count || result.Returned != count || result.Complete == nil || *result.Complete != complete {
		t.Fatalf("%s(%s) inconsistent evidence: %s, error=%v", tool, args, text, bad)
	}
	if !complete && (!strings.Contains(result.Note, "partial") || !strings.Contains(result.Note, "uniqueness or absence")) {
		t.Fatalf("partial evidence not marked: %s", text)
	}
	return result
}

func TestDeviceScopedSnapshotThroughStdio(t *testing.T) {
	a := strings.Replace(samplePoint("plc", "A", "temp", "int16", "11"), `"quality":0`, `"quality":2,"is_stale":true`, 1)
	b := samplePoint("plc", "B", "temp", "int16", "22")
	other := samplePoint("plc", "A", "temp_in", "float64", "23.2")
	srv, paths := fakeCoreC(t, 200, sampleSnapshot("plc", a, b, other))
	s := &server{base: srv.URL, secret: "sekrit", client: srv.Client()}
	list := tagsFromStdio(t, s, "list_tags", `{"driver":"plc","tag":"emp"}`, 3, true)
	if list.Source != "/tags/snapshot" || string(list.Tags[`["plc","A","temp"]`].Value) != "11" || string(list.Tags[`["plc","B","temp"]`].Value) != "22" {
		t.Fatalf("same-name points collapsed: %+v", list)
	}
	if text, bad := stdioTool(t, s, "read_tag", `{"driver":"plc","tag":"temp"}`); !bad || !strings.Contains(text, "ambiguous") || !strings.Contains(text, "device") {
		t.Fatalf("read guessed a device: %s", text)
	}
	one := tagsFromStdio(t, s, "read_tag", `{"driver":"plc","tag":"temp","device":"A"}`, 1, true).Tags["temp"]
	if one.Driver != "plc" || one.Device != "A" || one.Tag != "temp" || string(one.Value) != "11" || one.Quality != 2 || !one.Stale || one.Timestamp != "2026-01-01T00:00:00.123456789Z" {
		t.Fatalf("lost identity or freshness: %+v", one)
	}
	tagsFromStdio(t, s, "list_tags", `{"driver":"plc","device":"A","tag":"temp"}`, 2, true)
	tagsFromStdio(t, s, "read_tag", `{"driver":"plc","device":"a","tag":"temp"}`, 0, true)
	tagsFromStdio(t, s, "read_tag", `{"driver":"plc","tag":"emp"}`, 0, true)
	for _, path := range *paths {
		if path != "/tags/snapshot?driver=plc" {
			t.Fatal(*paths)
		}
	}
}

func TestListTagsWithoutDriverPreservesAllIdentities(t *testing.T) {
	srv, paths := fakeCoreC(t, 200, sampleSnapshot("", samplePoint("d1", "A", "temp", "uint64", "9007199254740993"), samplePoint("d2", "A", "temp", "uint64", "2")))
	s := &server{base: srv.URL, secret: "sekrit", client: srv.Client()}
	result := tagsFromStdio(t, s, "list_tags", `{"device":"A"}`, 2, true)
	if string(result.Tags[`["d1","A","temp"]`].Value) != "9007199254740993" || len(*paths) != 1 || (*paths)[0] != "/tags/snapshot" {
		t.Fatal(*paths, result)
	}
}

func TestBoundedTagListingNegotiation(t *testing.T) {
	points := make([]string, 51)
	for i := range points {
		points[i] = samplePoint("plc", "A", fmt.Sprintf("tag%02d", i), "uint64", "9007199254740993")
	}
	var headers []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		accept := r.Header.Get("Accept")
		headers = append(headers, accept)
		if accept != "" {
			_, _ = fmt.Fprintf(w, `{"scope":{"driver":"plc"},"matched":51,"truncated":true,"items":[%s]}`, strings.Join(points[:50], ","))
			return
		}
		_, _ = io.WriteString(w, sampleSnapshot("plc", points...))
	}))
	t.Cleanup(srv.Close)
	s := &server{base: srv.URL, client: srv.Client()}
	for _, limit := range []int{1, 50} {
		text, bad := stdioTool(t, s, "list_tags", fmt.Sprintf(`{"driver":"plc","limit":%d}`, limit))
		var result snapshotResult
		if bad || json.Unmarshal([]byte(text), &result) != nil || result.Matched != 51 || result.Returned != limit ||
			len(result.Tags) != limit || result.Complete == nil || *result.Complete || !strings.Contains(result.Note, "of 51") ||
			string(result.Tags["tag00"].Value) != "9007199254740993" {
			t.Fatalf("invalid listing: %s", text)
		}
	}
	tagsFromStdio(t, s, "list_tags", `{"driver":"plc"}`, 51, true)
	tagsFromStdio(t, s, "list_tags", `{"driver":"plc","tag":"tag50","limit":1}`, 1, true)
	tagsFromStdio(t, s, "read_tag", `{"driver":"plc","tag":"tag50"}`, 1, true)
	const profile = "application/json; profile=corec-point-list"
	if !slices.Equal(headers, []string{profile, profile, "", "", ""}) {
		t.Fatalf("unexpected Accept headers: %v", headers)
	}
}

func TestListingCoverageCannotWidenScopeOrHideMissingRows(t *testing.T) {
	p := samplePoint("plc", "A", "temp", "int16", "22")
	valid := `{"scope":{"driver":"plc"},"matched":1,"truncated":false,"items":[` + p + `]}`
	for _, body := range []string{
		strings.Replace(valid, `"matched":1`, `"matched":2`, 1),
		strings.Replace(valid, `"truncated":false`, `"truncated":true`, 1),
		strings.Replace(valid, `"driver":"plc"`, `"driver":"other"`, 1),
		strings.Replace(valid, `"items":`, `"points":[],"complete":true,"items":`, 1),
		strings.Replace(valid, `"matched":1`, `"matched":2`, 1)[:len(valid)-2] + "," + p + `]}`,
	} {
		srv, paths := fakeCoreC(t, 200, body)
		s := &server{base: srv.URL, secret: "sekrit", client: srv.Client()}
		if text, bad := stdioTool(t, s, "list_tags", `{"driver":"plc","limit":1}`); !bad || len(*paths) != 1 {
			t.Fatalf("bad listing accepted or retried: %s %v", text, *paths)
		}
	}
	srv, paths := fakeCoreC(t, 200, valid)
	s := &server{base: srv.URL, secret: "sekrit", client: srv.Client()}
	tagsFromStdio(t, s, "list_tags", `{"driver":"plc","limit":1}`, 1, true)
	if _, bad := stdioTool(t, s, "read_tag", `{"driver":"plc","tag":"temp"}`); !bad || len(*paths) != 2 {
		t.Fatal("listing accepted as exact read or retried")
	}
}

func TestTagFiltersNeverBroadenMalformedInput(t *testing.T) {
	srv, paths := fakeCoreC(t, 200, sampleSnapshot(""))
	s := &server{base: srv.URL, secret: "sekrit", client: srv.Client()}
	for _, name := range []string{"read_tag", "list_tags"} {
		for _, arg := range []string{`"device":null`, `"device":true`, `"device":1`, `"device":""`, `"device":"  "`, `"Device":"A"`, `"deivce":"A"`, `"prefix":"T"`} {
			if text, bad := stdioTool(t, s, name, `{"driver":"plc","tag":"temp",`+arg+`}`); !bad {
				t.Errorf("accepted %s: %s", arg, text)
			}
		}
	}
	for _, args := range []string{`{"driver":1}`, `{"tag":[]}`, `{"driver":" "}`, `{"tag":null}`, `{"limit":0}`, `{"limit":51}`, `{"limit":null}`, `{"limit":true}`, `{"limit":1.5}`, `{"limit":"1"}`} {
		if text, bad := stdioTool(t, s, "list_tags", args); !bad {
			t.Error(args, text)
		}
	}
	for _, args := range []string{`{}`, `{"driver":"plc"}`, `{"tag":"temp"}`, `{"driver":"plc","tag":"temp","limit":1}`} {
		if text, bad := stdioTool(t, s, "read_tag", args); !bad {
			t.Error(args, text)
		}
	}
	if len(*paths) != 0 {
		t.Fatalf("invalid filters reached backend: %v", *paths)
	}
}

func TestSnapshotFallbackIsExplicitAndPartial(t *testing.T) {
	point := samplePoint("plc", "B", "temp", "int16", "22")
	for _, status := range []int{404, 501} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var paths []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.Method+" "+r.URL.RequestURI())
				if r.URL.Path == "/tags/snapshot" {
					w.WriteHeader(status)
					return
				}
				_, _ = io.WriteString(w, `{"tags":{"temp":`+point+`},"complete":true}`)
			}))
			t.Cleanup(srv.Close)
			s := &server{base: srv.URL, client: srv.Client()}
			one := tagsFromStdio(t, s, "read_tag", `{"driver":"plc","tag":"temp"}`, 1, false)
			if one.Source != "/tags" || string(one.Tags["temp"].Value) != "22" {
				t.Fatal(one)
			}
			tagsFromStdio(t, s, "list_tags", `{"driver":"plc","device":"A"}`, 0, false)
			if strings.Join(paths, " ") != strings.TrimSpace(strings.Repeat("GET /tags/snapshot?driver=plc GET /tags?driver=plc ", 2)) {
				t.Fatal(paths)
			}
		})
	}
	body := strings.Replace(sampleSnapshot("plc", point), `"complete":true`, `"complete":false`, 1)
	srv, paths := fakeCoreC(t, 200, body)
	s := &server{base: srv.URL, secret: "sekrit", client: srv.Client()}
	tagsFromStdio(t, s, "read_tag", `{"driver":"plc","tag":"temp"}`, 1, false)
	if len(*paths) != 1 {
		t.Fatal(*paths)
	}
}

func TestInvalidSnapshotNeverFallsBack(t *testing.T) {
	point := samplePoint("plc", "B", "temp", "int16", "22")
	body := sampleSnapshot("plc", point)
	for _, tc := range []struct {
		status int
		body   string
	}{
		{400, body}, {401, body}, {429, body}, {500, body}, {503, body}, {204, ""},
		{200, `{"tags":{}}`}, {200, body + `{}`}, {200, sampleSnapshot("plc", point, point)},
		{200, sampleSnapshot("other", point)}, {200, sampleSnapshot("plc", strings.ReplaceAll(point, "plc", "other"))},
		{200, strings.Replace(body, `"complete":true`, `"complete":null`, 1)},
		{200, strings.Replace(body, `"device":"B"`, `"device":false`, 1)},
		{200, strings.Replace(body, `"quality":0`, `"quality":3`, 1)},
		{200, strings.Replace(body, `"tag":"temp"`, `"tag":"temp","tag":"other"`, 1)},
	} {
		srv, paths := fakeCoreC(t, tc.status, tc.body)
		s := &server{base: srv.URL, secret: "sekrit", client: srv.Client()}
		if text, bad := stdioTool(t, s, "list_tags", `{"driver":"plc"}`); !bad || len(*paths) != 1 || (*paths)[0] != "/tags/snapshot?driver=plc" {
			t.Errorf("invalid snapshot treated as evidence or retried: %d %s → %s %v", tc.status, tc.body, text, *paths)
		}
	}
}
