package engine

import (
	"context"
	"maps"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

func TestSchedulerPhaseEligibility(t *testing.T) {
	base := core.TagConfig{Name: "t", Interval: "100ms"}
	cfg := core.Config{Drivers: []core.DriverConfig{
		{Name: "first", Tags: []core.TagConfig{base}},
		{Name: "last", Tags: []core.TagConfig{{Name: "t", Interval: "0.1s"}}},
		{Name: "group", Tags: []core.TagConfig{{Name: "t", Group: "snapshot"}}},
		{Name: "trigger", Tags: []core.TagConfig{{Name: "f", TriggerGroup: "x"}, {Name: "d", Triggers: "f"}}},
		{Name: "deadline", Tags: []core.TagConfig{{Name: "t", ReadTimeout: "5ms"}}},
		{Name: "heartbeat", Tags: []core.TagConfig{{Name: "t", DeadBand: 1, EnforceInterval: "1s"}}},
		{Name: "watched", Tags: []core.TagConfig{base}, TagsFile: "tags", TagsInterval: "5s"},
		{Name: "mixed", Tags: []core.TagConfig{base, {Name: "t2", Interval: "200ms"}}},
		{Name: "single", Tags: []core.TagConfig{{Name: "t", Interval: "200ms"}}},
		{Name: "rack1", Settings: map[string]any{"host": "PLc"}, Tags: []core.TagConfig{base}},
		{Name: "rack2", Settings: map[string]any{"endpoint": "opc.tcp://plc:1111"}, Tags: []core.TagConfig{base}},
		{Name: "unknown", Settings: map[string]any{"interface": "shared"}, Tags: []core.TagConfig{base}},
	}}
	if got := startupPhases(&cfg, 100*time.Millisecond); len(got) != 0 {
		t.Fatalf("unrequested phasing: %v", got)
	}
	cfg.Global.Engine.SpreadReads = true
	want := map[string]time.Duration{"first": 0, "last": 50 * time.Millisecond}
	for range 2 {
		got := startupPhases(&cfg, 100*time.Millisecond)
		if !maps.Equal(got, want) {
			t.Fatalf("phase plan = %v, want %v", got, want)
		}
		slices.Reverse(cfg.Drivers)
	}
	cfg.DerivedTags = []core.DerivedTagConfig{{Name: "s", Expr: "first.t + last.t"}}
	if len(startupPhases(&cfg, time.Second)) != 0 {
		t.Fatal("derived dependencies may span drivers")
	}
}

func TestSchedulerPhaseWindow(t *testing.T) {
	for _, period := range []time.Duration{20 * time.Millisecond, 100 * time.Millisecond, time.Second} {
		cfg := &core.Config{}
		cfg.Global.Engine.SpreadReads = true
		for _, name := range []string{"a", "b", "c", "d"} {
			cfg.Drivers = append(cfg.Drivers, core.DriverConfig{Name: name, Tags: []core.TagConfig{{Name: "t", Interval: period.String()}}})
		}
		got := startupPhases(cfg, time.Second)
		for i, name := range []string{"a", "b", "c", "d"} {
			want := min(period, 100*time.Millisecond) * time.Duration(i) / 4
			if phase, ok := got[name]; !ok || phase != want || phase >= period {
				t.Fatalf("%s %s: phase %v, want %v", period, name, phase, want)
			}
		}
	}
}

func TestStaggeredDispatchBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const period = 100 * time.Millisecond
		ch := make(chan core.DataPoint, 8)
		for range cap(ch) {
			ch <- core.DataPoint{}
		}
		p := readPhase{priority: ch}
		for _, tc := range []struct {
			phase readPhase
			late  time.Duration
			want  time.Duration
		}{
			{readPhase{}, 0, 0},
			{p, 0, 20 * time.Millisecond},
			{p, 87 * time.Millisecond, 3 * time.Millisecond},
			{p, period, 0},
		} {
			start := time.Now()
			if !tc.phase.beforeDispatch(t.Context(), start.Add(-tc.late), period, 2) || time.Since(start) != tc.want {
				t.Fatalf("lag=%s: waited %s, want %s", tc.late, time.Since(start), tc.want)
			}
		}
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Millisecond, cancel)
		if p.beforeDispatch(ctx, time.Now(), period, 2) {
			t.Fatal("retired task released a delayed read")
		}
	})
}

