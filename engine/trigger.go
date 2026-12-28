package engine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/CoreC-Dev/CoreC/common/util"
	"github.com/CoreC-Dev/CoreC/core"
)

// A gate is owned by one task runner. Slot zero is always open; negative
// slots are condition tags already read in the first pass.
type triggerGate struct {
	mu         sync.Mutex
	conditions []string
	index      map[string]int
	slots      []int
	fired      []bool
	lastSample map[string]triggerSample
}

type triggerSample struct {
	value any
	known bool // false until a read is attempted; a failed observation is known with a nil value
	typ   core.DataType
}

// triggerPlan lasts for a single callback. The gate retains the latest
// observed state of each gated detail in this installation.
type triggerPlan struct {
	read       []string
	conditions []core.TagValue
	suppressed []string
	gate       *triggerGate
	err        error
}

func newTaskRunner(task core.ScheduleTask) (*taskRunner, error) {
	r := &taskRunner{task: task}
	if len(task.DeadBands) != 0 {
		r.lastValues = make(map[string]float64, len(task.DeadBands))
	}
	if len(task.GroupGated) == 0 {
		return r, nil
	}
	details := make(map[string]string)
	for group, names := range task.GroupGated {
		condition := task.GroupTrigger[group]
		if condition == "" {
			return nil, fmt.Errorf("trigger group %q has no readable condition", group)
		}
		for _, name := range names {
			if other, exists := details[name]; exists && other != condition {
				return nil, fmt.Errorf("conflicting trigger conditions for tag %q", name)
			}
			details[name] = condition
		}
	}
	g := &triggerGate{index: make(map[string]int), slots: make([]int, len(task.Tags))}
	// First use fixes the order, including conditions from other periods.
	for i, name := range task.Tags {
		if condition, gated := details[name]; gated {
			if g.index[condition] == 0 {
				g.conditions = append(g.conditions, condition)
				g.index[condition] = len(g.conditions)
			}
			g.slots[i] = g.index[condition]
		}
	}
	if len(g.conditions) == 0 {
		return r, nil
	}
	g.lastSample = make(map[string]triggerSample, len(details))
	for name := range details {
		g.lastSample[name] = triggerSample{}
	}
	g.fired = make([]bool, len(g.conditions)+1)
	g.fired[0] = true
	for i, name := range task.Tags {
		if slot := g.index[name]; slot != 0 {
			if g.slots[i] != 0 {
				return nil, fmt.Errorf("condition %q cannot itself be gated", name)
			}
			g.slots[i] = -1
		}
	}
	r.gate = g
	return r, nil
}

// Each task decides its gates from the current read and delivers each sampled
// condition once, even when the condition's own poll runs at another period.
func (r *taskRunner) gateTriggerTags(ctx context.Context, task core.ScheduleTask,
	read func(context.Context, string, []string) ([]core.TagValue, error)) triggerPlan {
	g := r.gate
	if g == nil {
		return triggerPlan{read: task.Tags}
	}
	clear(g.fired[1:])
	values, err := read(ctx, task.Driver, g.conditions)
	p := triggerPlan{gate: g, err: err}
	if err == nil {
		positions := make(map[int]int, len(g.conditions))
		for _, v := range values {
			slot := g.index[v.Tag]
			if slot == 0 {
				continue
			}
			g.fired[slot] = triggerFired(v)
			if pos, exists := positions[slot]; exists {
				// Keep one fresh condition point per related condition. If a
				// driver returns duplicates, the last value is the one used by
				// the gate and the one delivered downstream.
				p.conditions[pos] = cloneTagValue(v)
				continue
			}
			positions[slot] = len(p.conditions)
			p.conditions = append(p.conditions, cloneTagValue(v))
		}
	}
	// Fill from both ends, preserving configuration order in both lists.
	names := make([]string, len(task.Tags))
	lo, hi := 0, len(names)
	for i, slot := range g.slots {
		switch {
		case slot < 0:
			continue
		case g.fired[slot]:
			names[lo] = task.Tags[i]
			lo++
		default:
			hi--
			names[hi] = task.Tags[i]
		}
	}
	p.read = names[:lo:lo]
	if hi < len(names) {
		p.suppressed = names[hi:]
		slices.Reverse(p.suppressed)
		r.skipped.Add(1)
	}
	return p
}

// Timer delivery can lag its deadline when the process is stalled. Never
// initiate another read once the original cycle budget has been spent.
func readBudgetError(ctx context.Context, stage string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%s: %w", stage, err)
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= 0 {
		return fmt.Errorf("%s: %w", stage, context.DeadlineExceeded)
	}
	return nil
}

func (r *taskRunner) readCycle(ctx context.Context, read func(context.Context, string, []string) ([]core.TagValue, error)) ([]core.TagValue, *triggerPlan, error) {
	if err := readBudgetError(ctx, "before first read"); err != nil {
		return nil, nil, err
	}
	if r.gate == nil {
		if len(r.task.Tags) == 0 {
			return nil, nil, nil
		}
		values, err := read(ctx, r.task.Driver, r.task.Tags)
		if err != nil {
			return nil, nil, err
		}
		return values, nil, nil
	}
	p := r.gateTriggerTags(ctx, r.task, read)
	g := r.gate
	if len(p.read) == 0 {
		return p.conditions, &p, p.err
	}
	// A requested detail is unknown until this pass supplies a good value.
	// This also covers missing replies, expiry between passes and a reload
	// that retires the task while the read is still in flight.
	g.invalidateTags(p.read)
	if err := readBudgetError(ctx, "before detail read"); err != nil {
		return p.conditions, &p, errors.Join(p.err, err)
	}
	detail, err := read(ctx, r.task.Driver, p.read)
	if err != nil {
		return p.conditions, &p, errors.Join(p.err, err)
	}
	g.rememberDetails(detail)
	if len(p.conditions) == 0 {
		return detail, &p, p.err
	}
	return append(p.conditions, detail...), &p, p.err
}

