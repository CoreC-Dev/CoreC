package modbus

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/CoreC-Dev/CoreC/core"
	mb "github.com/simonvetter/modbus"
)

// ModbusNetDriver implements core.Driver for the host:port-based Modbus
// transports that do not need TLS: RTU-over-TCP, UDP, and RTU-over-UDP.
// The only difference between them is the URL scheme, supplied via
// urlScheme at construction time.
type ModbusNetDriver struct {
	modbusBase
	urlScheme string // "rtuovertcp", "udp", "rtuoverudp"
}

// newModbusNetDriver is the shared constructor for all non-TLS network
// Modbus variants.  driverType is the public type string (e.g.
// "modbus-rtuovertcp"); urlScheme is the simonvetter/modbus URL prefix
// (e.g. "rtuovertcp").
func newModbusNetDriver(config core.DriverConfig, driverType, urlScheme string) (core.Driver, error) {
	d := &ModbusNetDriver{urlScheme: urlScheme}
	d.SetInitFunc(d.Init)
	d.SetConnectFunc(d.connect)
	d.SetMeta(config.Name, driverType, config)
	return d, nil
}

// NewModbusRTUOverTCPDriver creates a driver for Modbus RTU frames
// encapsulated in a TCP connection (common with serial-to-Ethernet gateways).
func NewModbusRTUOverTCPDriver(config core.DriverConfig) (core.Driver, error) {
	return newModbusNetDriver(config, "modbus-rtuovertcp", "rtuovertcp")
}

// NewModbusUDPDriver creates a driver for Modbus TCP-over-UDP.
func NewModbusUDPDriver(config core.DriverConfig) (core.Driver, error) {
	return newModbusNetDriver(config, "modbus-udp", "udp")
}

// NewModbusRTUOverUDPDriver creates a driver for Modbus RTU frames
// encapsulated in a UDP connection.
func NewModbusRTUOverUDPDriver(config core.DriverConfig) (core.Driver, error) {
	return newModbusNetDriver(config, "modbus-rtuoverudp", "rtuoverudp")
}

func (d *ModbusNetDriver) Init(ctx context.Context, config core.DriverConfig) error {
	d.Lock()
	defer d.Unlock()

	if err := d.initCommon(d.Type(), config); err != nil {
		return err
	}

	slog.Info("modbus network driver initialized",
		"driver", d.Type(),
		"name", d.Name(),
		"host", d.host,
		"port", d.port,
		"slave-id", d.slaveID,
		"tags", len(d.index.tags),
	)

	return nil
}

func (d *ModbusNetDriver) connect() error {
	return d.openClient(d.networkClientConfig(d.urlScheme))
}

func (b *modbusBase) networkClientConfig(scheme string) *mb.ClientConfiguration {
	cfg := &mb.ClientConfiguration{
		URL:     fmt.Sprintf("%s://%s:%d", scheme, b.host, b.port),
		Timeout: b.timeout,
	}
	if scheme == "rtuovertcp" || scheme == "rtuoverudp" {
		// RTU uses the library's default serial timing in bit/s, including
		// the inter-frame guard. The gateway owns the physical serial port.
		cfg.Speed = 19200
	}
	return cfg
}
