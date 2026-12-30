package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

// The source identity survives tag renames and sequence resets on reconnect.
func obligationPoint(cycle, generation int, driver, device, tag string, seq int, value float64) core.DataPoint {
	id := fmt.Sprintf("%d/%d/%s/%s/%s/%d", cycle, generation, driver, device, tag, seq)
	return core.DataPoint{
		Driver: driver, Device: device, Tag: tag, Value: value, Type: core.TypeFloat64,
		Timestamp: time.Unix(int64(cycle), 0).UTC(), Metadata: map[string]string{"origin": id, "rule": "upstream"},
	}
}

// Each target owes exactly one copy per (source identity, rule), in any order.
func checkObligationPoints(t *testing.T, target string, got []core.DataPoint, want ...core.DataPoint) {
	t.Helper()
	type key struct{ origin, rule string }
	pending := make(map[key]core.DataPoint, len(want))
	for i := range want {
		p := want[i]
		k := key{p.Metadata["origin"], p.Metadata["rule"]}
		if _, exists := pending[k]; exists {
			t.Fatalf("%s: duplicate expectation %+v", target, k)
		}
		pending[k] = p
	}
	for i := range got {
		p := got[i]
		k := key{p.Metadata["origin"], p.Metadata["rule"]}
		if expected, ok := pending[k]; !ok {
			t.Errorf("%s: unexpected or duplicate point %+v", target, p)
		} else if !reflect.DeepEqual(p, expected) {
			t.Errorf("%s: got %+v, want %+v", target, p, expected)
		}
		delete(pending, k)
	}
	for k := range pending {
		t.Errorf("%s: missing %+v", target, k)
	}
}

type obligationArchive struct {
	flakyTransport
	unconfirmed core.DataPoint
	attempts    [][]core.DataPoint
}

func (a *obligationArchive) PublishBatch(_ context.Context, batch []core.DataPoint) error {
	a.attempts = append(a.attempts, slices.Clone(batch))
	if len(a.attempts) == 1 {
		for i := range batch {
			if reflect.DeepEqual(batch[i], a.unconfirmed) {
				return &core.BatchPublishError{Failed: []int{i}, Err: errors.New("missing ACK")}
			}
		}
	}
	return nil
}

func newObligationEngine(t *testing.T, archive *obligationArchive, live *flakyTransport) (*CoreCEngine, *transportBatcher) {
	t.Helper()
	e := New().(*CoreCEngine)
	e.runtime.ctx = t.Context()
	e.processing.dataBus = NewDataBus(16)
	if err := e.SetRules([]core.RuleConfig{
		{Name: "ignore", Priority: 1, Match: `device == 'muted'`, Action: "drop"},
		{Name: "scale", Priority: 2, Match: `tag == 'raw'`, Action: "transform", Target: "archive", Continue: true,
			Transform: &core.TransformConfig{Expression: "value * 2", TagRename: "scaled"}},
		{Name: "alarm", Priority: 3, Match: `tag == 'raw' && value >= 50`, Action: "alert", Target: "archive", Continue: true},
		{Name: "fanout", Priority: 4, Match: `tag == 'raw'`, Action: "mirror", Targets: []string{"archive", "live"}},
	}); err != nil {
		t.Fatal(err)
	}

	m := e.transportMgr
	cfg := core.TransportConfig{Name: "archive", BatchSize: 16}
	m.transports["archive"], m.transports["live"] = archive, live
	m.routes["archive"], m.routes["live"] = m.newRoute(cfg), m.newRoute(core.TransportConfig{Name: "live"})
	buffer, err := NewOfflineBuffer(t.TempDir(), 4)
	if err != nil {
		t.Fatal(err)
	}
	// Drive the partial batch and replay synchronously, without flush timers.
	b := newTransportBatcher(archive, cfg, buffer, nil, nil, e.stats.onBatchPublish, 0)
	b.ctx, b.retry.route = t.Context(), m.routes["archive"]
	m.batchers["archive"] = b
	return e, b
}

func processObligationInputs(t *testing.T, e *CoreCEngine, inputs ...core.DataPoint) []core.DataPoint {
	t.Helper()
	sub, unsubscribe := e.Subscribe("")
	defer unsubscribe()
	var alarms []core.DataPoint
	var original core.DataPoint
	e.OnAlert(func(p core.DataPoint, r core.Rule) {
		if r.Name() != "alarm" {
			t.Errorf("unexpected alert rule %q", r.Name())
		}
		cached, ok := e.processing.cache.Get(original.Driver, original.Tag)
		if !ok || !reflect.DeepEqual(cached, original) || len(sub) != 1 {
			t.Errorf("alert before original cached and broadcast: original=%+v cached=%+v broadcasts=%d", original, cached, len(sub))
		}
		alarms = append(alarms, p)
	})
	source := newChainedTransport("source")
	e.transportMgr.startDataListener(source, t.Context())
	for i := range inputs {
		p := inputs[i]
		p.Metadata = maps.Clone(p.Metadata)
		source.dataCh <- p
	}
	close(source.dataCh)
	e.runtime.wg.Wait()
	bus := e.processing.dataBus.Channel()
	if len(bus) != len(inputs) {
		t.Fatalf("queued %d points, want %d", len(bus), len(inputs))
	}
	var broadcast []core.DataPoint
	for i := range inputs {
		original = inputs[i]
		e.processing.processPoint(<-bus)
		if len(sub) != 1 {
			t.Fatalf("%s: broadcasts = %d, want 1", original.Metadata["origin"], len(sub))
		}
		broadcast = append(broadcast, <-sub)
	}
	checkObligationPoints(t, "broadcast", broadcast, inputs...)
	return alarms
}

