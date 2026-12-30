package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

// A deadline may already be in the past while the timer callback is runnable.
type delayedReadTimer struct {
	context.Context
	deadline time.Time
}

func (c delayedReadTimer) Deadline() (time.Time, bool) { return c.deadline, true }

func TestReadBudgetBeforeEachPass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newTriggerRunner()
		ctx := delayedReadTimer{Context: t.Context(), deadline: time.Now().Add(time.Millisecond)}
		calls := 0
		read := func(context.Context, string, []string) ([]core.TagValue, error) {
			calls++
			time.Sleep(time.Millisecond)
			return []core.TagValue{{Tag: "alarm", Value: true, Quality: core.QualityGood}}, nil
		}
		values, _, err := r.readCycle(ctx, read)
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "before detail read") || calls != 1 || len(values) != 1 || values[0].Tag != "alarm" {
			t.Fatalf("expired between passes: calls=%d values=%v err=%v", calls, values, err)
		}
		values, _, err = r.readCycle(ctx, read)
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "before first read") || calls != 1 || len(values) != 0 {
			t.Fatalf("expired before first pass: calls=%d values=%v err=%v", calls, values, err)
		}
	})
}

func TestReadBudgetPreservesCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r := newTriggerRunner()
	_, _, err := r.readCycle(ctx, func(context.Context, string, []string) ([]core.TagValue, error) {
		t.Fatal("cancelled cycle reached driver")
		return nil, nil
	})
	if !errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wrong cancellation cause: %v", err)
	}
}

func TestExpiredReadCannotReachDriver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := New().(*CoreCEngine)
		d := newScaleMockDriver("plc", []string{"x"})
		e.driverReg.drivers[d.name] = d
		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		<-ctx.Done()
		values, err := e.lifecycle.readFromDriver(ctx, d.name, d.tags)
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "before driver I/O") || len(values) != 0 {
			t.Fatalf("driver ignored an expired context: values=%v err=%v", values, err)
		}
		if values, err = e.lifecycle.readFromDriver(t.Context(), d.name, d.tags); err != nil || len(values) != 1 {
			t.Fatalf("subsequent read: values=%v err=%v", values, err)
		}
	})
}

func TestSustainedCycleFollowsScheduledTicks(t *testing.T) {
	epoch := time.Unix(1, 0)
	if _, ok := sustainedCycle(epoch, epoch.Add(sustainedPeriod-time.Nanosecond)); ok {
		t.Fatal("a callback before the first period is not a scheduled read")
	}
	for _, want := range []uint64{0, 2, 3, 863999} {
		for _, offset := range []time.Duration{0, time.Millisecond, sustainedPeriod - time.Nanosecond} {
			tick := epoch.Add(time.Duration(want+1)*sustainedPeriod + offset)
			if got, ok := sustainedCycle(epoch, tick); !ok || got != want {
				t.Fatalf("cycle %d offset %s mapped to (%d, %t)", want, offset, got, ok)
			}
		}
	}
}

