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

func TestTriggerCrossPeriodConditionIsDeliveredOnce(t *testing.T) {
	task := core.ScheduleTask{
		ID: "detail", Driver: "plc", Tags: []string{"detail", "plain"},
		GroupTrigger: map[string]string{"detail-group": "flag"},
		GroupGated:   map[string][]string{"detail-group": {"detail"}},
	}
	runner, err := newTaskRunner(task)
	if err != nil {
		t.Fatal(err)
	}
	var rounds [][]string
	read := func(_ context.Context, _ string, tags []string) ([]core.TagValue, error) {
		rounds = append(rounds, slices.Clone(tags))
		if slices.Equal(tags, []string{"flag"}) {
			return []core.TagValue{
				{Tag: "flag", Value: false, Quality: core.QualityGood},
				{Tag: "unrelated", Value: true, Quality: core.QualityGood},
				{Tag: "flag", Value: true, Quality: core.QualityGood},
			}, nil
		}
		return []core.TagValue{
			{Tag: "detail", Value: 42, Quality: core.QualityGood},
			{Tag: "plain", Value: 7, Quality: core.QualityGood},
		}, nil
	}

	values, plan, err := runner.readCycle(t.Context(), read)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rounds, [][]string{{"flag"}, {"detail", "plain"}}) {
		t.Fatalf("read rounds = %v, want condition then details/plain exactly once", rounds)
	}
	if len(plan.conditions) != 1 || plan.conditions[0].Tag != "flag" || plan.conditions[0].Value != true {
		t.Fatalf("sampled related conditions = %v, want one fresh flag", plan.conditions)
	}
	if len(values) != 3 || values[0].Tag != "flag" || values[1].Tag != "detail" || values[2].Tag != "plain" {
		t.Fatalf("cycle values = %v, want flag + detail + plain", values)
	}
}

func TestTriggerDetailReadFailureInvalidatesLastSample(t *testing.T) {
	fault := errors.New("detail read failed")
	for _, tc := range []struct {
		name   string
		values []core.TagValue
		err    error
	}{
		{"bad", []core.TagValue{{Tag: "d1", Value: 9, Quality: core.QualityBad}}, nil},
		{"uncertain", []core.TagValue{{Tag: "d1", Value: 9, Quality: core.QualityUncertain}}, nil},
		{"nil", []core.TagValue{{Tag: "d1", Quality: core.QualityGood}}, nil},
		{"tag error", []core.TagValue{{Tag: "d1", Value: 9, Quality: core.QualityGood, Error: fault}}, nil},
		{"missing", []core.TagValue{{Tag: "d2", Value: 9, Quality: core.QualityGood}}, nil},
		{"failed", []core.TagValue{{Tag: "d1", Value: 9, Quality: core.QualityGood}}, fault},
		{"expired between passes", nil, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runner := newTriggerRunner()
				rec := &triggerRecorder{values: map[string]any{"alarm": true, "d1": 42}}
				if _, _, err := runner.readCycle(t.Context(), rec.read); err != nil {
					t.Fatal(err)
				}
				checkFailedTriggerRead(t, runner, tc.values, tc.err)
				replacement := newTriggerRunner()
				transferTriggerDetails(runner, replacement)
				checkUnknownDetail(t, replacement)
			})
		})
	}
}

