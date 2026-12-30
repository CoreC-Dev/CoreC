package s7

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/CoreC-Dev/CoreC/common/util"
	"github.com/CoreC-Dev/CoreC/core"
	"github.com/robinson/gos7"
)

const (
	s7MergeGapLimit = 32
	// Logical failure domain; the negotiated payload can be smaller.
	s7MaxPDUReadLen = 480
)

type s7ReadTag struct {
	index         int // result slot within the input chunk
	name          string
	addr          s7Address
	dt            core.DataType
	scale, offset float64
}

type s7ReadIndex struct {
	tags map[string]s7ReadTag
	last atomic.Pointer[s7ReadPlan]
}

type s7ReadPlan struct {
	names   []string
	payload int
	batches []s7ReadBatch
}

type s7ReadBatch struct {
	segments []s7ReadSegment
	bits     []s7ReadTag
	unknown  []int
}

type s7ReadSegment struct {
	area     s7Area
	dbNumber int
	start    int
	length   int
	entries  []s7ReadTag
	parts    []s7ReadPart
}

type s7ReadPart struct {
	start, end int // absolute byte offsets, end exclusive
}

// The cache is scoped to one Init. Only one layout, bounded by the tag
// count, is retained. A reconnect can negotiate a different payload.
func (index *s7ReadIndex) plan(names []string, payload int) *s7ReadPlan {
	if p := index.last.Load(); p != nil && p.payload == payload && slices.Equal(p.names, names) {
		return p
	}
	p := &s7ReadPlan{payload: payload}
	if len(names) > 0 && len(names) <= len(index.tags) {
		p.names = make([]string, len(names))
	}
	for start := 0; start < len(names); start += s7MaxBatchSize {
		chunk := names[start:min(start+s7MaxBatchSize, len(names))]
		var batch s7ReadBatch
		words := make([]s7ReadTag, 0, len(chunk))
		for i, name := range chunk {
			tag, ok := index.tags[name]
			if !ok {
				batch.unknown = append(batch.unknown, i)
				p.names = nil
				continue
			}
			if p.names != nil {
				p.names[start+i] = tag.name
			}
			tag.index = i
			if tag.addr.isBit {
				batch.bits = append(batch.bits, tag)
			} else {
				words = append(words, tag)
			}
		}
		batch.segments = planS7ReadSegments(words)
		for i := range batch.segments {
			seg := &batch.segments[i]
			seg.parts = seg.payloadParts(payload)
		}
		p.batches = append(p.batches, batch)
	}
	if p.names != nil {
		index.last.Store(p)
	}
	return p
}

// The planner owns tags. Entries are stable within equal addresses and
// each segment borrows its immutable window of the sorted chunk.
func planS7ReadSegments(tags []s7ReadTag) []s7ReadSegment {
	slices.SortStableFunc(tags, func(a, b s7ReadTag) int {
		return cmp.Or(cmp.Compare(a.addr.area, b.addr.area), cmp.Compare(a.addr.dbNumber, b.addr.dbNumber), cmp.Compare(a.addr.start, b.addr.start))
	})
	var segments []s7ReadSegment
	for len(tags) != 0 {
		first := tags[0].addr
		end := first.start + first.size
		n := 1
		for ; n < len(tags); n++ {
			a := tags[n].addr
			if a.area != first.area || a.dbNumber != first.dbNumber || a.start-end > s7MergeGapLimit || a.start+a.size-first.start > s7MaxPDUReadLen {
				break
			}
			end = max(end, a.start+a.size)
		}
		segments = append(segments, s7ReadSegment{
			area: first.area, dbNumber: first.dbNumber, start: first.start,
			length: end - first.start, entries: tags[:n:n],
		})
		tags = tags[n:]
	}
	return segments
}

// Split inside a logical segment only. Prefer complete values and skip
// padding between telegrams. If this would reread overlapping bytes or
// exceed gos7's telegram count, leave fragmentation to gos7.
func (seg *s7ReadSegment) payloadParts(payload int) []s7ReadPart {
	if payload <= 0 || seg.length <= payload {
		return nil
	}
	limit := (seg.length + payload - 1) / payload
	var parts []s7ReadPart
	start, end := seg.start, seg.start
	for i := range seg.entries {
		a := seg.entries[i].addr
		if a.start+a.size-start > payload {
			if a.start < end || a.size > payload || len(parts)+1 >= limit {
				return nil
			}
			parts = append(parts, s7ReadPart{start, end})
			start = a.start
		}
		end = max(end, a.start+a.size)
	}
	return append(parts, s7ReadPart{start, end})
}

