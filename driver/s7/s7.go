// Package s7 implements the Siemens S7 protocol driver for CoreC.
// Supports S7-300/400/1200/1500 (S7-200 requires an Ethernet CP).
package s7

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/CoreC-Dev/CoreC/common/util"
	"github.com/CoreC-Dev/CoreC/core"
	"github.com/CoreC-Dev/CoreC/driverbase"
	"github.com/robinson/gos7"
)

type s7Area int

const (
	areaDB s7Area = iota // Data Block (DB)
	areaM                // Merker / Flags (M / MK)
	areaI                // Process Inputs (I / E / PE)
	areaQ                // Process Outputs (Q / A / PA)
)

// s7MaxBatchSize caps input chunks within Read. The logical segment
// length and negotiated payload are separate byte limits.
const s7MaxBatchSize = 220

// TypeName is the protocol type identifier for the S7 driver.
const TypeName = "s7"

// s7Address holds the parsed S7 address
type s7Address struct {
	area     s7Area
	dbNumber int  // DB number (for areaDB)
	start    int  // Byte offset
	bit      uint // Bit offset (0..7 for booleans)
	size     int  // Number of bytes to read
	isBit    bool
}

// S7Driver implements core.Driver for Siemens S7 PLC communication.
type S7Driver struct {
	driverbase.BaseDriver

	// writeMu serializes bit-write read-modify-write sequences. Writing a
	// single bit requires reading the containing byte, modifying one bit, and
	// writing the byte back; without serialization, concurrent bit writes to
	// the same byte can lose updates. It is separate from mu (which protects
	// config/state) so non-bit writes and reads are not blocked by it.
	writeMu sync.Mutex

	host        string
	port        int
	rack        int
	slot        int
	timeout     time.Duration
	idleTimeout time.Duration

	handler *gos7.TCPClientHandler
	client  gos7.Client
	helper  gos7.Helper

	*s7ReadIndex
}

// NewS7Driver creates a new S7 driver from configuration.
func NewS7Driver(config core.DriverConfig) (core.Driver, error) {
	d := &S7Driver{s7ReadIndex: &s7ReadIndex{tags: make(map[string]s7ReadTag)}}
	d.SetMeta(config.Name, TypeName, config)
	d.SetConnectFunc(d.connect)
	d.SetInitFunc(d.Init)
	d.SetCloseConnFunc(func() {
		if d.handler != nil {
			_ = d.handler.Close()
			d.handler = nil
			d.client = nil
		}
	})
	d.SetTagCountFunc(func() int { return len(d.tags) })
	return d, nil
}

func (d *S7Driver) Init(ctx context.Context, config core.DriverConfig) error {
	d.Lock()
	defer d.Unlock()

	d.SetMeta(config.Name, TypeName, config)
	settings := config.Settings

	if host, ok := settings["host"].(string); ok {
		d.host = host
	} else {
		return fmt.Errorf("s7: host is required")
	}

	d.port = util.GetIntSetting(settings, "port", 102) // S7 default ISO-on-TCP port
	d.rack = util.GetIntSetting(settings, "rack", 0)
	d.slot = util.GetIntSetting(settings, "slot", 2) // Common slot: 2 for S7-300, 1 for S7-1200/1500

	d.timeout = util.GetDurationSetting(settings, "timeout", core.DefaultDriverTimeout)
	if d.timeout == 0 {
		d.timeout = core.DefaultDriverTimeout
	}
	d.idleTimeout = util.GetDurationSetting(settings, "idle-timeout", core.DefaultIdleTimeout)
	d.ParseReconnectSettings(settings)

	index := &s7ReadIndex{tags: make(map[string]s7ReadTag, len(config.Tags))}
	for i := range config.Tags {
		tag := &config.Tags[i]
		dt, ok := core.ParseDataType(tag.Type)
		if !ok {
			return fmt.Errorf("tag %s: invalid data type %q", tag.Name, tag.Type)
		}
		addr, err := parseS7Address(tag.Address, dt)
		if err != nil {
			return fmt.Errorf("tag %s: invalid s7 address %q: %w", tag.Name, tag.Address, err)
		}
		index.tags[tag.Name] = s7ReadTag{name: tag.Name, addr: addr, dt: dt, scale: tag.Scale, offset: tag.Offset}
	}
	d.s7ReadIndex = index

	slog.Info("s7 driver initialized",
		"name", d.Name(),
		"host", d.host,
		"rack", d.rack,
		"slot", d.slot,
		"tags", len(d.tags),
	)

	return nil
}

