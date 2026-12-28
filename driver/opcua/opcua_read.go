package opcua

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/CoreC-Dev/CoreC/common/util"
	"github.com/CoreC-Dev/CoreC/core"
	"github.com/gopcua/opcua"
	"github.com/gopcua/opcua/ua"
)

type opcuaTag struct {
	name          string
	node          ua.ReadValueID
	dt            core.DataType
	scale, offset float64
}

type opcuaReadIndex struct {
	tags map[string]*opcuaTag
	last atomic.Pointer[opcuaReadPlan]
}

type opcuaReadPlan struct {
	size   int
	tags   []*opcuaTag
	chunks [][]*ua.ReadValueID
}

func (p *opcuaReadPlan) matches(names []string, size int) bool {
	if p == nil || p.size != size || len(p.tags) != len(names) {
		return false
	}
	for i, name := range names {
		if p.tags[i].name != name {
			return false
		}
	}
	return true
}

// gopcua clones ReadValueIDs before sending. Only the last fully resolved
// layout is cached, within this configuration's tag count. Aliases remain
// separate requests and result slots even when their NodeIDs match.
func (index *opcuaReadIndex) plan(names []string, size int) *opcuaReadPlan {
	if p := index.last.Load(); p.matches(names, size) {
		return p
	}
	p := &opcuaReadPlan{size: size, tags: make([]*opcuaTag, 0, len(names))}
	nodes := make([]*ua.ReadValueID, 0, len(names))
	for _, name := range names {
		if tag := index.tags[name]; tag != nil {
			p.tags = append(p.tags, tag)
			nodes = append(nodes, &tag.node)
		}
	}
	p.chunks = chunkReadValues(nodes, size)
	if len(names) > 0 && len(names) == len(p.tags) && len(names) <= len(index.tags) {
		index.last.Store(p)
	}
	return p
}

// A service or framing error discards earlier chunks. Only a complete
// read advances ReadCount and LastRead; bad node statuses are per slot.
func (d *OPCUADriver) Read(ctx context.Context, tags []string) ([]core.TagValue, error) {
	return d.read(ctx, tags, (*opcua.Client).Read)
}

type readService func(*opcua.Client, context.Context, *ua.ReadRequest) (*ua.ReadResponse, error)

func (d *OPCUADriver) read(ctx context.Context, tags []string, send readService) ([]core.TagValue, error) {
	d.RLock()
	client, state, index := d.client, d.GetStateLocked(), d.opcuaReadIndex
	size, name := d.maxBatchSize, d.Name()
	d.RUnlock()
	if state != core.StateConnected || client == nil {
		d.RecordError()
		return nil, fmt.Errorf("driver %s is not connected", name)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	now := time.Now()
	plan := index.plan(tags, size)
	if len(plan.tags) == 0 {
		return nil, fmt.Errorf("no valid tags found in request")
	}

	results := make([]core.TagValue, len(plan.tags))
	offset := 0
	for _, chunk := range plan.chunks {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		d.RLock()
		current := client == d.client && index == d.opcuaReadIndex && d.GetStateLocked() == core.StateConnected
		d.RUnlock()
		if !current {
			return nil, fmt.Errorf("opcua: client changed during read")
		}
		resp, err := send(client, ctx, &ua.ReadRequest{
			NodesToRead:        chunk,
			TimestampsToReturn: ua.TimestampsToReturnBoth,
		})
		end := offset + len(chunk)
		if err == nil {
			err = assembleReadResults(resp, plan.tags[offset:end], now, results[offset:end])
		}
		if err != nil {
			d.RecordError()
			d.Lock()
			d.SetLastErrorLocked(err.Error())
			d.Unlock()
			if ctx.Err() == nil && util.IsConnectionError(err) {
				d.handleConnLostIfCurrent(client)
			}
			return nil, fmt.Errorf("opcua batch read failed: %w", err)
		}
		offset = end
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	d.Lock()
	defer d.Unlock()
	if client != d.client || index != d.opcuaReadIndex || d.GetStateLocked() != core.StateConnected {
		return nil, fmt.Errorf("opcua: client changed during read")
	}
	d.AddReadCount(uint64(len(results)))
	d.SetLastRead(now)
	return results, nil
}

// A non-positive size yields a single chunk; empty input yields no chunks.
func chunkReadValues(readValues []*ua.ReadValueID, size int) [][]*ua.ReadValueID {
	if size <= 0 || len(readValues) <= size {
		if len(readValues) == 0 {
			return nil
		}
		return [][]*ua.ReadValueID{readValues}
	}
	return slices.Collect(slices.Chunk(readValues, size))
}

func assembleReadResults(resp *ua.ReadResponse, tags []*opcuaTag, now time.Time, results []core.TagValue) error {
	if resp == nil {
		return fmt.Errorf("missing OPC UA read response")
	}
	if resp.ResponseHeader != nil && resp.ResponseHeader.ServiceResult != ua.StatusOK {
		return resp.ResponseHeader.ServiceResult
	}
	if len(resp.Results) != len(tags) {
		return fmt.Errorf("invalid OPC UA result count: got %d, want %d", len(resp.Results), len(tags))
	}
	for i, r := range resp.Results {
		if r == nil {
			return fmt.Errorf("missing OPC UA data value at position %d", i)
		}
		tag := tags[i]
		v := core.TagValue{Tag: tag.name, Timestamp: now, Quality: core.QualityBad}
		switch {
		case r.Status != ua.StatusOK:
			v.Error = fmt.Errorf("opcua status: %v", r.Status)
		case r.Value == nil || r.Value.Value() == nil:
			v.Error = fmt.Errorf("opcua: missing value for tag %s", tag.name)
		default:
			v.Value = util.ApplyTransform(r.Value.Value(), tag.scale, tag.offset)
			v.Type, v.Quality = tag.dt, core.QualityGood
		}
		results[i] = v
	}
	return nil
}
