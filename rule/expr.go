package rule

import (
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/types"
	"github.com/expr-lang/expr/vm"
)

// This file implements the rule expression engine using expr-lang/expr,
// translating the CoreC DSL to expr-lang/expr syntax, then compiling and
// evaluating via the library.
//
// Supported DSL syntax (translated to expr-lang/expr built-in operators):
//   field == 'value'        string equality           (native)
//   field != 'value'        string inequality          (native)
//   field =~ 'regex'        regex match (RE2)         → field matches 'regex'
//   field !~ 'regex'        regex non-match            → not (field matches 'regex')
//   field contains 'substr' substring containment      (native operator)
//   field suffix 'suffix'   suffix match              → field endsWith 'suffix'
//   field prefix 'prefix'   prefix match              → field startsWith 'prefix'
//   value > 90              numeric comparison          (native)
//   value == true           boolean equality            (native)
//   value == 42             numeric equality            (native)
//   value in 50..100        numeric range check        → value >= 50 && value <= 100
//   expr && expr            logical AND                 (native)
//   expr || expr            logical OR                  (native)
//   !expr                   logical NOT                 (native)
//   (expr)                  grouping                    (native)
//
// Fields: driver, device, group, tag, quality, type, value, timestamp

type exprNode interface {
	eval(point core.DataPoint) bool
	// evalErrors reports how many evaluation attempts failed (type
	// mismatches, unknown fields) and when the last failure happened.
	// Backs RuleStat.eval_errors.
	evalErrors() (count uint64, at time.Time)
}

// exprLangNode wraps a compiled expr-lang/expr program.
type exprLangNode struct {
	program    *vm.Program
	guard      matchGuard
	exposesEnv bool

	// errCount/errAt track evaluation failures for RuleStat exposure.
	errCount atomic.Uint64
	errAt    atomicTime
	// warned suppresses the "expression evaluation failed" log to
	// exactly once per rule — every subsequent failure is visible in
	// eval_errors instead of flooding the log at point frequency.
	warned atomic.Bool
}

func (n *exprLangNode) eval(point core.DataPoint) bool {
	return n.run(&vm.VM{}, pointEnv(point))
}

func (n *exprLangNode) run(machine *vm.VM, env map[string]any) bool {
	result, err := machine.Run(n.program, env)
	if err != nil {
		n.recordError(err)
		return false
	}
	b, ok := result.(bool)
	return ok && b
}

// evalErr is the error-propagating twin of eval, used by the preview
// path (POST /rules/preview) where the caller must learn WHY a match
// failed instead of seeing a bare false.
func (n *exprLangNode) evalErr(point core.DataPoint) (bool, error) {
	env := pointEnv(point)
	result, err := expr.Run(n.program, env)
	if err != nil {
		n.recordError(err)
		return false, fmt.Errorf("expression evaluation failed: %w", err)
	}
	b, ok := result.(bool)
	if !ok {
		return false, fmt.Errorf("expression evaluated to non-boolean %T", result)
	}
	return b, nil
}

func (n *exprLangNode) evalErrors() (uint64, time.Time) {
	return n.errCount.Load(), n.errAt.Load()
}

func (n *exprLangNode) recordError(err error) {
	n.errCount.Add(1)
	n.errAt.Store(time.Now())
	if n.warned.CompareAndSwap(false, true) {
		// One log per rule per process: the rule keeps silently
		// returning false on every failing point (eval_errors shows
		// the ongoing count), so the first occurrence carries the
		// full diagnosis.
		slog.Warn("rule match expression evaluation failed; the rule never matches on failing points until fixed (see rules eval_errors stat)",
			"error", err)
	}
}

// pointEnv builds the evaluation environment from a DataPoint.
// The raw point.Value is passed as-is so that boolean comparisons
// (value == true) and numeric comparisons (value > 50) both work
// via expr-lang/expr's runtime type dispatch.
func pointEnv(point core.DataPoint) map[string]any {
	return map[string]any{
		"driver":  point.Driver,
		"device":  point.Device,
		"group":   point.Group,
		"tag":     point.Tag,
		"quality": point.Quality.String(),
		"type":    point.Type.String(),
		"value":   point.Value,
		// timestamp is Unix milliseconds, numeric for comparisons.
		"timestamp": point.Timestamp.UnixMilli(),
	}
}

// translateExpr converts the CoreC DSL to expr-lang/expr syntax.
// Only the operators not native to expr-lang/expr are translated;
// everything else (==, !=, >, <, >=, <=, &&, ||, !) passes through unchanged.
//
// Each translation wraps the result in parentheses to preserve the
// original DSL's operator precedence, where unary ! applies to the
// entire comparison expression (e.g. !tag =~ 'x' means !(tag =~ 'x')).
// In expr-lang/expr, ! has higher precedence than comparison operators,
// so without parentheses !tag matches 'x' would parse as (!tag) matches 'x'.
func translateExpr(s string) string {
	s = reRegexMatch.ReplaceAllString(s, "($1 matches '$2')")
	s = reRegexNonMatch.ReplaceAllString(s, "not ($1 matches '$2')")
	s = reContains.ReplaceAllString(s, "($1 contains '$2')")
	s = reSuffix.ReplaceAllString(s, "($1 endsWith '$2')")
	s = rePrefix.ReplaceAllString(s, "($1 startsWith '$2')")
	// reRange is applied last and only outside single-quoted string literals,
	// to avoid corrupting regex patterns that happen to contain "word in N..M".
	s = replaceRangeOutsideStrings(s)
	return s
}

