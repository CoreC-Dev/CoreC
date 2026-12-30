package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CoreC-Dev/CoreC/core"
)

type writeOutcomeDriver struct {
	mockDriver
	results []core.WriteResult
	err     error
	calls   int
}

func (d *writeOutcomeDriver) Write(context.Context, []core.WriteCommand) ([]core.WriteResult, error) {
	d.calls++
	return d.results, d.err
}

func checkWriteOutcomeResult(t *testing.T, res *core.WriteResult, requestID string, unknown bool) {
	t.Helper()
	if res == nil || res.Success || res.OutcomeUnknown != unknown || res.RequestID != requestID {
		t.Fatalf("result=%+v", res)
	}
	wire, err := json.Marshal(res)
	if err != nil || strings.Contains(string(wire), `"outcome_unknown"`) != unknown {
		t.Fatalf("wire=%s, error=%v", wire, err)
	}
}

func TestWriteOutcomeAudit(t *testing.T) {
	for _, tc := range []struct {
		name    string
		results []core.WriteResult
		err     error
		unknown bool
	}{
		{"lost ACK", []core.WriteResult{{Error: "request timed out", OutcomeUnknown: true}}, nil, true},
		{"refused", []core.WriteResult{{Error: "illegal data address"}}, nil, false},
		{"disconnected before dispatch", nil, errors.New("driver plc is not connected"), false},
		{"deadline", nil, context.DeadlineExceeded, true},
		{"connection lost", nil, io.EOF, true},
		{"missing", nil, nil, true},
		{"extra", []core.WriteResult{{Success: true}, {Success: true}}, nil, true},
		{"contradictory", []core.WriteResult{{Success: true, OutcomeUnknown: true}}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "writes.jsonl")
			e := auditEngine(t, path)
			d := &writeOutcomeDriver{results: tc.results, err: tc.err}
			installDriver(e, "plc", d)
			cmd := core.WriteCommand{Driver: "plc", Tag: "t", Value: true, Type: core.TypeBool, Source: "api", RequestID: "r1"}
			res, err := e.WriteTag(t.Context(), cmd)
			if d.calls != 1 || (tc.err != nil && !errors.Is(err, tc.err)) || (err != nil) != (tc.err != nil || len(tc.results) != 1 || tc.results[0].Success) {
				t.Fatalf("calls=%d, result=%+v, error=%v", d.calls, res, err)
			}
			if tc.unknown || err == nil {
				checkWriteOutcomeResult(t, res, cmd.RequestID, tc.unknown)
			}
			e.writes.writeAudits.close()
			history := auditEngine(t, path).WriteHistory()
			if len(history) != 1 || history[0].Success || history[0].OutcomeUnknown != tc.unknown || history[0].Error == "" || history[0].RequestID != cmd.RequestID {
				t.Fatalf("replayed audit=%+v", history)
			}
		})
	}
}
