package main

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
)

// Keep status separate from payload. No string prefix or untrusted error
// message is evidence of a verdict or a successful control operation.
type restReply struct {
	status    int
	body      []byte
	attempted bool
	issue     string
}

func (s *server) context() context.Context {
	if s.ctx == nil {
		return context.Background()
	}
	return s.ctx
}

func (s *server) exchange(method, path string, payload []byte) restReply {
	return s.exchangeAccept(method, path, payload, "")
}

func (s *server) exchangeAccept(method, path string, payload []byte, accept string) restReply {
	if len(payload) > 1<<20 {
		return restReply{issue: "request exceeds the control-plane size limit"}
	}
	ctx := s.context()
	req, err := http.NewRequestWithContext(ctx, method, s.base+path, bytes.NewReader(payload))
	if err != nil {
		return restReply{issue: "invalid control-plane request"}
	}
	req.Header.Set("Authorization", "Bearer "+s.secret)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
		req.GetBody = nil // never replay the command body
	}
	client := *s.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if ctx.Err() != nil {
		return restReply{issue: "request cancelled before dispatch"}
	}
	r := restReply{attempted: true}
	resp, err := client.Do(req)
	if err != nil {
		r.issue = "request failed or cancelled"
		return r
	}
	defer resp.Body.Close()
	r.status = resp.StatusCode
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSafeResponseBytes+1))
	if err != nil || len(data) > maxSafeResponseBytes || ctx.Err() != nil {
		r.issue = "incomplete, cancelled or oversized response"
		return r
	}
	r.body = bytes.TrimSpace(data)
	return r
}

func (r restReply) problem() string {
	if r.issue != "" {
		return r.issue
	}
	return fmt.Sprintf("HTTP %d %s: invalid response or request refused", r.status, http.StatusText(r.status))
}

func (r restReply) result() (string, bool) {
	if r.issue != "" || r.status != http.StatusOK || len(r.body) == 0 || r.body[0] != '{' || !jsontext.Value(r.body).IsValid() {
		return r.problem(), true
	}
	return string(r.body), false
}

func validationVerdict(r restReply) (string, bool) {
	var result map[string]any
	if r.issue != "" || (r.status != http.StatusOK && r.status != http.StatusBadRequest) || jsonv2.Unmarshal(r.body, &result) != nil {
		return r.problem(), true
	}
	valid, ok := result["valid"].(bool)
	if !ok || (valid && r.status != http.StatusOK) {
		return r.problem(), true
	}
	for key, value := range result {
		if !validationField(key, value, valid) {
			return r.problem(), true
		}
	}
	if !valid {
		result["error"] = "error details redacted"
	}
	return evidenceJSON(result)
}

func validationField(key string, value any, valid bool) bool {
	switch key {
	case "valid", "env_materialization":
		_, ok := value.(bool)
		return ok
	case "error":
		text, ok := value.(string)
		return ok && (!valid || text == "")
	case "warnings", "restart_required":
		if value == nil {
			return true
		}
		entries, ok := value.([]any)
		for _, entry := range entries {
			if _, ok := entry.(string); !ok {
				return false
			}
		}
		return ok
	}
	return false
}