func checkFailedTriggerRead(t *testing.T, runner *taskRunner, values []core.TagValue, wantErr error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, _, err := runner.readCycle(ctx, func(ctx context.Context, _ string, tags []string) ([]core.TagValue, error) {
		if slices.Equal(tags, []string{"alarm"}) {
			if wantErr == context.DeadlineExceeded {
				<-ctx.Done()
			}
			return []core.TagValue{{Tag: "alarm", Value: true, Quality: core.QualityGood}}, nil
		}
		if ctx.Err() != nil {
			t.Fatal("started a detail read after expiry")
		}
		return values, wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("read error = %v, want %v", err, wantErr)
	}
	checkUnknownDetail(t, runner)
}

func checkUnknownDetail(t *testing.T, runner *taskRunner) {
	t.Helper()
	rec := &triggerRecorder{values: map[string]any{"alarm": false}}
	_, plan, err := runner.readCycle(t.Context(), rec.read)
	if err != nil || !slices.Contains(plan.suppressed, "d1") {
		t.Fatalf("closed gate = %+v, err=%v", plan, err)
	}
	if sample, ok := plan.lastReported(NewLatestCache(), "plc", "d1"); !ok || sample.value != nil {
		t.Fatalf("failed detail revived a numeric sample: %+v, known=%t", sample, ok)
	}
}

func transferTriggerDetails(old, replacement *taskRunner) {
	s := &scheduler{tasks: map[string]*taskRunner{replacement.task.ID: replacement}}
	restoreTriggerSamples(s, "plc", []*triggerGate{old.gate}, map[string]bool{"d1": true, "d2": true})
}

func TestTriggerRestoreKeepsReplacementObservations(t *testing.T) {
	old, replacement := newTriggerRunner(), newTriggerRunner()
	now := time.Now()
	old.gate.rememberDetails([]core.TagValue{
		{Tag: "d1", Value: 42, Quality: core.QualityGood, Timestamp: now},
		{Tag: "d2", Value: 42, Quality: core.QualityGood, Timestamp: now},
	})
	replacement.gate.rememberDetails([]core.TagValue{
		{Tag: "d1", Value: 9, Quality: core.QualityBad, Timestamp: now.Add(-time.Hour)},
		{Tag: "d2", Value: 7, Quality: core.QualityGood, Timestamp: now},
	})
	transferTriggerDetails(old, replacement)
	checkUnknownDetail(t, replacement)
	plan := &triggerPlan{gate: replacement.gate}
	if sample, ok := plan.lastReported(NewLatestCache(), "plc", "d2"); !ok || sample.value != 7 {
		t.Fatalf("replacement observation overwritten: %+v, known=%t", sample, ok)
	}
}

func TestTriggerInstalledPeriodPlans(t *testing.T) {
	e := newTestEngine(t)
	e.lifecycle.scheduler = newSchedulerForTest(t)
	e.lifecycle.defaultTagInterval = time.Hour
	e.driverReg.drivers["plc"] = &intervalDriver{recordingDriver: newRecordingDriver("plc"), floor: time.Hour}
	e.driverReg.scheduleDriverTags(core.DriverConfig{Name: "plc", Tags: []core.TagConfig{
		{Name: "first", Interval: "10m", Triggers: "flag", ReadTimeout: "50ms"},
		{Name: "other", Interval: "2h"},
		{Name: "flag", TriggerGroup: "alarms", DeadBand: 1, EnforceInterval: "2h"},
		{Name: "plain", Interval: "20m", ReadTimeout: "80ms"},
		{Name: "second", Triggers: "alarms"},
		{Name: "alarms", TriggerGroup: "flag"},
		{Name: "third", Triggers: "flag", Interval: "3600s"},
		{Name: "slow", Triggers: "flag", Interval: "3h"},
		{Name: "cmd", Triggers: "flag", Protect: "write-only"},
	}})
	s := e.lifecycle.scheduler
	s.mu.RLock()
	defer s.mu.RUnlock()
	fast, other, slow := s.tasks["plc_1h0m0s"], s.tasks["plc_2h0m0s"], s.tasks["plc_3h0m0s"]
	if len(s.tasks) != 3 || fast == nil || other == nil || slow == nil {
		t.Fatalf("unexpected tasks: %v", s.tasks)
	}
	checkTriggerPeriods(t, fast, other, slow)
}

func checkTriggerPeriods(t *testing.T, fast, other, slow *taskRunner) {
	t.Helper()
	if fast.task.ReadTimeout != 80*time.Millisecond || fast.task.DeadBands["flag"] != 1 || fast.task.EnforceIntervals["flag"] != 2*time.Hour {
		t.Fatalf("lost effective-period parameters: %+v", fast.task)
	}
	if other.gate != nil || other.task.DeadBands != nil || other.task.EnforceIntervals != nil || slow.task.DeadBands != nil {
		t.Fatal("unrelated filters or gates leaked into another period")
	}
	rec := &triggerRecorder{values: map[string]any{"flag": true, "alarms": false}}
	values, plan, err := fast.readCycle(t.Context(), rec.read)
	if err != nil || len(values) != 5 || !slices.Equal(plan.suppressed, []string{"second"}) {
		t.Fatalf("mixed cycle: values=%v plan=%+v err=%v", values, plan, err)
	}
	values, plan, err = other.readCycle(t.Context(), rec.read)
	if err != nil || len(values) != 1 || values[0].Tag != "other" || plan != nil {
		t.Fatalf("unrelated cycle: values=%v plan=%+v err=%v", values, plan, err)
	}
	values, _, err = slow.readCycle(t.Context(), rec.read)
	if err != nil || len(values) != 2 || values[0].Tag != "flag" || values[1].Tag != "slow" {
		t.Fatalf("slow cycle: values=%v err=%v, want one fresh flag then slow", values, err)
	}
	want := [][]string{{"flag", "alarms"}, {"first", "plain", "third"}, {"other"}, {"flag"}, {"slow"}}
	if got := rec.rounds(); !reflect.DeepEqual(got, want) {
		t.Fatalf("requests %v, want %v", got, want)
	}
}

func TestTriggerRejectsUnreadableConditionBeforeReplacement(t *testing.T) {
	registerMockTypes()
	e := New().(*CoreCEngine)
	e.runtime.ctx = t.Context()
	e.lifecycle.scheduler = newSchedulerForTest(t)
	cfg := core.DriverConfig{Name: "plc", Type: "mock-state", Tags: []core.TagConfig{{Name: "t", Interval: "1h"}}}
	if err := e.AddDriver(cfg); err != nil {
		t.Fatal(err)
	}
	defer e.RemoveDriver(cfg.Name)
	old, _ := e.GetDriver(cfg.Name)
	if err := e.PauseDriver(cfg.Name); err != nil {
		t.Fatal(err)
	}
	cfg.Tags = []core.TagConfig{{Name: "flag", TriggerGroup: "g", Protect: "write-only"}, {Name: "d", Triggers: "flag"}}
	if err := e.AddDriver(cfg); err == nil {
		t.Fatal("write-only condition allowed")
	}
	if got, _ := e.GetDriver(cfg.Name); got != old {
		t.Fatal("failed validation replaced the live driver")
	}
	cfg.Tags = []core.TagConfig{{Name: "t2", Interval: "2h"}}
	if err := e.AddDriver(cfg); err != nil {
		t.Fatal(err)
	}
	s := e.lifecycle.scheduler
	if !slices.Equal(taskIDs(s), []string{"plc_2h0m0s"}) || !slices.Equal(s.PausedDrivers(), []string{"plc"}) {
		t.Fatalf("replacement left stale tasks or lost pause: tasks=%v paused=%v", taskIDs(s), s.PausedDrivers())
	}
}

func TestTriggerSharedDeadlineAndPartialFailures(t *testing.T) {
	task := core.ScheduleTask{Tags: []string{"flag", "plain", "d"}, GroupTrigger: map[string]string{"g": "flag"}, GroupGated: map[string][]string{"g": {"d"}}}
	r, err := newTaskRunner(task)
	if err != nil {
		t.Fatal(err)
	}
	for _, fail := range []string{"flag", "details", "expired"} {
		t.Run(fail, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
			defer cancel()
			calls := 0
			fault := errors.New("read failed")
			values, plan, readErr := r.readCycle(ctx, func(c context.Context, _ string, tags []string) ([]core.TagValue, error) {
				calls++
				if c != ctx {
					t.Fatal("deadline replaced between reads")
				}
				if calls == 1 {
					if fail == "flag" {
						return nil, fault
					}
					if fail == "expired" {
						cancel()
					}
					return []core.TagValue{{Tag: "flag", Value: true, Quality: core.QualityGood}}, nil
				}
				if fail == "details" {
					return nil, fault
				}
				if !slices.Equal(tags, []string{"plain"}) {
					t.Fatalf("condition failure must not gate plain or release d: %v", tags)
				}
				return []core.TagValue{{Tag: "plain"}}, nil
			})
			if fail == "expired" {
				if calls != 1 || !errors.Is(readErr, context.Canceled) {
					t.Fatalf("started second pass after cancellation: calls=%d err=%v", calls, readErr)
				}
				return
			}
			if calls != 2 || !errors.Is(readErr, fault) || len(values) != 1 {
				t.Fatalf("lost partial success/error: %v %v, calls=%d", values, readErr, calls)
			}
			if fail == "flag" && (values[0].Tag != "plain" || !slices.Equal(plan.suppressed, []string{"d"})) || fail == "details" && values[0].Tag != "flag" {
				t.Fatalf("wrong partial results: %v, %+v", values, plan)
			}
		})
	}
}
