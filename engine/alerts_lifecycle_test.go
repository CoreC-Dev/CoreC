package engine

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

func TestAlertStreamLifecycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := New().(*CoreCEngine)
		stream, unsub := e.SubscribeAlerts()
		defer unsub()
		cfg := &core.Config{Rules: []core.RuleConfig{{Name: "hot", Match: "value > 90", Action: "alert"}}}
		cfg.Global.Engine.Workers = 1
		cfg.Global.Engine.AlertActiveWindow = "1s"
		if err := e.Start(t.Context(), cfg); err != nil {
			t.Fatal(err)
		}
		defer e.Stop()

		point := alertPoint("plc", "temp", 95.0)
		e.processing.dataBus.Push(point)
		fired := drainEvents(t, stream, 1, time.Second)[0]
		if fired.Type != core.AlertFired || fired.Alert.Key != "hot|plc|temp" {
			t.Fatalf("first worker event = %+v", fired)
		}
		if err := e.AckAlert(fired.Alert.Key); err != nil {
			t.Fatal(err)
		}
		events := drainEvents(t, stream, 2, 2*time.Second)
		if events[0].Type != core.AlertAcked || events[1].Type != core.AlertCleared {
			t.Fatalf("expected ack and expiry, got %+v", events)
		}

		if err := e.Reload(cfg); err != nil {
			t.Fatal(err)
		}
		assertAlertStreamClosed(t, stream)
		unsub()
		if len(e.AlertHistory()) != 0 || len(e.AlertFireCounts()) != 0 {
			t.Fatal("alerts carried across reload")
		}
		fresh, cancel := e.SubscribeAlerts()
		defer cancel()
		e.processing.dataBus.Push(point)
		if ev := drainEvents(t, fresh, 1, time.Second)[0]; ev.Type != core.AlertFired {
			t.Fatalf("first event after reload = %+v", ev)
		}
		if err := e.Stop(); err != nil {
			t.Fatal(err)
		}
		assertAlertStreamClosed(t, fresh)
		late, cancelLate := e.SubscribeAlerts()
		defer cancelLate()
		assertAlertStreamClosed(t, late)
	})
}

func assertAlertStreamClosed(t *testing.T, ch <-chan core.AlertEvent) {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if ok {
			t.Fatalf("unexpected event: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("alert stream still open")
	}
}

func TestAlertStreamRollback(t *testing.T) {
	e := New().(*CoreCEngine)
	defer e.Stop()
	stream, unsub := e.SubscribeAlerts()
	defer unsub()
	cfg := &core.Config{}
	cfg.Global.Engine.OnBadQuality = "invalid"
	if err := e.Start(t.Context(), cfg); err == nil {
		t.Fatal("expected startup to fail")
	}
	assertAlertStreamClosed(t, stream)
	cfg.Global.Engine.OnBadQuality = "alert"
	cfg.Global.Engine.Workers = 1
	if err := e.Start(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	fresh, cancel := e.SubscribeAlerts()
	defer cancel()
	e.processing.dataBus.Push(core.DataPoint{Quality: core.QualityBad})
	if ev := drainEvents(t, fresh, 1, time.Second)[0]; ev.Type != core.AlertFired {
		t.Fatalf("first event after retry = %+v", ev)
	}
}

func TestAlertReadersDuringRestart(t *testing.T) {
	e := New().(*CoreCEngine)
	cfg := &core.Config{}
	cfg.Global.Engine.Workers = 1
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			_, unsub := e.SubscribeAlerts()
			e.ActiveAlerts()
			e.ActiveAlertCount()
			e.AlertFireCounts()
			e.AlertHistory()
			_ = e.AckAlert("hot|plc|temp")
			unsub()
		}
	}()
	defer func() {
		close(stop)
		<-done
	}()
	for range 5 {
		if err := e.Start(t.Context(), cfg); err != nil {
			t.Fatal(err)
		}
		e.processing.fireAlert(alertPoint("plc", "temp", 95.0), testAlertRule{"hot"})
		if err := e.Stop(); err != nil {
			t.Fatal(err)
		}
	}
}
