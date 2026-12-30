package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type behaviorPost struct {
	Path   string
	Status int
	Body   json.RawMessage
}

type behaviorCase struct {
	Name, Tool, Error string
	Args, Expect      map[string]any
	Post              *behaviorPost
}

// Only the REST peer is simulated. Even an unexpected request stays in memory.
type behaviorHTTP struct {
	get        map[string]json.RawMessage
	post       *behaviorPost
	seen       map[string]bool
	unexpected []string
	posts      []map[string]any
}

func (h *behaviorHTTP) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		defer r.Body.Close()
	}
	path := r.URL.RequestURI()
	status, body := http.StatusOK, h.get[path]
	switch {
	case r.Method == http.MethodGet && body != nil:
		h.seen[path] = true
	case r.Method == http.MethodPost && h.post != nil && path == h.post.Path:
		var cmd map[string]any
		if err := json.NewDecoder(r.Body).Decode(&cmd); err != nil {
			return nil, err
		}
		h.posts = append(h.posts, cmd)
		id, _ := json.Marshal(cmd["request_id"])
		status = h.post.Status
		body = bytes.ReplaceAll(h.post.Body, []byte(`"$request_id"`), id)
	default:
		h.unexpected = append(h.unexpected, r.Method+" "+path)
		return nil, fmt.Errorf("unexpected %s %s", r.Method, path)
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(bytes.NewReader(body))}, nil
}

func TestToolBehavior(t *testing.T) {
	data, err := os.ReadFile("testdata/tool_behavior.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Get   map[string]json.RawMessage
		Cases []behaviorCase
	}
	if err := json.Unmarshal(data, &fixture); err != nil || len(fixture.Cases) == 0 {
		t.Fatalf("invalid or empty behavior fixture: %v", err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			h := &behaviorHTTP{get: fixture.Get, post: tc.Post, seen: make(map[string]bool)}
			s := &server{base: "http://corec.invalid", client: &http.Client{Transport: h}, write: true}
			args, err := json.Marshal(tc.Args)
			if err != nil {
				t.Fatal(err)
			}
			text, bad := stdioTool(t, s, tc.Tool, string(args))
			if len(h.unexpected) != 0 || (tc.Post == nil && len(h.posts) != 0) || (tc.Post != nil && len(h.posts) != 1) {
				t.Fatalf("unexpected requests: %v, POSTs: %v; result: %s", h.unexpected, h.posts, text)
			}
			var id string
			if tc.Post != nil {
				want := maps.Clone(tc.Args)
				if tc.Tool == "write_tag" {
					if len(h.seen) != len(fixture.Get) {
						t.Fatalf("incomplete write preflight: %v", h.seen)
					}
					id, _ = h.posts[0]["request_id"].(string)
					if id == "" {
						t.Fatal("missing write request_id")
					}
					want["request_id"] = id
				}
				if !reflect.DeepEqual(h.posts[0], want) {
					t.Fatalf("POST = %#v, want %#v", h.posts[0], want)
				}
			}
			tc.checkResult(t, text, bad, id)
		})
	}
}

func (tc behaviorCase) checkResult(t *testing.T, text string, bad bool, id string) {
	t.Helper()
	switch tc.Error {
	case "ambiguous":
		if !bad || !strings.Contains(strings.ToLower(text), "ambiguous") {
			t.Fatalf("expected ambiguous point error: %s", text)
		}
		return
	case "no-verdict":
		if !bad || !strings.Contains(text, "HTTP 400") || strings.Contains(text, `"valid"`) {
			t.Fatalf("expected HTTP failure without verdict: %s", text)
		}
		return
	case "":
	default:
		t.Fatalf("unknown error expectation: %s", tc.Error)
	}
	if len(tc.Expect) == 0 {
		t.Fatal("missing behavior expectation")
	}
	if tc.Tool == "write_tag" {
		outcome, _ := tc.Expect["outcome"].(string)
		receipt := checkReceipt(t, text, bad, outcome)
		if receipt.RequestID != id || (tc.Post != nil && receipt.Status != tc.Post.Status) {
			t.Fatalf("receipt does not match request %q: %s", id, text)
		}
		return
	}
	var got map[string]any
	if bad || json.Unmarshal([]byte(text), &got) != nil {
		t.Fatalf("expected tool evidence: %s", text)
	}
	for key, want := range tc.Expect {
		if key == "points" {
			checkBehaviorPoints(t, got["tags"], want)
		} else if !reflect.DeepEqual(got[key], want) {
			t.Errorf("%s = %#v, want %#v", key, got[key], want)
		}
	}
}

func checkBehaviorPoints(t *testing.T, tags, expected any) {
	t.Helper()
	rows, ok := tags.(map[string]any)
	want, valid := expected.([]any)
	if !ok || !valid || len(rows) != len(want) {
		t.Fatalf("tags = %#v, want %#v", tags, expected)
	}
	// The result is a map; compare the full tuples independently of display keys and order.
	remaining := slices.Clone(want)
	for _, row := range rows {
		p, _ := row.(map[string]any)
		tuple := []any{p["driver"], p["device"], p["tag"], p["value"]}
		i := slices.IndexFunc(remaining, func(v any) bool { return reflect.DeepEqual(v, tuple) })
		if i < 0 {
			t.Fatalf("unexpected point %#v, remaining: %#v", tuple, remaining)
		}
		remaining = slices.Delete(remaining, i, i+1)
	}
}
