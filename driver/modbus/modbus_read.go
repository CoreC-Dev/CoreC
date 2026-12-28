package modbus

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync/atomic"
	"time"

	"github.com/CoreC-Dev/CoreC/common/util"
	"github.com/CoreC-Dev/CoreC/core"
	mb "github.com/simonvetter/modbus"
)

var errModbusNotConnected = errors.New("modbus: client is not connected (connection lost)")

// An index belongs to one Init, including its unit ID and address table.
// Only the last fully resolved layout is retained, never caller slices,
// values, connections or contexts.
type modbusReadIndex struct {
	tags     map[string]*batchTagReq
	last     atomic.Pointer[modbusReadPlan]
	maxRetry int
	backoff  time.Duration
	rtuGate  chan struct{}
}

type batchTagReq struct {
	name          string
	ai            addrInfo
	dt            core.DataType
	scale, offset float64
	qty           uint16 // zero for an unsupported type or invalid span
}

type modbusReadPlan struct {
	tags    []*batchTagReq // nil for unknown names
	batches []readBatch
}

type readBatch struct {
	area    areaType
	start   uint16
	qty     uint16
	indices []int
}

func newModbusReadIndex(tags []core.TagConfig) (*modbusReadIndex, error) {
	index := &modbusReadIndex{tags: make(map[string]*batchTagReq, len(tags))}
	entries := make([]batchTagReq, len(tags))
	for i := range tags {
		tag := &tags[i]
		ai, err := parseModbusAddress(tag.Address)
		if err != nil {
			return nil, fmt.Errorf("tag %s: invalid address %q: %w", tag.Name, tag.Address, err)
		}
		dt, ok := core.ParseDataType(tag.Type)
		if !ok {
			return nil, fmt.Errorf("tag %s: invalid data type %q", tag.Name, tag.Type)
		}
		qty, _ := batchQuantity(ai, dt)
		entries[i] = batchTagReq{name: tag.Name, ai: ai, dt: dt, scale: tag.Scale, offset: tag.Offset, qty: qty}
		index.tags[tag.Name] = &entries[i]
	}
	return index, nil
}

func batchQuantity(ai addrInfo, dt core.DataType) (uint16, bool) {
	if ai.area == areaCoil || ai.area == areaDiscreteInput {
		if dt != core.TypeBool {
			return 0, false
		}
		return 1, true
	}
	var qty uint16
	switch dt {
	case core.TypeBool, core.TypeUint16, core.TypeInt16:
		qty = 1
	case core.TypeUint32, core.TypeInt32, core.TypeFloat32:
		qty = 2
	case core.TypeFloat64, core.TypeUint64, core.TypeInt64:
		qty = 4
	default:
		return 0, false
	}
	if int(ai.addr)+int(qty) > 1<<16 {
		return 0, false
	}
	return qty, true
}

func (p *modbusReadPlan) matches(names []string) bool {
	if p == nil || len(p.tags) != len(names) {
		return false
	}
	for i, name := range names {
		if p.tags[i] == nil || p.tags[i].name != name {
			return false
		}
	}
	return true
}

func (index *modbusReadIndex) plan(names []string) *modbusReadPlan {
	if p := index.last.Load(); p.matches(names) {
		return p
	}
	p := &modbusReadPlan{tags: make([]*batchTagReq, len(names))}
	cacheable := len(names) > 0 && len(names) <= len(index.tags)
	var groups [areaHoldingRegister + 1][]int
	var order []areaType
	for i, name := range names {
		tag := index.tags[name]
		p.tags[i] = tag
		if tag == nil {
			cacheable = false
			continue
		}
		if tag.qty == 0 {
			continue
		}
		area := tag.ai.area
		if len(groups[area]) == 0 {
			order = append(order, area)
		}
		groups[area] = append(groups[area], i)
	}
	for _, area := range order {
		indices := groups[area]
		slices.SortStableFunc(indices, func(a, b int) int {
			return cmp.Compare(p.tags[a].ai.addr, p.tags[b].ai.addr)
		})
		p.batches = mergeBatches(p.batches, area, indices, p.tags)
	}
	if cacheable {
		index.last.Store(p)
	}
	return p
}

// End is exclusive and can be 65536. Never read across a gap or split a
// value. The driver's advertised limit applies to bit areas as well.
func mergeBatches(batches []readBatch, area areaType, indices []int, tags []*batchTagReq) []readBatch {
	for len(indices) != 0 {
		first := tags[indices[0]]
		start := int(first.ai.addr)
		end := start + int(first.qty)
		n := 1
		for ; n < len(indices); n++ {
			tag := tags[indices[n]]
			next := int(tag.ai.addr)
			merged := max(end, next+int(tag.qty))
			if next > end || merged-start > modbusMaxBatchSize {
				break
			}
			end = merged
		}
		batches = append(batches, readBatch{area: area, start: first.ai.addr, qty: uint16(end - start), indices: indices[:n:n]})
		indices = indices[n:]
	}
	return batches
}

