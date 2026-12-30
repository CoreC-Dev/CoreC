package rule

import (
	"fmt"
	"testing"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

func BenchmarkMatchRulePlan(b *testing.B) {
	for _, tc := range []struct {
		name string
		miss string
	}{
		{"OneALL", ""},
		{"Tag100", `tag == 'absent%d'`},
		{"Driver100", `driver == 'absent%d' && tag == 't'`},
		{"TagThenDriver100", `tag == 't' && driver == 'absent%d'`},
		{"Numeric100", `value < -%d`},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var configs []core.RuleConfig
			if tc.miss != "" {
				for i := range 99 {
					configs = append(configs, core.RuleConfig{
						Name: fmt.Sprintf("miss%d", i), Match: fmt.Sprintf(tc.miss, i+1), Action: "drop",
					})
				}
			}
			configs = append(configs, core.RuleConfig{Name: "out", Match: "ALL", Action: "forward", Target: "sink"})
			eng := NewEngine()
			if err := eng.SetRules(configs); err != nil {
				b.Fatal(err)
			}
			point := core.DataPoint{Driver: "b", Tag: "t", Value: 42.0, Type: core.TypeFloat64, Timestamp: time.Now()}
			b.ReportAllocs()
			for b.Loop() {
				matches := eng.Match(point)
				if len(matches) != 1 || matches[0].Rule.Name() != "out" {
					b.Fatalf("unexpected matches: %v", matches)
				}
			}
			stats := eng.RuleStats()
			for i := range stats {
				s := &stats[i]
				if s.EvalErrors != 0 || s.HitCount+s.MissCount != uint64(b.N) || (s.HitCount == uint64(b.N)) != (s.Name == "out") {
					b.Fatalf("unexpected stats after %d matches: %+v", b.N, s)
				}
			}
		})
	}
}