func TestStaggeredBurstKeepsNextTick(t *testing.T) {
	registerMockTypes()
	synctest.Test(t, func(t *testing.T) {
		const period = 100 * time.Millisecond
		cfg := &core.Config{Global: core.GlobalConfig{Engine: core.EngineConfig{SpreadReads: true, PriorityReserve: 8}}}
		for _, name := range []string{"a", "b"} {
			cfg.Drivers = append(cfg.Drivers, core.DriverConfig{Name: name, Type: "mock-state", Tags: []core.TagConfig{{Name: "t", Interval: period.String()}}})
		}
		e := New().(*CoreCEngine)
		e.runtime.ctx = t.Context()
		if err := e.lifecycle.startScheduler(cfg.Global.Engine.PriorityReserve); err != nil {
			t.Fatal(err)
		}
		defer e.lifecycle.scheduler.Stop()
		bus := e.processing.dataBus
		ch := bus.HighPriorityChannel()
		for range cap(ch) {
			bus.PushHighPriority(core.DataPoint{Tag: "older"})
		}
		if err := e.driverReg.startDrivers(cfg); err != nil {
			t.Fatal(err)
		}
		time.Sleep(period + 2*time.Millisecond)
		synctest.Wait()
		for range cap(ch) {
			if point := <-ch; point.Tag != "older" {
				t.Fatalf("older point replaced: %+v", point)
			}
		}
		time.Sleep(period - 2*time.Millisecond)
		synctest.Wait()
		if len(ch) != 3 || bus.HighPriorityPushDropped() != 0 {
			t.Fatalf("got %d points, %d drops", len(ch), bus.HighPriorityPushDropped())
		}
		for _, want := range []string{"a", "b", "a"} {
			if point := <-ch; point.Driver != want || point.Tag != "t" {
				t.Fatalf("got %+v, want %s.t", point, want)
			}
		}
	})
}

func TestSchedulerStartupCadence(t *testing.T) {
	registerMockTypes()
	synctest.Test(t, func(t *testing.T) {
		const period = 100 * time.Millisecond
		e := New().(*CoreCEngine)
		e.runtime.ctx = t.Context()
		start := time.Now()
		type event struct {
			driver      string
			at, timeout time.Duration
		}
		reads := make(chan event, 12)
		s := NewScheduler(func(ctx context.Context, driver string, _ []string) ([]core.TagValue, error) {
			deadline, _ := ctx.Deadline()
			reads <- event{driver, time.Since(start), time.Until(deadline)}
			return nil, nil
		}, quietOnData, 0)
		e.lifecycle.scheduler = s
		if err := s.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		defer s.Stop()
		cfg := &core.Config{Drivers: []core.DriverConfig{
			{Name: "b", Type: "mock-state", Tags: []core.TagConfig{{Name: "x", Interval: "100ms"}, {Name: "y", Interval: "100ms"}, {Name: "z", Interval: "100ms"}}},
			{Name: "a", Type: "mock-state", Tags: []core.TagConfig{{Name: "x", Interval: "100ms"}}},
		}}
		cfg.Global.Engine.SpreadReads = true
		if err := e.driverReg.startDrivers(cfg); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5*period - time.Nanosecond)
		synctest.Wait()
		if len(reads) != 8 {
			t.Fatalf("read count = %d, want 4 cycles per driver", len(reads))
		}
		for cycle := 1; cycle <= 4; cycle++ {
			due := time.Duration(cycle) * period
			for _, want := range []event{{"a", due, period}, {"b", due + period/4, period}} {
				if got := <-reads; got != want {
					t.Fatalf("got %+v, want %+v", got, want)
				}
			}
		}
	})
}