func publishSustainedFrame(t *testing.T, d *sustainedDriver, values []core.TagValue) {
	t.Helper()
	for i := range values {
		v := &values[i]
		p := core.DataPoint{
			Driver: d.name, Tag: v.Tag, Value: v.Value, Timestamp: v.Timestamp,
			Quality: v.Quality, Type: v.Type, Metadata: map[string]string{"rule": "all"},
		}
		if err := d.sink.Publish(t.Context(), p); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSustainedFrameRejectsDuplicatesAndWrongTimestamp(t *testing.T) {
	s, _ := newSustainedLoad(1, 2)
	d := s.drivers[0]
	d.epoch = time.Now().Add(-sustainedPeriod)
	d.runner = &taskRunner{timing: readTiming{tick: d.due(0)}}
	values, err := d.Read(t.Context(), d.tags)
	if err != nil || len(values) != sustainedTags {
		t.Fatalf("first frame: %d points, err=%v", len(values), err)
	}
	forged := values[0]
	forged.Timestamp = forged.Timestamp.Add(time.Nanosecond)
	publishSustainedFrame(t, d, []core.TagValue{forged})
	publishSustainedFrame(t, d, values[:1])
	publishSustainedFrame(t, d, values)     // first tag duplicated while in flight
	publishSustainedFrame(t, d, values[:1]) // replay after retirement
	if d.next != 1 || s.unique != sustainedTags || s.duplicates != 2 || s.invalid != 1 {
		t.Fatalf("retired=%d unique=%d duplicates=%d invalid=%d", d.next, s.unique, s.duplicates, s.invalid)
	}
}

func TestSustainedLateWakeupKeepsOriginalDueTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := newSustainedLoad(1, 2)
		d := s.drivers[0]
		d.epoch = time.Now()
		d.runner = &taskRunner{timing: readTiming{tick: d.due(0)}}
		time.Sleep(2 * sustainedPeriod)
		values, err := d.Read(t.Context(), d.tags)
		if err != nil || len(values) != sustainedTags || s.late != 1 || s.skipped != 0 {
			t.Fatalf("real wakeup delay not counted: late=%d skipped=%d err=%v", s.late, s.skipped, err)
		}
		publishSustainedFrame(t, d, values)
		if d.next != 1 || s.dueAge.max != sustainedPeriod {
			t.Fatalf("retired=%d due->sink max=%s", d.next, s.dueAge.max)
		}
	})
}

func TestSustainedExpiredCycleLeavesHoleNotPermanentLag(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := newSustainedLoad(1, 4)
		d := s.drivers[0]
		d.runner = &taskRunner{task: core.ScheduleTask{Driver: d.name, Tags: d.tags}}
		if err := d.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		read := func(ctx context.Context, _ string, tags []string) ([]core.TagValue, error) {
			return d.Read(ctx, tags)
		}
		for seq := range s.cycles {
			d.runner.timing.tick = d.due(seq)
			time.Sleep(time.Until(d.runner.timing.tick))
			ctx, cancel := context.WithTimeout(t.Context(), sustainedPeriod)
			if seq == 1 {
				<-ctx.Done()
			}
			values, _, err := d.runner.readCycle(ctx, read)
			cancel()
			if seq == 1 {
				if !errors.Is(err, context.DeadlineExceeded) || len(values) != 0 {
					t.Fatalf("expired read: values=%v err=%v", values, err)
				}
				continue
			}
			if err != nil || len(values) != sustainedTags || values[0].Value != seq*sustainedTags {
				t.Fatalf("cycle %d: %d points, err=%v", seq, len(values), err)
			}
			publishSustainedFrame(t, d, values)
		}
		if s.skipped != 1 || d.next != 1 || d.reads != 3 || s.unique != s.expected-sustainedTags || s.invalid+s.late+s.early+s.duplicates != 0 {
			t.Fatalf("skipped=%d retired=%d reads=%d unique=%d invalid=%d late=%d early=%d duplicates=%d", s.skipped, d.next, d.reads, s.unique, s.invalid, s.late, s.early, s.duplicates)
		}
		// A later valid callback cannot legitimize a forged ID in the gap.
		p := core.DataPoint{Driver: d.name, Tag: d.tags[0], Value: uint64(sustainedTags), Timestamp: time.Now(), Quality: core.QualityGood, Type: core.TypeUint64, Metadata: map[string]string{"rule": "all"}}
		if err := s.Publish(t.Context(), p); err != nil || s.invalid != 1 || s.unique != 3*sustainedTags {
			t.Fatalf("accepted never-issued ID: %d invalid, %d unique, err=%v", s.invalid, s.unique, err)
		}
		select {
		case <-s.done:
			t.Fatal("reported complete delivery despite a skipped cycle")
		default:
		}
	})
}
