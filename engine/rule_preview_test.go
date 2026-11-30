package engine

import (
	"strings"
	"testing"

	"github.com/CoreC-Dev/CoreC/core"
)

// PreviewRule (POST /rules/preview) evaluates a match expression against
// a sample point in a scratch rule engine, without touching the active
// rule set, and surfaces compile errors verbatim.

// newPreviewEngine returns the concrete engine behind engine.New().
func newPreviewEngine(t *testing.T) *CoreCEngine {
	t.Helper()
	e, ok := New().(*CoreCEngine)
	if !ok {
		t.Fatal("engine.New() did not return *CoreCEngine")
	}
	return e
}

func TestPreviewRuleMatch(t *testing.T) {
	e := newPreviewEngine(t)
	point := core.DataPoint{Driver: "plc1", Tag: "temperature", Value: 96.5, Type: core.TypeFloat64}

	matched, err := e.PreviewRule("tag == 'temperature' && value > 95", point)
	if err != nil {
		t.Fatalf("PreviewRule: %v", err)
	}
	if !matched {
		t.Error("matched=false, want true (value 96.5 > 95)")
	}
}

func TestPreviewRuleNoMatch(t *testing.T) {
	e := newPreviewEngine(t)
	point := core.DataPoint{Driver: "plc1", Tag: "temperature", Value: 20.0}

	matched, err := e.PreviewRule("tag == 'temperature' && value > 95", point)
	if err != nil {
		t.Fatalf("PreviewRule: %v", err)
	}
	if matched {
		t.Error("matched=true, want false (value 20 < 95)")
	}
}

func TestPreviewRuleInvalidExpression(t *testing.T) {
	e := newPreviewEngine(t)
	point := core.DataPoint{Tag: "temperature", Value: 20.0}

	_, err := e.PreviewRule("tag ==", point)
	if err == nil {
		t.Fatal(`expected a compile error for the invalid expression "tag ==", got nil`)
	}
	// The error must be verbatim enough for the frontend to display it:
	// it quotes the offending expression and carries the underlying
	// expr-lang error (EVALUATION errors must surface too — they must
	// not silently read as "not matched").
	if !strings.Contains(err.Error(), "tag ==") {
		t.Errorf("error should quote the offending expression, got %q", err.Error())
	}
	if !strings.Contains(err.Error(), "unexpected token") {
		t.Errorf("error should carry the underlying parser error, got %q", err.Error())
	}
}

// TestPreviewRulePropagatesEvalError pins the eval-error propagation at the
// engine boundary: a type-mismatched expression must return the
// evaluation error, not a silent matched=false.
func TestPreviewRulePropagatesEvalError(t *testing.T) {
	e := newPreviewEngine(t)
	strPoint := core.DataPoint{Tag: "name", Value: "hello", Type: core.TypeString}

	matched, err := e.PreviewRule("value > 90", strPoint)
	if err == nil {
		t.Fatalf("expected evaluation error for numeric comparison on string value, got matched=%v", matched)
	}
	if matched {
		t.Error("matched=true alongside an error")
	}
	if !strings.Contains(err.Error(), "expression evaluation failed") {
		t.Errorf("error = %q, want the evaluation-failure diagnosis", err.Error())
	}
}

func TestPreviewRuleDoesNotTouchActiveRules(t *testing.T) {
	e := newPreviewEngine(t)
	if err := e.SetRules([]core.RuleConfig{{Name: "prod", Match: "ALL", Action: "forward"}}); err != nil {
		t.Fatalf("SetRules: %v", err)
	}

	if _, err := e.PreviewRule("tag == 'preview-only'", core.DataPoint{Tag: "x"}); err != nil {
		t.Fatalf("PreviewRule: %v", err)
	}

	stats := e.GetRuleStats()
	if len(stats) != 1 || stats[0].Name != "prod" {
		t.Fatalf("active rule set changed by preview: %+v", stats)
	}
}

func TestPreviewRuleBatchSeparatesCompileAndEvaluationErrors(t *testing.T) {
	e := newPreviewEngine(t)
	points := []core.DataPoint{
		{Tag: "first", Value: "text", Type: core.TypeString},
		{Tag: "second", Value: "other", Type: core.TypeString},
	}
	results, compileErr := e.PreviewRuleBatch("value > 90", points)
	if compileErr != nil {
		t.Fatalf("valid expression returned compile error: %v", compileErr)
	}
	if len(results) != len(points) {
		t.Fatalf("results = %d, want %d", len(results), len(points))
	}
	for i, result := range results {
		if result.Err == nil || result.Matched {
			t.Errorf("result %d = %+v, want only a per-point evaluation error", i, result)
		}
	}

	results, compileErr = e.PreviewRuleBatch("value >", points)
	if compileErr == nil || len(results) != 0 {
		t.Fatalf("compile result = %v, %+v; want one compile error and no evaluations", compileErr, results)
	}
}