// replaceRangeOutsideStrings applies the range translation (in A..B → (>= A && <= B))
// only to matches that are NOT inside single-quoted string literals.
func replaceRangeOutsideStrings(s string) string {
	matches := reRange.FindAllStringSubmatchIndex(s, -1)
	if len(matches) == 0 {
		return s
	}

	// Positions of all single-quoted string literals in the (already partially translated) string.
	stringRanges := reStringLit.FindAllStringIndex(s, -1)

	var buf strings.Builder
	lastEnd := 0
	for _, m := range matches {
		start, end := m[0], m[1]
		buf.WriteString(s[lastEnd:start])

		insideString := false
		for _, sr := range stringRanges {
			if start >= sr[0] && end <= sr[1] {
				insideString = true
				break
			}
		}

		if insideString {
			buf.WriteString(s[start:end]) // keep original
		} else {
			field := s[m[2]:m[3]]
			lo := s[m[4]:m[5]]
			hi := s[m[6]:m[7]]
			fmt.Fprintf(&buf, "(%s >= %s && %s <= %s)", field, lo, field, hi)
		}
		lastEnd = end
	}
	buf.WriteString(s[lastEnd:])
	return buf.String()
}

var (
	reRegexMatch    = regexp.MustCompile(`(\w+)\s*=~\s*'([^']*)'`)
	reRegexNonMatch = regexp.MustCompile(`(\w+)\s*!~\s*'([^']*)'`)
	reContains      = regexp.MustCompile(`(\w+)\s+contains\s+'([^']*)'`)
	reSuffix        = regexp.MustCompile(`(\w+)\s+suffix\s+'([^']*)'`)
	rePrefix        = regexp.MustCompile(`(\w+)\s+prefix\s+'([^']*)'`)
	reRange         = regexp.MustCompile(`(\w+)\s+in\s+(-?\d+(?:\.\d+)?)\.\.(-?\d+(?:\.\d+)?)`)
	reStringLit     = regexp.MustCompile(`'[^']*'`)
)

// Keep the compile-time keys in sync with the runtime environment without
// narrowing value to the type of any particular sample.
var matchFields = func() types.Map {
	fields := types.Map{}
	for key, value := range pointEnv(core.DataPoint{}) {
		fields[key] = types.TypeOf(value)
	}
	fields["value"] = types.Any
	return fields
}()

func compileExpr(exprStr string) (exprNode, error) {
	translated := translateExpr(exprStr)

	if strings.TrimSpace(translated) == "" {
		return nil, fmt.Errorf("empty expression")
	}

	program, err := expr.Compile(translated, expr.Env(matchFields), expr.AsBool(), expr.DisableBuiltin("type"))
	if err != nil {
		return nil, fmt.Errorf("compile expression %q (translated: %q): %w", exprStr, translated, err)
	}

	// $env can pass the entire map to a callable value. Such programs
	// always get a private environment, even on a single point.
	n := &exprLangNode{program: program, exposesEnv: slices.Contains(program.Bytecode, vm.OpLoadEnv)}
	n.guard.collect(program.Node())
	return n, nil
}

// allNode matches everything.
type allNode struct{}

func (n *allNode) eval(_ core.DataPoint) bool { return true }

func (n *allNode) evalErrors() (uint64, time.Time) { return 0, time.Time{} }

// PreviewMatch compiles a standalone match expression and evaluates it
// against the sample point, PROPAGATING the evaluation error:
// a type mismatch must be visible to the rule
// author instead of silently reading as "not matched". Used by
// POST /rules/preview via core.RulePreviewer; the active rule set is
// never touched.
func PreviewMatch(match string, point core.DataPoint) (bool, error) {
	node, always, err := compilePreviewMatch(match)
	if err != nil {
		return false, err
	}
	if always {
		return true, nil
	}
	if en, ok := node.(*exprLangNode); ok {
		return en.evalErr(point)
	}
	return node.eval(point), nil
}

// PreviewMatchBatch compiles match once and evaluates each point against that
// isolated program. Only the returned top-level error is a compile error; a
// sample-specific type/evaluation failure stays attached to its own result.
func PreviewMatchBatch(match string, points []core.DataPoint) ([]core.RulePreviewCaseResult, error) {
	node, always, err := compilePreviewMatch(match)
	if err != nil {
		return nil, err
	}
	results := make([]core.RulePreviewCaseResult, len(points))
	if always {
		for i := range results {
			results[i].Matched = true
		}
		return results, nil
	}
	for i := range points {
		point := points[i]
		if en, ok := node.(*exprLangNode); ok {
			results[i].Matched, results[i].Err = en.evalErr(point)
		} else {
			results[i].Matched = node.eval(point)
		}
	}
	return results, nil
}

func compilePreviewMatch(match string) (node exprNode, always bool, err error) {
	trimmed := strings.TrimSpace(match)
	if trimmed == "" {
		return nil, false, fmt.Errorf("empty expression")
	}
	if strings.EqualFold(trimmed, "ALL") {
		return nil, true, nil
	}
	node, err = compileExpr(trimmed)
	return node, false, err
}
