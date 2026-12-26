package modbus

import (
	"fmt"
	"math"
	"strings"

	"github.com/CoreC-Dev/CoreC/common/util"
	"github.com/CoreC-Dev/CoreC/core"
)

// modbusTarget is parsed identically for preflight and Init. Only omitted
// numeric fields take defaults; an explicit value must identify one target.
type modbusTarget struct {
	slaveID      uint8
	host         string
	port         int
	serialDevice string
}

func modbusSettingsKeys(kind string) map[string]bool {
	keys := map[string]bool{
		"slave-id":               true,
		"retry":                  true,
		"timeout":                true,
		"reconnect-interval":     true,
		"reconnect-max-interval": true,
		"max-reconnect-failures": true,
	}
	if kind == "modbus-rtu" {
		keys["serial-device"] = true
		keys["baud-rate"] = true
		keys["data-bits"] = true
		keys["parity"] = true
		keys["stop-bits"] = true
		return keys
	}
	keys["host"] = true
	keys["port"] = true
	if kind == "modbus-tls" {
		keys["cert-file"] = true
		keys["key-file"] = true
		keys["ca-file"] = true
	}
	return keys
}

// YAML produces integer types and JSON probes use float64. Every integer
// in either target range is exactly representable; narrow only after checking.
func targetInteger(value any, maxValue int) (int, bool) {
	var n float64
	switch v := value.(type) {
	case int:
		n = float64(v)
	case int64:
		n = float64(v)
	case uint64:
		n = float64(v)
	case float64:
		n = v
	default:
		return 0, false
	}
	if n < 1 || n > float64(maxValue) || math.Trunc(n) != n {
		return 0, false
	}
	return int(n), true
}

func parseModbusTarget(kind string, settings map[string]any) (modbusTarget, error) {
	if err := util.RejectUnknownSettings(settings, modbusSettingsKeys(kind), kind); err != nil {
		return modbusTarget{}, err
	}
	target := modbusTarget{slaveID: 1}
	if raw, present := settings["slave-id"]; present {
		id, ok := targetInteger(raw, 247)
		if !ok {
			return modbusTarget{}, fmt.Errorf("%s: slave-id must be an integer from 1 to 247", kind)
		}
		target.slaveID = uint8(id)
	}
	if kind == "modbus-rtu" {
		if raw, present := settings["serial-device"]; present {
			target.serialDevice, _ = raw.(string)
			if strings.TrimSpace(target.serialDevice) == "" || strings.Contains(target.serialDevice, "${") {
				return modbusTarget{}, fmt.Errorf("%s: serial-device must be a non-empty, resolved device path", kind)
			}
		}
		return target, nil
	}
	if raw, present := settings["host"]; present {
		target.host, _ = raw.(string)
		if strings.TrimSpace(target.host) == "" || strings.Contains(target.host, "${") {
			return modbusTarget{}, fmt.Errorf("%s: host must be a non-empty, resolved hostname or IP address", kind)
		}
	}
	target.port = 502
	if raw, present := settings["port"]; present {
		port, ok := targetInteger(raw, 65535)
		if !ok {
			return modbusTarget{}, fmt.Errorf("%s: port must be an integer from 1 to 65535", kind)
		}
		target.port = port
	}
	return target, nil
}

func (d *ModbusTCPDriver) ValidateSettings(settings map[string]any) error {
	_, err := parseModbusTarget("modbus-tcp", settings)
	return err
}

func (d *ModbusRTUDriver) ValidateSettings(settings map[string]any) error {
	_, err := parseModbusTarget("modbus-rtu", settings)
	return err
}

func (d *ModbusTLSDriver) ValidateSettings(settings map[string]any) error {
	_, err := parseModbusTarget("modbus-tls", settings)
	return err
}

func (d *ModbusNetDriver) ValidateSettings(settings map[string]any) error {
	_, err := parseModbusTarget(d.Type(), settings)
	return err
}

var _ core.SettingsValidator = (*ModbusNetDriver)(nil)
var _ core.SettingsValidator = (*ModbusTCPDriver)(nil)
var _ core.SettingsValidator = (*ModbusRTUDriver)(nil)
var _ core.SettingsValidator = (*ModbusTLSDriver)(nil)
