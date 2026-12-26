package modbus

import (
	"math"
	"strings"
	"testing"

	"github.com/CoreC-Dev/CoreC/core"
)

// Connectivity probes build a driver from JSON and call Init directly,
// without tags or a preceding settings validation.
func TestModbusTargetRejectsInvalidSettings(t *testing.T) {
	for _, kind := range []string{"modbus-tcp", "modbus-rtu", "modbus-rtuovertcp", "modbus-udp", "modbus-rtuoverudp", "modbus-tls"} {
		t.Run(kind, func(t *testing.T) {
			check := func(key string, value any) {
				t.Helper()
				settings := map[string]any{"host": "127.0.0.1"}
				if kind == "modbus-rtu" {
					settings = map[string]any{"serial-device": "COM3"}
				}
				settings[key] = value
				cfg := core.DriverConfig{Name: "probe", Type: kind, Settings: settings}
				d, err := core.CreateDriver(cfg)
				if err != nil {
					t.Fatal(err)
				}
				if err := d.(core.SettingsValidator).ValidateSettings(settings); err == nil || !strings.Contains(err.Error(), key) {
					t.Errorf("ValidateSettings %s=%#v: %v", key, value, err)
				}
				if err := d.Init(t.Context(), cfg); err == nil || !strings.Contains(err.Error(), key) {
					t.Errorf("Init %s=%#v: %v", key, value, err)
				}
			}
			for _, v := range []any{nil, false, "", "7", "bad", "${SLAVE_ID}", []int{1}, uint8(2), -1, 0, 248, 256, 257, uint64(math.MaxUint64), int64(1<<32 + 1), 257.0, 1.5, math.NaN(), math.Inf(1)} {
				check("slave-id", v)
			}
			check("address", "40001")
			check("slve-id", 2)
			if kind == "modbus-rtu" {
				check("port", 502)
				check("serial-device", "${DEVICE}")
				return
			}
			for _, v := range []any{nil, 0, -1, 65536, uint64(math.MaxUint64), 502.1, "502", "${PORT}"} {
				check("port", v)
			}
			for _, v := range []any{nil, 1, " ", "${HOST}"} {
				check("host", v)
			}
		})
	}
}

func TestModbusTargetPreservesValues(t *testing.T) {
	for _, tc := range []struct {
		settings map[string]any
		slave    uint8
		port     int
	}{
		{map[string]any{}, 1, 502},
		{map[string]any{"slave-id": 1, "port": 1}, 1, 1},
		{map[string]any{"slave-id": int64(17), "port": uint64(65535)}, 17, 65535},
		{map[string]any{"slave-id": uint64(247), "port": int64(802)}, 247, 802},
		{map[string]any{"slave-id": 7.0, "port": 1502.0}, 7, 1502},
	} {
		tc.settings["host"] = "127.0.0.1"
		cfg := core.DriverConfig{Name: "plc", Type: "modbus-tcp", Settings: tc.settings}
		drv, err := core.CreateDriver(cfg)
		if err != nil {
			t.Fatal(err)
		}
		d := drv.(*ModbusTCPDriver)
		if err := d.ValidateSettings(tc.settings); err != nil {
			t.Fatal(err)
		}
		if err := d.Init(t.Context(), cfg); err != nil {
			t.Fatal(err)
		}
		if d.slaveID != tc.slave || d.port != tc.port {
			t.Errorf("%v: got slave-id %d, port %d", tc.settings, d.slaveID, d.port)
		}
	}
}
