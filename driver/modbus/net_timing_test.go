package modbus

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
	mb "github.com/simonvetter/modbus"
)

func TestModbusNetworkTiming(t *testing.T) {
	for _, scheme := range []string{"rtuovertcp", "rtuoverudp", "tcp", "udp"} {
		t.Run(scheme, func(t *testing.T) {
			cfg := core.DriverConfig{
				Name: "gateway", Type: "modbus-" + scheme,
				Settings: map[string]any{"host": "fixture", "slave-id": 17, "retry": 0, "reconnect-interval": "1h"},
				Tags:     []core.TagConfig{{Name: "v", Address: "40001", Type: "uint16"}},
			}
			driver, err := core.CreateDriver(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := driver.Init(t.Context(), cfg); err != nil {
				t.Fatal(err)
			}
			var b *modbusBase
			switch d := driver.(type) {
			case *ModbusNetDriver:
				if d.urlScheme != scheme {
					t.Fatalf("network scheme=%s, want %s", d.urlScheme, scheme)
				}
				b = &d.modbusBase
			case *ModbusTCPDriver:
				b = &d.modbusBase
			default:
				t.Fatalf("unexpected driver %T", driver)
			}
			conf := b.networkClientConfig(scheme)
			if _, err := mb.NewClient(conf); err != nil {
				t.Fatal(err)
			}
			if conf.Timeout != 3*time.Second || conf.URL != scheme+"://fixture:502" {
				t.Fatalf("timeout=%v URL=%s", conf.Timeout, conf.URL)
			}
			cfg.Settings["timeout"] = "250ms"
			if err := driver.Init(t.Context(), cfg); err != nil {
				t.Fatal(err)
			}
			if b.networkClientConfig(scheme).Timeout != 250*time.Millisecond {
				t.Fatal("explicit I/O timeout was not preserved")
			}
			if scheme == "tcp" || scheme == "udp" {
				if conf.Speed != 0 || b.index.rtuGate != nil {
					t.Fatal("MBAP must not use serial timing")
				}
				checkRetainedWriteTimeout(t, b)
				return
			}
			if conf.Speed != 19200 || b.index.rtuGate == nil {
				t.Fatalf("unexpected RTU timing: speed=%d gate=%v", conf.Speed, b.index.rtuGate)
			}
			// simonvetter waits for the transmit time and t3.5 before receiving.
			guarded := 8*(11*time.Second/time.Duration(conf.Speed)) + 1750*time.Microsecond
			if guarded >= b.timeout {
				t.Fatalf("8-byte request consumes the deadline before receive: %v", guarded)
			}
			checkLostWriteAck(t, b)
		})
	}
}

func checkLostWriteAck(t *testing.T, b *modbusBase) {
	t.Helper()
	h := &planHandler{writeErr: fmt.Errorf("write: %w", mb.ErrRequestTimedOut)}
	startPlanClient(t, b, h)
	cmd := core.WriteCommand{Tag: "v", Type: core.TypeUint16, Value: uint16(7)}
	results, err := b.Write(t.Context(), []core.WriteCommand{cmd, cmd})
	if err != nil || len(results) != 2 || results[0].Success || !results[0].OutcomeUnknown || results[1].Success || results[1].OutcomeUnknown {
		t.Fatalf("lost ack: %+v err=%v", results, err)
	}
	if len(h.writes) != 1 || h.writes[0] != 7 || b.Status().State != core.StateError {
		t.Fatalf("retired transport: writes=%v status=%+v", h.writes, b.Status())
	}
}

func checkRetainedWriteTimeout(t *testing.T, b *modbusBase) {
	t.Helper()
	h := &planHandler{writeErr: fmt.Errorf("write: %w", mb.ErrRequestTimedOut)}
	startPlanClient(t, b, h)
	cmd := core.WriteCommand{Tag: "v", Type: core.TypeUint16, Value: uint16(7)}
	results, err := b.Write(t.Context(), []core.WriteCommand{cmd})
	if err != nil || len(results) != 1 || results[0].Success || !results[0].OutcomeUnknown {
		t.Fatalf("lost MBAP ack: %+v err=%v", results, err)
	}
	if len(h.writes) != 1 || b.Status().State != core.StateConnected {
		t.Fatalf("MBAP timeout retired a usable transport: writes=%v status=%+v", h.writes, b.Status())
	}
}

func TestModbusRTUSerialTimeoutRetiresConnection(t *testing.T) {
	cfg := core.DriverConfig{
		Name: "serial-gateway", Type: "modbus-rtu",
		Settings: map[string]any{"serial-device": "fixture", "retry": 0, "reconnect-interval": "1h"},
		Tags:     []core.TagConfig{{Name: "v", Address: "40001", Type: "uint16"}},
	}
	driver, err := core.CreateDriver(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := driver.Init(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	b := &driver.(*ModbusRTUDriver).modbusBase
	if b.index.rtuGate == nil {
		t.Fatal("serial RTU must serialize and retire timed-out exchanges")
	}
	checkLostWriteAck(t, b)
}

func TestModbusRTUQueuedCancellation(t *testing.T) {
	index := &modbusReadIndex{rtuGate: make(chan struct{}, 1)}
	index.rtuGate <- struct{}{}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	b := &modbusBase{index: index}
	err := b.exchange(ctx, index, nil, func() error { t.Fatal("unexpected request"); return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
}
