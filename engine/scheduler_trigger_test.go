package engine

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

func TestTriggerLastGoodCapturePrecedesDeadband(t *testing.T) {
	task := core.ScheduleTask{
		ID: "detail", Driver: "plc", Tags: []string{"flag", "detail"},
		GroupTrigger: map[string]string{"g": "flag"},
		GroupGated:   map[string][]string{"g": {"detail"}},
		DeadBands:    map[string]float64{"detail": 5},
	}
	runner, err := newTaskRunner(task)
	if err != nil {
		t.Fatal(err)
	}
	runner.lastValues["detail"] = 40
	flag := true
	var rounds [][]string
	read := func(_ context.Context, _ string, tags []string) ([]core.TagValue, error) {
		rounds = append(rounds, slices.Clone(tags))
		if slices.Equal(tags, []string{"flag"}) {
			return []core.TagValue{{Tag: "flag", Value: flag, Quality: core.QualityGood}}, nil
		}
		return []core.TagValue{{Tag: "detail", Value: 42, Type: core.TypeFloat64, Quality: core.QualityGood}}, nil
	}

	values, _, err := runner.readCycle(t.Context(), read)
	if err != nil {
		t.Fatal(err)
	}
	if filtered := applyDeadbandFilter(runner, values); slices.ContainsFunc(filtered, func(v core.TagValue) bool { return v.Tag == "detail" }) {
		t.Fatalf("detail should be filtered by deadband: %v", filtered)
	}
	flag = false
	values, plan, err := runner.readCycle(t.Context(), read)
	if err != nil || !slices.Equal(plan.suppressed, []string{"detail"}) {
		t.Fatalf("closed gate = %+v, err=%v", plan, err)
	}
	sample, ok := plan.lastReported(NewLatestCache(), "plc", "detail")
	if !ok || sample.value != 42 {
		t.Fatalf("filtered fresh detail was not retained: %+v, known=%t", sample, ok)
	}
	if len(values) != 1 || values[0].Tag != "flag" || !reflect.DeepEqual(rounds, [][]string{{"flag"}, {"detail"}, {"flag"}}) {
		t.Fatalf("cycle re-read detail or ordinary tags: values=%v rounds=%v", values, rounds)
	}
}

func TestSchedulerSuppressionSurvivesDeadbandAndErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := New().(*CoreCEngine)
		e.processing.dataBus = NewDataBus(64)
		e.processing.cache.Update(core.DataPoint{Driver: "plc", Tag: "detail", Value: -1, Quality: core.QualityBad})
		tick := 0
		read := func(_ context.Context, _ string, names []string) ([]core.TagValue, error) {
			if slices.Equal(names, []string{"flag"}) {
				tick++
				if tick == 4 {
					return nil, errors.New("unreachable flag")
				}
				value := 0
				if tick <= 2 {
					value = 1
				}
				return []core.TagValue{{Tag: "flag", Quality: core.QualityGood, Value: value}}, nil
			}
			if tick > 2 || !slices.Equal(names, []string{"detail"}) {
				t.Errorf("tick %d read %v", tick, names)
			}
			if tick == 2 {
				return []core.TagValue{{Tag: "detail", Quality: core.QualityBad, Value: -1}}, nil
			}
			return []core.TagValue{{Tag: "detail", Quality: core.QualityGood, Value: 42}}, nil
		}
		s := NewScheduler(read, e.lifecycle.onDriverData, 0)
		e.lifecycle.scheduler = s
		defer s.Stop()
		e.driverReg.scheduleDriverTags(core.DriverConfig{Name: "plc", Tags: []core.TagConfig{
			{Name: "flag", TriggerGroup: "alarms", DeadBand: 5, EnforceInterval: "4s"},
			{Name: "detail", Triggers: "flag"},
		}})
		bus := e.processing.dataBus.HighPriorityChannel()
		for cycle := 1; cycle <= 5; cycle++ {
			time.Sleep(time.Second)
			synctest.Wait()
			checkTriggerCycle(t, cycle, bus)
			h := s.Health()[0]
			if h.TriggerSkipsTotal != uint64(max(0, cycle-2)) || (h.ConsecutiveErrors == 1) != (cycle == 4) {
				t.Fatalf("cycle %d: health %+v", cycle, h)
			}
		}
		if h := s.Health()[0]; h.HeartbeatsTotal != 1 {
			t.Fatalf("heartbeat lost: %+v", h)
		}
	})
}

func checkTriggerCycle(t *testing.T, cycle int, bus <-chan core.DataPoint) {
	t.Helper()
	got := make(map[string]core.DataPoint)
	for len(bus) > 0 {
		v := <-bus
		if _, ok := got[v.Tag]; ok {
			t.Fatalf("duplicate tag %q at tick %d", v.Tag, cycle)
		}
		got[v.Tag] = v
	}
	if _, ok := got["flag"]; ok != (cycle == 1 || cycle == 5) {
		t.Fatalf("heartbeat/deadband at tick %d: %v", cycle, got)
	}
	detail, ok := got["detail"]
	wantQuality := []core.Quality{core.QualityGood, core.QualityBad, core.QualityUncertain, core.QualityUncertain, core.QualityUncertain}
	wantValue := []any{42, -1, nil, nil, nil}
	if !ok || detail.Quality != wantQuality[cycle-1] || detail.Value != wantValue[cycle-1] {
		t.Fatalf("wrong detail at tick %d: %v", cycle, got)
	}
}
