package modbus

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/CoreC-Dev/CoreC/core"
	mb "github.com/simonvetter/modbus"
)

// ModbusTCPDriver implements core.Driver for Modbus TCP protocol.
type ModbusTCPDriver struct {
	modbusBase
}

// NewModbusTCPDriver creates a new Modbus TCP driver from configuration.
func NewModbusTCPDriver(config core.DriverConfig) (core.Driver, error) {
	d := &ModbusTCPDriver{
		tags:  make(map[string]core.TagConfig),
		addrs: make(map[string]addrInfo),
	}
	d.SetInitFunc(d.Init)
	d.SetConnectFunc(d.connect)
	return d, nil
}

func (d *ModbusTCPDriver) Init(ctx context.Context, config core.DriverConfig) error {
	d.Lock()
	defer d.Unlock()

	if err := d.initCommon("modbus-tcp", config); err != nil {
		return err
	}

	slog.Info("modbus-tcp driver initialized",
		"name", d.Name(),
		"host", d.host,
		"port", d.port,
		"slave-id", d.slaveID,
		"tags", len(d.tags),
	)

	return nil
}

func (d *ModbusTCPDriver) connect() error {
	return d.openClient(&mb.ClientConfiguration{
		URL:     fmt.Sprintf("tcp://%s:%d", d.host, d.port),
		Speed:   1,
		Timeout: d.timeout,
	})
}