// handleConnLostIfCurrent tears the connection down for reconnection only
// when the connection that reported the error is still the driver's
// current connection. Parallel Read tasks hold the client pointer they
// captured at entry; when a reconnect completes while such a task is still
// draining its retries, the task's error belongs to a client that has
// already been replaced and must not tear down the fresh one.
func (d *S7Driver) handleConnLostIfCurrent(captured gos7.Client) {
	d.RLock()
	current := d.client
	d.RUnlock()
	if current != captured {
		slog.Debug("ignoring connection error from a stale client", "name", d.Name())
		return
	}
	d.HandleConnectionLost()
}

func (d *S7Driver) connect() error {
	addr := fmt.Sprintf("%s:%d", d.host, d.port)
	handler := gos7.NewTCPClientHandler(addr, d.rack, d.slot)
	handler.Timeout = d.timeout
	handler.IdleTimeout = d.idleTimeout

	if err := handler.Connect(); err != nil {
		return fmt.Errorf("failed to connect to s7 plc at %s: %w", addr, err)
	}

	// gos7 accepts at most the PDU it requested, and its area writes
	// need room for a 35-byte header and at least one byte of data.
	if handler.PDULength <= 35 || handler.PDULength > 480 {
		_ = handler.Close()
		return fmt.Errorf("s7: invalid negotiated PDU length for area I/O: %d", handler.PDULength)
	}
	client := gos7.NewClient(handler)

	d.Lock()
	d.handler = handler
	d.client = client
	d.SetStateLocked(core.StateConnected)
	d.SetLastErrorLocked("")
	d.Unlock()

	slog.Info("s7 connected", "name", d.Name(), "address", addr)
	return nil
}