func (b *modbusBase) Read(ctx context.Context, tags []string) ([]core.TagValue, error) {
	b.RLock()
	client, state, index, name := b.client, b.GetStateLocked(), b.index, b.Name()
	b.RUnlock()
	if state != core.StateConnected || client == nil {
		b.RecordError()
		return nil, fmt.Errorf("driver %s is not connected (state: %s)", name, state)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	now := time.Now()
	plan := index.plan(tags)
	results := make([]core.TagValue, len(tags))
	cycle := modbusReadCycle{base: b, index: index, client: client}
	if err := cycle.readBatches(ctx, plan, results); err != nil {
		return nil, err
	}

	// Fallback requests and results follow input order, not wire order.
	for i, name := range tags {
		tag := plan.tags[i]
		result := &results[i]
		result.Tag, result.Timestamp = name, now
		if tag == nil {
			result.Quality, result.Error = core.QualityBad, fmt.Errorf("tag not found: %s", name)
			continue
		}
		if tag.qty == 0 {
			result.Error = invalidReadTag(tag.ai, tag.dt, name)
		} else if result.Value == nil && result.Error == nil {
			result.Error = cycle.retry(ctx, func(c modbusClient) error {
				var err error
				result.Value, err = b.readTag(c, tag.ai, tag.dt, name)
				return err
			})
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			b.recordException(result.Error)
		}
		if result.Error != nil {
			b.RecordError()
			b.Lock()
			b.SetLastErrorLocked(result.Error.Error())
			b.Unlock()
			result.Quality = core.QualityBad
			continue
		}
		result.Value = util.ApplyTransform(result.Value, tag.scale, tag.offset)
		result.Type, result.Quality = tag.dt, core.QualityGood
	}
	b.Lock()
	defer b.Unlock()
	if b.index != index {
		return nil, fmt.Errorf("modbus: configuration changed during read")
	}
	b.AddReadCount(uint64(len(tags)))
	b.SetLastRead(now)
	return results, nil
}

// A retry may pick up a reconnected client but never a different Init.
type modbusReadCycle struct {
	base   *modbusBase
	index  *modbusReadIndex
	client modbusClient
}

func (r *modbusReadCycle) readBatches(ctx context.Context, plan *modbusReadPlan, results []core.TagValue) error {
	for _, batch := range plan.batches {
		err := r.retry(ctx, func(c modbusClient) error {
			return r.base.readBatch(c, batch, plan.tags, results)
		})
		if err == nil {
			continue
		}
		r.base.recordException(err)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var exception mb.Error
		errors.As(err, &exception)
		for _, i := range batch.indices {
			tag := plan.tags[i]
			smaller := tag.qty < batch.qty
			if exception == mb.ErrRequestTimedOut {
				if !r.canFallbackTimedOutTag(ctx, batch, tag) {
					results[i].Error = err
				}
				continue
			}
			if !canRescueTag(exception, smaller) {
				results[i].Error = err
			}
		}
	}
	return ctx.Err()
}

// A range refusal can only be isolated by a smaller request. A temporary
// device failure can clear before the per-tag pass, even for a singleton.
// Never fan out a transport or framing error.
func canRescueTag(exception mb.Error, smaller bool) bool {
	switch exception {
	case mb.ErrIllegalDataAddress, mb.ErrIllegalDataValue:
		return smaller
	case mb.ErrServerDeviceFailure, mb.ErrServerDeviceBusy, mb.ErrMemoryParityError:
		return true
	}
	return false
}

// MBAP transports discard complete late response frames with stale transaction
// IDs. RTU has no transaction ID; its timed-out transport is retired instead.
// Leave enough caller time for one full request before beginning fallback.
func (r *modbusReadCycle) canFallbackTimedOutTag(ctx context.Context, batch readBatch, tag *batchTagReq) bool {
	if r.index.rtuGate != nil || tag.qty >= batch.qty || ctx.Err() != nil {
		return false
	}
	deadline, ok := ctx.Deadline()
	return !ok || r.base.timeout <= 0 || time.Until(deadline) > r.base.timeout
}

func (r *modbusReadCycle) retry(ctx context.Context, read func(modbusClient) error) error {
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if r.client == nil {
			return errModbusNotConnected
		}
		err := r.base.exchange(ctx, r.index, r.client, func() error { return read(r.client) })
		if err == nil || err == errModbusNotConnected || err == ctx.Err() {
			return err
		}
		rtuTimeout := r.index.rtuGate != nil && errors.Is(err, mb.ErrRequestTimedOut)
		if !rtuTimeout && !modbusConnectionError(err) {
			return err
		}
		if attempt >= r.index.maxRetry || ctx.Err() != nil {
			r.base.handleConnLostIfCurrent(r.client)
			return err
		}
		select {
		case <-ctx.Done():
			r.base.handleConnLostIfCurrent(r.client)
			return ctx.Err()
		case <-time.After(r.index.backoff):
		}
		r.base.RLock()
		if r.base.index == r.index {
			r.client = r.base.client
		} else {
			r.client = nil
		}
		r.base.RUnlock()
		if r.client == nil {
			return err
		}
	}
}