func TestDeliveryObligations(t *testing.T) {
	hot := obligationPoint(1, 1, "plc", "a", "raw", 1, 50)
	warm := obligationPoint(1, 1, "plc", "b", "raw", 1, 40)
	ignored := obligationPoint(1, 1, "plc", "muted", "raw", 1, 90)
	cacheOnly := obligationPoint(1, 1, "plc", "a", "status", 2, 1)
	reconnected := obligationPoint(2, 2, "plc", "a", "raw", 1, 50)
	out := func(p core.DataPoint, rule string, value float64) core.DataPoint {
		p.Tag, p.Value = "scaled", value
		p.Metadata = maps.Clone(p.Metadata)
		p.Metadata["rule"] = rule
		return p
	}
	missingACK := out(hot, "alarm", 100)
	archive := &obligationArchive{name: "archive", unconfirmed: missingACK}
	live := &flakyTransport{name: "live"}
	e, b := newObligationEngine(t, archive, live)
	alarms := processObligationInputs(t, e, hot, warm, ignored, cacheOnly, reconnected)
	checkObligationPoints(t, "cache", e.LatestPoints(""), warm, ignored, cacheOnly, reconnected)
	checkObligationPoints(t, "alert callback", alarms, out(hot, "upstream", 100), out(reconnected, "upstream", 100))
	wantHits := map[string]uint64{"ignore": 1, "scale": 3, "alarm": 2, "fanout": 3}
	hits := make(map[string]uint64)
	for _, r := range e.GetRuleStats() {
		if r.EvalErrors != 0 {
			t.Errorf("%s: %d evaluation errors", r.Name, r.EvalErrors)
		}
		hits[r.Name] = r.HitCount
	}
	if !maps.Equal(hits, wantHits) {
		t.Errorf("rule hits = %v, want %v", hits, wantHits)
	}

	type progress struct {
		published, primary, buffered, replayed uint64
		pending                                int
	}
	check := func(stage string, want progress) {
		t.Helper()
		s := e.Stats()
		a, l := s.TransportStats["archive"].Delivery, s.TransportStats["live"].Delivery
		if s.TotalRead != 5 || l.Primary != 3 || a.Enqueued != 8 || a.Dropped != 0 || l.Dropped != 0 {
			t.Fatalf("%s: read=%d live=%+v archive=%+v", stage, s.TotalRead, l, a)
		}
		got := progress{s.TotalPublish, a.Primary, a.Buffered, a.Replayed, b.OfflineBufferPending()}
		if got != want {
			t.Fatalf("%s: got %+v, want %+v", stage, got, want)
		}
	}
	check("before flush", progress{published: 3})
	b.flush()
	if len(archive.attempts) != 1 {
		t.Fatalf("archive attempts before replay = %d, want 1", len(archive.attempts))
	}
	checkObligationPoints(t, "archive", archive.attempts[0],
		out(hot, "scale", 100), missingACK, out(hot, "fanout", 100),
		out(warm, "scale", 80), out(warm, "fanout", 80),
		out(reconnected, "scale", 100), out(reconnected, "alarm", 100), out(reconnected, "fanout", 100))
	check("partial ACK", progress{published: 10, primary: 7, buffered: 1, pending: 1})
	b.drainOnce()
	check("after replay", progress{published: 11, primary: 7, buffered: 1, replayed: 1})
	b.drainOnce()
	if len(archive.attempts) != 2 {
		t.Fatalf("archive attempts after replay = %d, want 2", len(archive.attempts))
	}
	checkObligationPoints(t, "replay", archive.attempts[1], missingACK)
	checkObligationPoints(t, "live", live.getPublished(),
		out(hot, "fanout", 100), out(warm, "fanout", 80), out(reconnected, "fanout", 100))
	check("empty drain", progress{published: 11, primary: 7, buffered: 1, replayed: 1})
}

func TestDeliveryObligationsSourceFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := New().(*CoreCEngine)
		e.processing.dataBus = NewDataBus(4)
		cycle := 0
		read := func(context.Context, string, []string) ([]core.TagValue, error) {
			cycle++
			values := []core.TagValue{{Tag: "raw", Type: core.TypeFloat64, Value: float64(cycle)}}
			if cycle == 1 {
				return values, errors.New("incomplete read")
			}
			return values, nil
		}
		s := NewScheduler(read, e.lifecycle.onDriverData, 0)
		defer s.Stop()
		if err := s.AddTask(core.ScheduleTask{ID: "poll", Driver: "plc", Tags: []string{"raw"}, Interval: time.Second}); err != nil {
			t.Fatal(err)
		}
		bus := e.processing.dataBus.Channel()
		time.Sleep(time.Second)
		synctest.Wait()
		if s.Health()[0].ConsecutiveErrors != 1 || e.Stats().TotalRead != 0 || len(bus) != 0 {
			t.Fatalf("failed cycle: health=%+v read=%d queued=%d", s.Health(), e.Stats().TotalRead, len(bus))
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if s.Health()[0].ConsecutiveErrors != 0 || e.Stats().TotalRead != 1 || len(bus) != 1 {
			t.Fatalf("recovery: health=%+v read=%d queued=%d", s.Health(), e.Stats().TotalRead, len(bus))
		}
		if p := <-bus; p.Driver != "plc" || p.Tag != "raw" || p.Value != 2.0 {
			t.Fatalf("unexpected recovery point %+v", p)
		}
	})
}