type s7ReadCycle struct {
	driver *S7Driver
	client gos7.Client
	index  *s7ReadIndex
}

func (r *s7ReadCycle) readS7Area(area s7Area, dbNumber, start int, buf []byte) error {
	d, client := r.driver, r.client
	d.RLock()
	current := d.client == client && d.s7ReadIndex == r.index && d.GetStateLocked() == core.StateConnected
	d.RUnlock()
	if !current {
		return fmt.Errorf("s7: client changed during read")
	}
	switch area {
	case areaDB:
		return client.AGReadDB(dbNumber, start, len(buf), buf)
	case areaM:
		return client.AGReadMB(start, len(buf), buf)
	case areaI:
		return client.AGReadEB(start, len(buf), buf)
	case areaQ:
		return client.AGReadAB(start, len(buf), buf)
	default:
		return fmt.Errorf("s7: unknown memory area %d", area)
	}
}

func (r *s7ReadCycle) readS7Batch(ctx context.Context, batch *s7ReadBatch, names []string, now time.Time, values []core.TagValue) error {
	d := r.driver
	for _, i := range batch.unknown {
		values[i] = core.TagValue{Tag: names[i], Quality: core.QualityBad, Timestamp: now, Error: fmt.Errorf("tag not found: %s", names[i])}
	}
	for i := range batch.segments {
		if err := ctx.Err(); err != nil {
			return err
		}
		seg := &batch.segments[i]
		buf := make([]byte, seg.length)
		err := seg.read(ctx, r, buf)
		if err != nil {
			err = fmt.Errorf("s7 read error: %w", err)
			if util.IsConnectionError(err) {
				d.handleConnLostIfCurrent(r.client)
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			d.recordReadFailure(err)
			for _, tag := range seg.entries {
				values[tag.index] = core.TagValue{Tag: tag.name, Quality: core.QualityBad, Timestamp: now, Error: err}
			}
			continue
		}
		d.decodeSegment(seg, buf, now, values)
	}
	for _, tag := range batch.bits {
		if err := ctx.Err(); err != nil {
			return err
		}
		values[tag.index] = r.readBitTag(tag, now)
	}
	return ctx.Err()
}

func (seg *s7ReadSegment) read(ctx context.Context, r *s7ReadCycle, buf []byte) error {
	if len(seg.parts) == 0 {
		return r.readS7Area(seg.area, seg.dbNumber, seg.start, buf)
	}
	for _, part := range seg.parts {
		if err := ctx.Err(); err != nil {
			return err
		}
		dest := buf[part.start-seg.start : part.end-seg.start]
		if err := r.readS7Area(seg.area, seg.dbNumber, part.start, dest); err != nil {
			return err
		}
	}
	return nil
}

// A failed part invalidates the entire logical segment. Decode only once
// all its parts succeeded, limiting each decoder to its own value's bytes.
func (d *S7Driver) decodeSegment(seg *s7ReadSegment, buf []byte, now time.Time, values []core.TagValue) {
	for _, tag := range seg.entries {
		off := tag.addr.start - seg.start
		end := off + tag.addr.size
		val, err := decodeS7Buffer(buf[off:end:end], tag.addr, tag.dt, &d.helper)
		if err != nil {
			err = fmt.Errorf("s7 read error: %w", err)
			d.recordReadFailure(err)
			values[tag.index] = core.TagValue{Tag: tag.name, Quality: core.QualityBad, Timestamp: now, Error: err}
			continue
		}
		values[tag.index] = s7GoodTagValue(tag, val, now)
	}
}

// Bit tags remain independent and in input order.
func (r *s7ReadCycle) readBitTag(tag s7ReadTag, now time.Time) core.TagValue {
	val, err := r.readAddress(tag.addr, tag.dt)
	if err != nil {
		r.driver.recordReadFailure(err)
		if util.IsConnectionError(err) {
			r.driver.handleConnLostIfCurrent(r.client)
		}
		return core.TagValue{Tag: tag.name, Quality: core.QualityBad, Timestamp: now, Error: err}
	}
	return s7GoodTagValue(tag, val, now)
}

func s7GoodTagValue(tag s7ReadTag, val any, now time.Time) core.TagValue {
	return core.TagValue{
		Tag:       tag.name,
		Value:     util.ApplyTransform(val, tag.scale, tag.offset),
		Type:      tag.dt,
		Quality:   core.QualityGood,
		Timestamp: now,
	}
}

func (d *S7Driver) recordReadFailure(err error) {
	d.RecordError()
	d.Lock()
	d.SetLastErrorLocked(err.Error())
	d.Unlock()
}