func modbusConnectionError(err error) bool {
	var exception mb.Error
	if errors.As(err, &exception) && exception == mb.ErrRequestTimedOut {
		return false
	}
	return util.IsConnectionError(err)
}

// RTU has no transaction ID. Retire a timed-out transport before another
// queued exchange can consume a late reply as its own.
func (b *modbusBase) exchange(ctx context.Context, index *modbusReadIndex, client modbusClient, send func() error) error {
	if index.rtuGate != nil {
		select {
		case index.rtuGate <- struct{}{}:
			defer func() { <-index.rtuGate }()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	b.RLock()
	current := b.index == index && b.client == client && b.GetStateLocked() == core.StateConnected
	b.RUnlock()
	if !current {
		return errModbusNotConnected
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	err := send()
	if index.rtuGate != nil && errors.Is(err, mb.ErrRequestTimedOut) {
		b.handleConnLostIfCurrent(client)
	}
	return err
}

// readBatch commits only complete replies. Every supported Modbus scalar,
// including zero and false, has a non-nil representation in Value.
func (b *modbusBase) readBatch(client modbusClient, batch readBatch, tags []*batchTagReq, results []core.TagValue) error {
	if client == nil {
		return errModbusNotConnected
	}
	data, err := readRange(client, addrInfo{area: batch.area, addr: batch.start}, batch.qty)
	if err != nil {
		return fmt.Errorf("batch read %s: %w", areaName(batch.area), err)
	}
	for _, idx := range batch.indices {
		tag := tags[idx]
		offset := int(tag.ai.addr) - int(batch.start)
		value, err := data.decode(offset, tag.dt)
		if err != nil {
			for _, i := range batch.indices {
				results[i].Value = nil
			}
			return fmt.Errorf("batch decode tag %s: %w", tag.name, err)
		}
		results[idx].Value = value
	}
	return nil
}

func (b *modbusBase) readTag(client modbusClient, ai addrInfo, dt core.DataType, tagName string) (any, error) {
	if client == nil {
		return nil, errModbusNotConnected
	}
	qty, ok := batchQuantity(ai, dt)
	if !ok {
		return nil, invalidReadTag(ai, dt, tagName)
	}
	data, err := readRange(client, ai, qty)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", dt, err)
	}
	return data.decode(0, dt)
}

func invalidReadTag(ai addrInfo, dt core.DataType, tagName string) error {
	if ai.area == areaCoil || ai.area == areaDiscreteInput {
		return fmt.Errorf("tag %s: type %s is not supported on %s area (only bool is supported on coil/discrete-input areas)", tagName, dt, areaName(ai.area))
	}
	if _, supported := batchQuantity(addrInfo{area: ai.area}, dt); !supported {
		return fmt.Errorf("unsupported data type: %s", dt)
	}
	return fmt.Errorf("tag %s: %s exceeds maximum Modbus register address (65535)", tagName, dt)
}

type modbusData struct {
	bits []bool
	regs []uint16
}

func readRange(client modbusClient, ai addrInfo, qty uint16) (modbusData, error) {
	var data modbusData
	var err error
	switch ai.area {
	case areaCoil:
		data.bits, err = client.ReadCoils(ai.addr, qty)
	case areaDiscreteInput:
		data.bits, err = client.ReadDiscreteInputs(ai.addr, qty)
	default:
		data.regs, err = client.ReadRegisters(ai.addr, qty, ai.regType())
	}
	if err == nil && len(data.bits)+len(data.regs) != int(qty) {
		err = mb.ErrShortFrame
	}
	return data, err
}

func (d modbusData) decode(offset int, dt core.DataType) (any, error) {
	if d.bits != nil {
		return d.bits[offset], nil
	}
	regs := d.regs[offset:]
	switch dt {
	case core.TypeBool:
		return regs[0] != 0, nil
	case core.TypeUint16:
		return regs[0], nil
	case core.TypeInt16:
		return int16(regs[0]), nil
	case core.TypeUint32, core.TypeInt32, core.TypeFloat32:
		v := uint32(regs[0])<<16 | uint32(regs[1])
		if dt == core.TypeFloat32 {
			return math.Float32frombits(v), nil
		}
		if dt == core.TypeInt32 {
			return int32(v), nil
		}
		return v, nil
	case core.TypeUint64, core.TypeInt64, core.TypeFloat64:
		v := uint64(regs[0])<<48 | uint64(regs[1])<<32 | uint64(regs[2])<<16 | uint64(regs[3])
		if dt == core.TypeFloat64 {
			return math.Float64frombits(v), nil
		}
		if dt == core.TypeInt64 {
			return int64(v), nil
		}
		return v, nil
	default:
		return nil, fmt.Errorf("unsupported data type: %s", dt)
	}
}