func (g *triggerGate) invalidateTags(tags []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, tag := range tags {
		if prev, gated := g.lastSample[tag]; gated {
			g.lastSample[tag] = triggerSample{known: true, typ: prev.typ}
		}
	}
}

// The gate observes raw results, including samples later filtered by deadband.
func (g *triggerGate) rememberDetails(values []core.TagValue) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, v := range values {
		if _, gated := g.lastSample[v.Tag]; !gated {
			continue
		}
		sample := triggerSample{known: true, typ: v.Type}
		if v.Quality == core.QualityGood && v.Error == nil && v.Value != nil {
			sample.value = cloneTriggerValue(v.Value)
		}
		g.lastSample[v.Tag] = sample
	}
}

func cloneTriggerValue(value any) any {
	if b, ok := value.([]byte); ok {
		return slices.Clone(b)
	}
	return value
}

func cloneTagValue(value core.TagValue) core.TagValue {
	value.Value = cloneTriggerValue(value.Value)
	return value
}

func (p *triggerPlan) lastReported(cache *LatestCache, driver, tag string) (triggerSample, bool) {
	if p.gate != nil {
		p.gate.mu.Lock()
		sample := p.gate.lastSample[tag]
		p.gate.mu.Unlock()
		return sample, sample.known
	}
	last, ok := cache.Get(driver, tag)
	return triggerSample{value: last.Value, typ: last.Type}, ok && last.Quality == core.QualityGood && last.Device == ""
}

// A new write revision does not change the identity of an unchanged read
// endpoint. A gated detail also depends on its condition's read identity.
func triggerSampleReusableTags(oldConfig, newConfig core.DriverConfig) map[string]bool {
	if !sameDriverReadIdentity(oldConfig, newConfig) {
		return nil
	}
	oldTags := tagConfigByName(oldConfig.Tags)
	newTags := tagConfigByName(newConfig.Tags)
	reusable := make(map[string]bool, len(oldTags))
	for name, oldTag := range oldTags {
		if !sameTagReadIdentity(oldTag, newTags[name]) {
			continue
		}
		if flag := oldTag.Triggers; flag != "" && !sameTagReadIdentity(oldTags[flag], newTags[flag]) {
			continue
		}
		reusable[name] = true
	}
	return reusable
}

func sameDriverReadIdentity(a, b core.DriverConfig) bool {
	return a.Name == b.Name && a.Type == b.Type && reflect.DeepEqual(a.Settings, b.Settings)
}

func tagConfigByName(tags []core.TagConfig) map[string]*core.TagConfig {
	byName := make(map[string]*core.TagConfig, len(tags))
	for i := range tags {
		name := tags[i].Name
		if _, duplicate := byName[name]; duplicate {
			byName[name] = nil // ambiguous read source
			continue
		}
		byName[name] = &tags[i]
	}
	return byName
}

func sameTagReadIdentity(a, b *core.TagConfig) bool {
	return a != nil && b != nil && a.Protect != "write-only" &&
		a.Name == b.Name && a.Address == b.Address && a.Type == b.Type &&
		a.Scale == b.Scale && a.Offset == b.Offset && a.Protect == b.Protect &&
		a.Triggers == b.Triggers && a.TriggerGroup == b.TriggerGroup
}

func driverTriggerGates(s *scheduler, driver string) []*triggerGate {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var gates []*triggerGate
	for _, runner := range s.tasks {
		if runner.task.Driver == driver && runner.gate != nil {
			gates = append(gates, runner.gate)
		}
	}
	return gates
}

// Copy observations after the old tasks have been cancelled. Any observation
// by the new task wins, including a failure, regardless of device timestamps.
func restoreTriggerSamples(s *scheduler, driver string, previous []*triggerGate, reusable map[string]bool) {
	if len(previous) == 0 || len(reusable) == 0 {
		return
	}
	samples := make(map[string]triggerSample)
	for _, g := range previous {
		g.mu.Lock()
		for tag, sample := range g.lastSample {
			if sample.known && reusable[tag] {
				sample.value = cloneTriggerValue(sample.value)
				samples[tag] = sample
			}
		}
		g.mu.Unlock()
	}
	for _, g := range driverTriggerGates(s, driver) {
		g.mu.Lock()
		for tag, current := range g.lastSample {
			if sample, ok := samples[tag]; ok && !current.known {
				g.lastSample[tag] = sample
			}
		}
		g.mu.Unlock()
	}
}

func triggerFired(v core.TagValue) bool {
	if v.Quality != core.QualityGood || v.Error != nil {
		return false
	}
	if b, ok := v.Value.(bool); ok {
		return b
	}
	f, ok := util.ToFloat64OK(v.Value)
	return ok && f != 0 && !math.IsNaN(f) && !math.IsInf(f, 0)
}