func (d *S7Driver) Read(ctx context.Context, tags []string) ([]core.TagValue, error) {
	d.RLock()
	client, state, index, name := d.client, d.GetStateLocked(), d.s7ReadIndex, d.Name()
	payload := 0
	if d.handler != nil {
		payload = d.handler.PDULength - 18 // gos7 byte-read reply header
	}
	d.RUnlock()

	if state != core.StateConnected || client == nil {
		d.RecordError()
		return nil, fmt.Errorf("driver %s is not connected", name)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	now := time.Now()
	results := make([]core.TagValue, len(tags))
	cycle := s7ReadCycle{driver: d, client: client, index: index}
	plan := index.plan(tags, payload)
	for i := range plan.batches {
		batch := &plan.batches[i]
		start := i * s7MaxBatchSize
		end := min(start+s7MaxBatchSize, len(tags))
		if err := cycle.readS7Batch(ctx, batch, tags[start:end], now, results[start:end]); err != nil {
			return nil, err
		}
		d.AddReadCount(uint64(end - start))
	}

	d.Lock()
	defer d.Unlock()
	if d.s7ReadIndex != index {
		return nil, fmt.Errorf("s7: configuration changed during read")
	}
	d.SetLastRead(now)
	return results, nil
}

// readAddress reads one tag with its own PLC round trip. The merged Read
// path uses it only for bit tags, which are never merged; non-bit tags are
// read through merged segments in s7_merge.go.
func (r *s7ReadCycle) readAddress(addr s7Address, dt core.DataType) (any, error) {
	buf := make([]byte, addr.size)
	if err := r.readS7Area(addr.area, addr.dbNumber, addr.start, buf); err != nil {
		return nil, fmt.Errorf("s7 read error: %w", err)
	}

	return decodeS7Buffer(buf, addr, dt, &r.driver.helper)
}

func (d *S7Driver) Write(ctx context.Context, commands []core.WriteCommand) ([]core.WriteResult, error) {
	d.RLock()
	client, index := d.client, d.s7ReadIndex
	state, name := d.GetStateLocked(), d.Name()
	d.RUnlock()
	if state != core.StateConnected || client == nil {
		return nil, fmt.Errorf("driver %s is not connected", name)
	}

	results := make([]core.WriteResult, len(commands))
	for i := range commands {
		cmd := commands[i]
		tag, ok := index.tags[cmd.Tag]

		if !ok {
			results[i] = core.WriteResult{
				Success: false,
				Error:   fmt.Sprintf("tag not found: %s", cmd.Tag),
			}
			continue
		}

		// Convert the engineering value back to the raw device
		// representation unless the command explicitly requests a raw
		// write (reads apply raw×scale+offset, so
		// an un-inverted write lands off by the scale factor).
		cmd.Value = driverbase.WriteValueForTag(cmd, core.TagConfig{Scale: tag.scale, Offset: tag.offset})

		dispatched, err := d.writeAddress(client, tag.addr, cmd)
		if err != nil {
			d.RecordError()
			var refusal *gos7.S7Error
			unknown := dispatched && (!errors.As(err, &refusal) || util.IsConnectionError(err))
			results[i] = core.WriteResult{Error: err.Error(), OutcomeUnknown: unknown}
			slog.Error("s7 write failed", "tag", cmd.Tag, "error", err)
			// Connection-class write failures tear the connection down
			// for reconnection, mirroring the Read path. The
			// handleConnLostIfCurrent guard keeps a stale client from
			// tearing down a connection that has already been replaced.
			if util.IsConnectionError(err) {
				d.handleConnLostIfCurrent(client)
			}
		} else {
			results[i] = core.WriteResult{Success: true}
			slog.Info("s7 write success", "tag", cmd.Tag, "value", cmd.Value)
		}
	}
	return results, nil
}

func (d *S7Driver) writeAddress(client gos7.Client, addr s7Address, cmd core.WriteCommand) (dispatched bool, err error) {
	buf, err := encodeS7Value(cmd.Value, addr, cmd.Type, &d.helper)
	if err != nil {
		return false, fmt.Errorf("s7 encode %s: %w", cmd.Tag, err)
	}

	// If writing a single bit, we must read-modify-write the containing byte.
	// The read and the write are separate PLC operations, so without
	// serialization two concurrent bit writes to the same byte can lose
	// updates (each reads the old byte, sets its own bit, and writes back,
	// clobbering the other). Acquire writeMu for the whole read-modify-write
	// sequence (the deferred unlock releases it after the write below).
	// Non-bit writes do not need this lock.
	if addr.isBit {
		d.writeMu.Lock()
		defer d.writeMu.Unlock()

		currentByte := make([]byte, 1)
		switch addr.area {
		case areaDB:
			err = client.AGReadDB(addr.dbNumber, addr.start, 1, currentByte)
		case areaM:
			err = client.AGReadMB(addr.start, 1, currentByte)
		case areaI:
			err = client.AGReadEB(addr.start, 1, currentByte)
		case areaQ:
			err = client.AGReadAB(addr.start, 1, currentByte)
		}
		if err != nil {
			return false, fmt.Errorf("failed to read before bit-write: %w", err)
		}

		buf = []byte{d.helper.SetBoolAt(currentByte[0], addr.bit, buf[0] != 0)}
	}

	switch addr.area {
	case areaDB:
		err = client.AGWriteDB(addr.dbNumber, addr.start, len(buf), buf)
	case areaM:
		err = client.AGWriteMB(addr.start, len(buf), buf)
	case areaI:
		err = client.AGWriteEB(addr.start, len(buf), buf)
	case areaQ:
		err = client.AGWriteAB(addr.start, len(buf), buf)
	}

	return true, err
}

func (d *S7Driver) Subscribe(ctx context.Context, tags []string) (<-chan core.DataPoint, error) {
	return nil, core.ErrSubscribeNotSupported
}

func (d *S7Driver) Capabilities() core.DriverCapabilities {
	return core.DriverCapabilities{
		CanRead:      true,
		CanWrite:     true,
		CanSubscribe: false,
		BatchRead:    true,
		MaxBatchSize: s7MaxBatchSize,
	}
}
