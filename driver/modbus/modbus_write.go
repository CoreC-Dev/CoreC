package modbus

import (
	"context"
	"errors"
	"fmt"

	"github.com/CoreC-Dev/CoreC/common/util"
	"github.com/CoreC-Dev/CoreC/core"
	"github.com/CoreC-Dev/CoreC/driverbase"
	mb "github.com/simonvetter/modbus"
)

func (b *modbusBase) Write(ctx context.Context, commands []core.WriteCommand) ([]core.WriteResult, error) {
	// Same re-entrant-lock discipline as Read: single RLock, Locked
	// accessor — a self-locking GetState() here would wedge identically
	// when an error-path writer queues between the two acquisitions.
	b.RLock()
	client, index := b.client, b.index
	state, name := b.GetStateLocked(), b.Name()
	b.RUnlock()

	if state != core.StateConnected || client == nil {
		return nil, fmt.Errorf("driver %s is not connected", name)
	}

	results := make([]core.WriteResult, len(commands))
	for i := range commands {
		cmd := commands[i]
		tag := index.tags[cmd.Tag]
		if tag == nil {
			results[i] = core.WriteResult{
				Success: false,
				Error:   fmt.Sprintf("tag not found: %s", cmd.Tag),
			}
			continue
		}

		// Reject writes to read-only areas (discrete inputs and input registers)
		ai := tag.ai
		if ai.area == areaDiscreteInput || ai.area == areaInputRegister {
			results[i] = core.WriteResult{
				Success: false,
				Error:   fmt.Sprintf("tag %s is in a read-only area (discrete input/input register)", cmd.Tag),
			}
			continue
		}

		// Convert the engineering value back to the raw device
		// representation unless the command explicitly requests a raw
		// write (reads apply raw×scale+offset, so
		// an un-inverted write lands off by the scale factor).
		cmd.Value = driverbase.WriteValueForTag(cmd, core.TagConfig{Scale: tag.scale, Offset: tag.offset})

		var dispatched bool
		err := b.exchange(ctx, index, client, func() error {
			var writeErr error
			dispatched, writeErr = b.writeTag(client, ai, cmd)
			return writeErr
		})
		if err != nil {
			b.RecordError()
			b.recordException(err)
			results[i] = core.WriteResult{Error: err.Error(), OutcomeUnknown: dispatched && !modbusWriteRefused(err)}
			b.Logger().Error("modbus write failed", "tag", cmd.Tag, "error", err)
			// Connection-class write failures tear the connection down
			// for reconnection, mirroring the Read path. The
			// handleConnLostIfCurrent guard keeps a stale client from
			// tearing down a connection that has already been replaced.
			if dispatched && modbusConnectionError(err) {
				b.handleConnLostIfCurrent(client)
			}
		} else {
			results[i] = core.WriteResult{Success: true}
			b.Logger().Info("modbus write success", "tag", cmd.Tag, "value", cmd.Value)
		}
	}
	return results, nil
}

// An acknowledgement of deferred processing or a silent gateway target
// does not establish that the write was refused.
func modbusWriteRefused(err error) bool {
	var exception mb.Error
	if !errors.As(err, &exception) {
		return false
	}
	switch exception {
	case mb.ErrIllegalFunction, mb.ErrIllegalDataAddress, mb.ErrIllegalDataValue,
		mb.ErrServerDeviceFailure, mb.ErrServerDeviceBusy, mb.ErrMemoryParityError,
		mb.ErrGWPathUnavailable, mb.ErrUnexpectedParameters, mb.ErrConfigurationError:
		return true
	}
	return false
}

func (b *modbusBase) writeTag(client modbusClient, ai addrInfo, cmd core.WriteCommand) (dispatched bool, err error) {
	// Coils (0xxxx) and discrete inputs (1xxxx) are single-bit areas. Only
	// bool writes are meaningful there; any other type would be routed to a
	// holding-register write via WriteRegister/WriteRegisters, silently writing
	// to the wrong memory area. Reject the misconfiguration explicitly instead.
	// (Discrete inputs are also rejected as read-only in Write(); this guard
	// covers the coil case and any direct writeTag caller.)
	if (ai.area == areaCoil || ai.area == areaDiscreteInput) && cmd.Type != core.TypeBool {
		return false, fmt.Errorf("tag %s: type %s is not supported on %s area (only bool is supported on coil/discrete-input areas)", cmd.Tag, cmd.Type, areaName(ai.area))
	}

	switch cmd.Type {
	case core.TypeBool:
		val, ok := cmd.Value.(bool)
		if !ok {
			return false, fmt.Errorf("expected bool value for tag %s", cmd.Tag)
		}
		if ai.area == areaCoil {
			return true, client.WriteCoil(ai.addr, val)
		}
		var regVal uint16
		if val {
			regVal = 1
		}
		return true, client.WriteRegister(ai.addr, regVal)

	case core.TypeUint16, core.TypeInt16:
		val := util.ToUint16(cmd.Value)
		return true, client.WriteRegister(ai.addr, val)

	case core.TypeFloat32:
		val := util.ToFloat32(cmd.Value)
		return true, client.WriteFloat32(ai.addr, val)

	case core.TypeUint32, core.TypeInt32:
		val := util.ToUint32(cmd.Value)
		regs := []uint16{uint16(val >> 16), uint16(val & 0xFFFF)}
		return true, client.WriteRegisters(ai.addr, regs)

	default:
		return false, fmt.Errorf("unsupported write type: %s", cmd.Type)
	}
}
