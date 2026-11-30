package route

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CoreC-Dev/CoreC/core"
)

// ruleBatchMock answers per point: value > 90 matches, value == 42 fails with a
// per-case error, everything else does not match. The "fail" value lets a test
// distinguish "one sample is bad" from "the expression is broken".
type ruleBatchMock struct {
	mockEngineV2
	broken bool
}

func (m *ruleBatchMock) PreviewRule(_ string, point core.DataPoint) (bool, error) {
	if m.broken {
		return false, errors.New("unexpected token at position 4")
	}
	if _, ok := point.Value.(string); ok {
		return false, errors.New("cannot compare string with number")
	}
	if n, ok := point.Value.(float64); ok {
		if n == 42 {
			return false, errors.New("cannot compare string with number")
		}
		return n > 90, nil
	}
	return false, nil
}

func (m *ruleBatchMock) PreviewRuleBatch(match string, points []core.DataPoint) ([]core.RulePreviewCaseResult, error) {
	if m.broken {
		return nil, errors.New("unexpected token at position 4")
	}
	results := make([]core.RulePreviewCaseResult, len(points))
	for i := range points {
		results[i].Matched, results[i].Err = m.PreviewRule(match, points[i])
	}
	return results, nil
}

func batchServer(t *testing.T, engine core.Engine) *httptest.Server {
	t.Helper()
	SetEngine(engine)
	ts := newTestServer("", engine)
	t.Cleanup(func() {
		ts.Close()
		SetEngine(nil)
	})
	return ts
}

func postBatch(t *testing.T, ts *httptest.Server, body string) (out previewBatchResponse, status int) {
	t.Helper()
	resp := postJSONBody(t, ts, "/rules/preview/batch", body)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusOK {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("decode: %v (%s)", err, raw)
		}
	}
	return out, resp.StatusCode
}

func TestPreviewRuleBatchPerCaseVerdicts(t *testing.T) {
	ts := batchServer(t, &ruleBatchMock{})
	body := `{"match":"value > 90","cases":[
		{"point":{"driver":"d","tag":"t","value":95},"expected":true},
		{"point":{"driver":"d","tag":"t","value":20},"expected":true},
		{"point":{"driver":"d","tag":"t","value":20}}
	]}`
	out, status := postBatch(t, ts, body)
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	if len(out.Results) != 3 {
		t.Fatalf("results = %d, want 3", len(out.Results))
	}
	if !out.Results[0].Matched || !out.Results[0].OK {
		t.Errorf("case 0 = %+v, want matched and ok", out.Results[0])
	}
	if out.Results[1].Matched || out.Results[1].OK {
		t.Errorf("case 1 = %+v, want unmatched and not ok (expected true)", out.Results[1])
	}
	if !out.Results[2].OK {
		t.Errorf("case 2 = %+v, want ok (no expectation)", out.Results[2])
	}
	if out.CompileError != "" || out.Errors != 0 {
		t.Errorf("compile_error = %q, errors = %d, want none", out.CompileError, out.Errors)
	}
}

func TestPreviewRuleBatchReportsCompileErrorOnce(t *testing.T) {
	ts := batchServer(t, &ruleBatchMock{broken: true})
	body := `{"match":"value >","cases":[
		{"point":{"driver":"d","tag":"t","value":1}},
		{"point":{"driver":"d","tag":"t","value":2}}
	]}`
	out, status := postBatch(t, ts, body)
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	if out.CompileError == "" {
		t.Fatal("compile failure should be reported once at the batch level")
	}
	if out.Errors != 2 || len(out.Results) != 2 {
		t.Errorf("compile failure result = errors:%d cases:%d, want two unavailable case results", out.Errors, len(out.Results))
	}
	for i, result := range out.Results {
		if result.Error != "" {
			t.Errorf("compile error repeated in case %d: %q", i, result.Error)
		}
	}
}

func TestPreviewRuleBatchDoesNotMisclassifyRepeatedEvaluationErrors(t *testing.T) {
	ts := batchServer(t, &ruleBatchMock{})
	body := `{"match":"value > 90","cases":[
		{"point":{"driver":"d","tag":"a","type":"string","value":"alpha"}},
		{"point":{"driver":"d","tag":"b","type":"string","value":"beta"}}
	]}`
	out, status := postBatch(t, ts, body)
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	if out.CompileError != "" || out.Errors != 2 || len(out.Results) != 2 {
		t.Fatalf("same evaluation error was misclassified: %+v", out)
	}
	for i, result := range out.Results {
		if result.Error == "" {
			t.Errorf("case %d has no evaluation error", i)
		}
	}
}

func TestPreviewRuleBatchKeepsPerCaseErrorsDistinct(t *testing.T) {
	ts := batchServer(t, &ruleBatchMock{})
	body := `{"match":"value > 90","cases":[
		{"point":{"driver":"d","tag":"t","value":42}},
		{"point":{"driver":"d","tag":"t","value":95}}
	]}`
	out, status := postBatch(t, ts, body)
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	if out.CompileError != "" {
		t.Errorf("a single bad sample must not be reported as a compile error: %q", out.CompileError)
	}
	if out.Errors != 1 {
		t.Errorf("errors = %d, want 1", out.Errors)
	}
	if out.Results[0].Error == "" {
		t.Error("the failing case carries no message")
	}
	if !out.Results[1].Matched {
		t.Error("the healthy case should still be evaluated")
	}
}

func TestPreviewRuleBatchRejectsBadRequests(t *testing.T) {
	ts := batchServer(t, &ruleBatchMock{})
	cases := []string{
		`{"match":"","cases":[{"point":{}}]}`,
		`{"match":"value > 1","cases":[]}`,
		`{"match":"value > 1","cases":[` + strings.Repeat(`{"point":{}},`, 20) + `{"point":{}}]}`,
	}
	for _, body := range cases {
		_, status := postBatch(t, ts, body)
		if status != http.StatusBadRequest {
			t.Errorf("body %.40s…: status = %d, want 400", body, status)
		}
	}
}

func TestPreviewRuleBatchNotImplemented(t *testing.T) {
	ts := batchServer(t, &mockEngineV2{})
	_, status := postBatch(t, ts, `{"match":"value > 1","cases":[{"point":{}}]}`)
	if status != http.StatusNotImplemented {
		t.Errorf("status = %d, want 501", status)
	}
}
