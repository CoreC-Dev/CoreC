package rule

import (
	"fmt"
	"math"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

func TestMatchGuardPreviewParity(t *testing.T) {
	point := core.DataPoint{Driver: "b", Tag: "t", Value: "bad"}
	for _, tc := range []struct {
		match string
		hit   bool
		fails bool
	}{
		{`driver == 'a' && tag == 'x' || tag == 't'`, true, false},
		{`(driver == 'a' && tag == 'x') || tag == 't'`, true, false},
		{`driver == 'a' && (tag == 'x' || tag == 't')`, false, false},
		{`driver == 'a' && tag == 'x' || value > 0`, false, true},
		{`driver == 'a' && value > 0`, false, false},
		{`value > 0 && driver == 'a'`, false, true},
		{`tag == 't' && (value > 0 && driver == 'a')`, false, true},
		{`(tag == 't' && value > 0) && driver == 'a'`, false, true},
		{`tag == 'x' && value > 0 && driver == 'b'`, false, false},
		{`(tag == 't' || value > 0) && driver == 'b'`, true, false},
		{`!(driver == 'a' && tag == 't')`, true, false},
		{`driver == "\u0062" && tag == '\x74'`, true, false},
		{`driver == 'a' && tag == 'x' ? false : true`, true, false},
		{`driver == 'b' and tag == 't'`, true, false},
		{`driver == 'a' && tag == 'x' or tag =~ '^t$'`, true, false},
	} {
		t.Run(tc.match, func(t *testing.T) {
			hit, err := PreviewMatch(tc.match, point)
			if hit != tc.hit || (err != nil) != tc.fails {
				t.Fatalf("preview: hit=%t err=%v", hit, err)
			}
			eng := NewEngine()
			if err := eng.SetRules([]core.RuleConfig{{Name: "test", Match: tc.match, Action: "drop"}}); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if got := eng.Match(point); (len(got) == 1) != hit {
					t.Fatalf("matches=%v, preview=%t", got, hit)
				}
			}
			stat := eng.RuleStats()[0]
			if stat.HitCount+stat.MissCount != 2 || (stat.HitCount == 2) != hit || (stat.EvalErrors == 2) != tc.fails || stat.EvalAt.After(time.Unix(0, 0)) != tc.fails {
				t.Fatalf("unexpected counters: %+v", stat)
			}
		})
	}
}

// An expression can pass $env to user code through a dynamic value.
func TestMatchPrivateEnv(t *testing.T) {
	eng := NewEngine()
	if err := eng.SetRules([]core.RuleConfig{
		{Name: "before", Match: `tag != 't'`, Action: "drop"},
		{Name: "mutate", Match: `value($env)`, Action: "alert", Continue: true},
		{Name: "after", Match: `tag == 't'`, Action: "forward"},
	}); err != nil {
		t.Fatal(err)
	}
	var retained []map[string]any
	point := core.DataPoint{Tag: "t", Value: func(env map[string]any) bool {
		retained = append(retained, env)
		env["tag"] = "changed"
		return true
	}}
	for range 2 {
		got := eng.Match(point)
		if len(got) != 2 || got[0].Rule.Name() != "mutate" || got[1].Rule.Name() != "after" {
			t.Fatalf("unexpected matches: %v", got)
		}
	}
	retained[0]["tag"] = "again"
	if retained[1]["tag"] != "changed" {
		t.Fatal("environment leaked across calls")
	}
}

func TestMatchAgainstIndependentRules(t *testing.T) {
	configs := []core.RuleConfig{
		{Name: "end", Match: "ALL", Action: "forward", Target: "sink", Priority: 9},
		{Name: "driver", Match: `driver == 'a' && tag == 'x' || tag == 't'`, Action: "transform", Transform: &core.TransformConfig{Expression: "value + 1", TagRename: "out"}, Continue: true},
		{Name: "escaped-quote", Match: `driver == 'a\'b'`, Action: "alert", Continue: true},
		{Name: "escaped-slash", Match: `driver == 'a\\b'`, Action: "alert", Continue: true},
		{Name: "disabled", Match: `value > 4`, Action: "drop"},
		{Name: "range", Match: `value in -3..7`, Action: "mirror", Targets: []string{"one", "two"}, Continue: true},
		{Name: "large", Match: `value == 9007199254740993`, Action: "alert", Target: "ops", Continue: true},
		{Name: "fields", Match: `quality == 'good' && group == 'g' && device == 'd' && type == 'int64' && timestamp > 123`, Action: "forward", Target: "fields", Continue: true},
		{Name: "stop", Match: `tag == 't' && driver == 'b'`, Action: "drop"},
		{Name: "late", Match: `driver == 'unknown'`, Action: "drop"},
		{Name: "variable", Match: `let t = tag; t == 'x'`, Action: "alert", Continue: true},
	}
	fast, ref := NewEngine(), NewEngine()
	for _, eng := range []*Engine{fast, ref} {
		if err := eng.SetRules(configs); err != nil {
			t.Fatal(err)
		}
		if err := eng.SetRuleDisabledByName("disabled", true); err != nil {
			t.Fatal(err)
		}
	}
	for _, value := range []any{nil, true, "bad", int32(-3), uint16(7), float32(1.75), math.NaN(), int64(1<<53 + 1), uint64(math.MaxUint64)} {
		for _, driver := range []string{"a", "b", "a'b", `a\b`} {
			for _, tag := range []string{"t", "x"} {
				point := core.DataPoint{Driver: driver, Tag: tag, Value: value, Device: "d", Group: "g", Type: core.TypeInt64, Timestamp: time.UnixMilli(124)}
				compareMatch(t, fast, ref, point)
			}
		}
	}
	got, want := fast.RuleStats(), ref.RuleStats()
	for i := range got {
		for _, s := range []*core.RuleStat{&got[i], &want[i]} {
			if (s.HitCount > 0) != s.HitAt.After(time.Unix(0, 0)) || (s.MissCount > 0) != s.MissAt.After(time.Unix(0, 0)) || (s.EvalErrors > 0) != s.EvalAt.After(time.Unix(0, 0)) {
				t.Fatalf("missing or unexpected timestamp: %+v", s)
			}
			s.HitAt, s.MissAt, s.EvalAt = time.Time{}, time.Time{}, time.Time{}
		}
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Fatalf("stats: got %+v, want %+v", got[i], want[i])
		}
	}
}

