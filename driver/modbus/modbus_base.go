// Package modbus implements the Modbus TCP and RTU protocol drivers for CoreC.
package modbus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/CoreC-Dev/CoreC/common/util"
	"github.com/CoreC-Dev/CoreC/core"
	"github.com/CoreC-Dev/CoreC/driverbase"
	mb "github.com/simonvetter/modbus"
)

// Modbus address conventions:
// 0xxxx → Coils            (FC 01/05/15)
// 1xxxx → Discrete Inputs  (FC 02)
// 3xxxx → Input Registers  (FC 04)
// 4xxxx → Holding Registers (FC 03/06/16)

// areaType distinguishes the four Modbus data areas.
type areaType int

const (
	areaCoil            areaType = iota // 0xxxx
	areaDiscreteInput                   // 1xxxx
	areaInputRegister                   // 3xxxx
	areaHoldingRegister                 // 4xxxx
)

// Modbus address range boundaries per the traditional 5-digit addressing
// convention: 0xxxx coils, 1xxxx discrete inputs, 3xxxx input registers,
// 4xxxx holding registers.
const (
	modbusCoilStart          = 1
	modbusCoilEnd            = 9999
	modbusDiscreteInputStart = 10001
	modbusDiscreteInputEnd   = 19999
	modbusInputRegisterStart = 30001
	modbusInputRegisterEnd   = 39999
	modbusHoldingRegStart    = 40001
	modbusHoldingRegEnd      = 49999
)

// modbusMaxBatchSize is the Modbus protocol limit of 125 registers per
// FC03/FC04 read request.
const modbusMaxBatchSize = 125

type addrInfo struct {
	area areaType
	addr uint16
}

// regType returns the simonvetter/modbus RegType for register areas.
func (a addrInfo) regType() mb.RegType {
	if a.area == areaInputRegister {
		return mb.INPUT_REGISTER
	}
	return mb.HOLDING_REGISTER
}

// areaName returns a human-readable name for a Modbus data area, used in
// configuration error messages.
func areaName(a areaType) string {
	switch a {
	case areaCoil:
		return "coil"
	case areaDiscreteInput:
		return "discrete-input"
	case areaInputRegister:
		return "input-register"
	case areaHoldingRegister:
		return "holding-register"
	default:
		return "unknown"
	}
}

// A client denotes one open transport with a fixed unit ID.
type modbusClient interface {
	ReadCoils(addr, qty uint16) ([]bool, error)
	ReadDiscreteInputs(addr, qty uint16) ([]bool, error)
	ReadRegisters(addr, qty uint16, kind mb.RegType) ([]uint16, error)
	WriteCoil(addr uint16, value bool) error
	WriteRegister(addr, value uint16) error
	WriteRegisters(addr uint16, values []uint16) error
	WriteFloat32(addr uint16, value float32) error
	Close() error
}

// modbusBase contains the state and logic shared by all Modbus drivers
// (TCP, RTU).  Transport-specific behaviour is injected via the BaseDriver
// hooks (connectFunc, initFunc); the driverType string selects log messages
// and Status/Type output.
type modbusBase struct {
	driverbase.BaseDriver

	// Injected metrics. Defaults to NoopMetrics so the driver works without
	// explicit injection; the engine wires real implementations via
	// SetMetrics during AddDriver.
	metrics core.Metrics

	modbusTarget
	client  modbusClient
	timeout time.Duration

	index *modbusReadIndex
}

// ValidateTagAddress uses the same register mapping as Init.
func (b *modbusBase) ValidateTagAddress(address string) error {
	if _, err := parseModbusAddress(address); err != nil {
		return fmt.Errorf("invalid Modbus address: expected a decimal integer from 0 to 65535")
	}
	return nil
}

// initCommon checks the target before loading transport-specific resources.
func (b *modbusBase) initCommon(driverType string, config core.DriverConfig) error {
	settings := config.Settings
	target, err := parseModbusTarget(driverType, settings)
	if err != nil {
		return err
	}
	if driverType == "modbus-rtu" {
		if target.serialDevice == "" {
			return fmt.Errorf("modbus-rtu: serial-device is required (e.g. /dev/ttyUSB0 or COM3)")
		}
	} else if target.host == "" {
		return fmt.Errorf("%s: host is required", driverType)
	}
	index, err := newModbusReadIndex(config.Tags)
	if err != nil {
		return err
	}
	b.modbusTarget = target
	// Set meta (name, type, config, logger default) and parse reconnect settings.
	b.SetMeta(config.Name, driverType, config)
	if b.metrics == nil {
		b.metrics = core.NoopMetrics{}
	}
	b.ParseReconnectSettings(settings)

	index.maxRetry = max(0, util.GetIntSetting(settings, "retry", 3))
	index.backoff = b.ReconnectBackoff()
	if driverType == "modbus-rtu" || driverType == "modbus-rtuovertcp" || driverType == "modbus-rtuoverudp" {
		index.rtuGate = make(chan struct{}, 1)
	}
	b.index = index
	b.timeout = util.GetDurationSetting(settings, "timeout", 3*time.Second)
	if b.timeout == 0 {
		b.timeout = 3 * time.Second
	}

	// Set lifecycle hooks for BaseDriver.
	b.SetCloseConnFunc(func() {
		if b.client != nil {
			_ = b.client.Close()
			b.client = nil
		}
	})
	b.SetTagCountFunc(func() int { return len(b.index.tags) })
	return nil
}

// SetLogger injects a structured logger into the driver. Called by the
// engine during AddDriver to wire the slog backend; tests can inject a
// capture logger to assert on log output.
func (b *modbusBase) SetLogger(l core.Logger) {
	if l == nil {
		l = core.NoopLogger{}
	}
	b.BaseDriver.SetLogger(l)
}

// SetMetrics injects a metrics backend into the driver. Called by the
// engine during AddDriver to wire the Prometheus backend; tests can
// inject a capture to assert on metric values.
func (b *modbusBase) SetMetrics(m core.Metrics) {
	if m == nil {
		m = core.NoopMetrics{}
	}
	b.Lock()
	b.metrics = m
	b.Unlock()
}

// recordException emits a protocol-level exception-code counter via
// the injected core.Metrics registry (without a real registry behind
// the port, driver emission goes nowhere). Only genuine Modbus
// exception responses count — transport errors (timeouts, refusals)
// are connection concerns already covered by reconnect/error counters.
// Safe on any driver state: nil registry or non-exception errors are
// no-ops.
func (b *modbusBase) recordException(err error) {
	var exception mb.Error
	if !errors.As(err, &exception) {
		return
	}
	code := ""
	switch exception {
	case mb.ErrIllegalFunction:
		code = "illegal-function"
	case mb.ErrIllegalDataAddress:
		code = "illegal-data-address"
	case mb.ErrIllegalDataValue:
		code = "illegal-data-value"
	case mb.ErrServerDeviceFailure:
		code = "server-device-failure"
	case mb.ErrAcknowledge:
		code = "acknowledge"
	case mb.ErrServerDeviceBusy:
		code = "server-device-busy"
	case mb.ErrMemoryParityError:
		code = "memory-parity-error"
	case mb.ErrGWPathUnavailable:
		code = "gateway-path-unavailable"
	case mb.ErrGWTargetFailedToRespond:
		code = "gateway-target-failed-to-respond"
	default:
		return
	}
	b.RLock()
	metrics, name := b.metrics, b.Name()
	b.RUnlock()
	if metrics == nil {
		return
	}
	metrics.IncCounter("modbus_exception_total", map[string]string{
		"driver": name,
		"code":   code,
	})
}

// openClient creates, configures and opens a Modbus client from the given
// library configuration, then stores it in the base.  The transport-specific
// connect() methods build the ClientConfiguration and delegate to this
// helper so that error handling and state transitions are shared.
func (b *modbusBase) openClient(cfg *mb.ClientConfiguration) error {
	client, err := mb.NewClient(cfg)
	if err != nil {
		return fmt.Errorf("failed to create modbus client: %w", err)
	}

	if err := client.SetUnitId(b.slaveID); err != nil {
		return fmt.Errorf("failed to set unit id: %w", err)
	}

	if err := client.Open(); err != nil {
		return fmt.Errorf("failed to connect to %s: %w", cfg.URL, err)
	}

	b.Lock()
	b.client = client
	b.SetStateLocked(core.StateConnected)
	b.SetLastErrorLocked("")
	b.Unlock()

	b.Logger().Info("modbus connected", "driver", b.Type(), "name", b.Name(), "url", cfg.URL)
	return nil
}

// handleConnLostIfCurrent tears the connection down for reconnection only
// when the connection that reported the error is still the driver's
// current connection. Parallel Read tasks hold the client pointer they
// captured at entry; when a reconnect completes while such a task is still
// draining its retries, the task's error belongs to a client that has
// already been replaced and must not tear down the fresh one.
func (b *modbusBase) handleConnLostIfCurrent(captured modbusClient) {
	b.RLock()
	current := b.client
	b.RUnlock()
	if captured == nil || current != captured {
		return
	}
	b.HandleConnectionLost()
}

func (b *modbusBase) Subscribe(ctx context.Context, tags []string) (<-chan core.DataPoint, error) {
	return nil, core.ErrSubscribeNotSupported
}

func (b *modbusBase) Capabilities() core.DriverCapabilities {
	return core.DriverCapabilities{
		CanRead:      true,
		CanWrite:     true,
		CanSubscribe: false,
		BatchRead:    true,
		MaxBatchSize: modbusMaxBatchSize, // Modbus FC03 max 125 registers per request (protocol limit)
	}
}