func compareMatch(t *testing.T, fast, ref *Engine, point core.DataPoint) {
	t.Helper()
	matches := fast.Match(point)
	for _, r := range ref.Rules() {
		if !r.Match(point) {
			continue
		}
		if len(matches) == 0 || matches[0].Rule.Name() != r.Name() || matches[0].Rule.Action() != r.Action() || !reflect.DeepEqual(matches[0].Targets, r.Targets()) || !reflect.DeepEqual(matches[0].Transform, r.Transform()) {
			t.Fatalf("point %+v: expected rule %q, remaining results %v", point, r.Name(), matches)
		}
		matches = matches[1:]
		if !r.Continue() {
			break
		}
	}
	if len(matches) != 0 {
		t.Fatalf("point %+v: unexpected matches %v", point, matches)
	}
}

type matchProbe struct{ calls int }

func (*matchProbe) Name() string  { return "probe" }
func (*matchProbe) Count() int    { return 1 }
func (*matchProbe) Update() error { return nil }
func (p *matchProbe) Match(point core.DataPoint) bool {
	p.calls++
	return point.Driver == "b" && point.Tag == "t" && point.Value == uint64(math.MaxUint64)
}

func TestMatchSubRuleAndProvider(t *testing.T) {
	eng := NewEngine()
	probe := &matchProbe{}
	eng.AddProvider(probe)
	if err := eng.SetSubRules(map[string][]core.RuleConfig{
		"group": {
			{Name: "nested", Match: `driver == 'a' && tag == 'x' || tag == 't'`, Action: "drop"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := eng.SetRules([]core.RuleConfig{
		{Name: "first", Match: `tag != 't'`, Action: "drop"},
		{Name: "sub", Match: "SUB-RULE:group", Action: "alert", Continue: true},
		{Name: "probe", Match: "RULE-SET:probe", Action: "mirror", Continue: true},
		{Name: "last", Match: `tag == 't'`, Action: "forward"},
		{Name: "unreached", Match: "RULE-SET:probe", Action: "drop"},
	}); err != nil {
		t.Fatal(err)
	}
	matches := eng.Match(core.DataPoint{Driver: "b", Tag: "t", Value: uint64(math.MaxUint64)})
	if len(matches) != 3 || matches[0].Rule.Name() != "sub" || matches[1].Rule.Name() != "probe" || matches[2].Rule.Name() != "last" {
		t.Fatalf("unexpected matches: %v", matches)
	}
	if probe.calls != 1 || eng.subEngines["group"].RuleStats()[0].HitCount != 1 {
		t.Fatalf("provider calls=%d, nested stats=%+v", probe.calls, eng.subEngines["group"].RuleStats())
	}
}

func TestConcurrentMatchReload(t *testing.T) {
	eng := NewEngine()
	install := func(generation int) {
		name := fmt.Sprint(generation)
		if err := eng.SetRules([]core.RuleConfig{
			{Name: name + "/start", Match: `value > 0`, Action: "alert", Continue: true},
			{Name: name, Match: `tag == string(value) && driver == tag`, Action: "forward"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	install(0)
	var wg sync.WaitGroup
	for i := 1; i <= 4; i++ {
		wg.Go(func() {
			point := core.DataPoint{Driver: fmt.Sprint(i), Tag: fmt.Sprint(i), Value: i}
			for range 100 {
				results := eng.Match(point)
				if len(results) != 2 || results[0].Rule.Name() != results[1].Rule.Name()+"/start" {
					t.Errorf("inconsistent point or generation: %v", results)
					return
				}
			}
		})
	}
	for i := range 8 {
		install(i + 1)
	}
	wg.Wait()
}
