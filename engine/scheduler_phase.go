package engine

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

type readPhase struct {
	delay    time.Duration
	priority <-chan core.DataPoint
}

func waitForPhase(ctx context.Context, delay time.Duration) bool {
	if delay <= 0 {
		return true
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// After a process stall, several staggered reads may finish together. Only
// cohorts with an explicit priority reserve can spend part of their slack
// here. There is no extra queue or per-point wait. Depth is a hint, not a
// reservation: DataBus still owns admission and drop accounting.
func (p readPhase) beforeDispatch(ctx context.Context, tick time.Time, period time.Duration, points int) bool {
	limit := cap(p.priority) * 3 / 4
	if p.priority == nil || points > limit || len(p.priority)+points <= limit {
		return true
	}
	now := time.Now()
	budget := min(period/5, 20*time.Millisecond, tick.Add(period-period/10).Sub(now))
	if budget <= 0 {
		return true
	}
	deadline := now.Add(budget)
	timer := time.NewTimer(min(budget, time.Millisecond))
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
		}
		remaining := time.Until(deadline)
		if remaining <= 0 || len(p.priority)+points <= limit {
			return true
		}
		timer.Reset(min(remaining, time.Millisecond))
	}
}

// Only independent, single-period startup cohorts are staggered. A live add
// or replacement never moves existing tasks. The offset is a one-time delay,
// bounded below the next nominal tick, not a change to the polling period.
func startupPhases(config *core.Config, fallback time.Duration) map[string]time.Duration {
	if !config.Global.Engine.SpreadReads || len(config.Drivers) < 2 || len(config.DerivedTags) != 0 {
		return nil
	}
	links := make(map[string]int)
	for i := range config.Drivers {
		links[collectionLink(&config.Drivers[i])]++
	}
	cohorts := make(map[time.Duration][]string)
	weights := make(map[string]int)
	for i := range config.Drivers {
		d := &config.Drivers[i]
		if len(d.Settings) != 0 {
			if key := collectionLink(d); key == "" || links[key] > 1 {
				continue
			}
		}
		period, n := independentPeriod(d, fallback)
		if n > 0 && period <= core.DefaultHighPriorityInterval {
			cohorts[period] = append(cohorts[period], d.Name)
			weights[d.Name] = n
		}
	}
	phases := make(map[string]time.Duration)
	for period, names := range cohorts {
		if len(names) < 2 {
			continue
		}
		slices.Sort(names)
		total := 0
		for _, name := range names {
			total += weights[name]
		}
		window := min(period, 100*time.Millisecond)
		preceding := 0
		for _, name := range names {
			phases[name] = window * time.Duration(preceding) / time.Duration(total)
			preceding += weights[name]
		}
	}
	return phases
}

func independentPeriod(d *core.DriverConfig, fallback time.Duration) (period time.Duration, count int) {
	if d.TagsFile != "" && d.TagsInterval != "" {
		return 0, 0
	}
	for i := range d.Tags {
		tag := &d.Tags[i]
		if tag.Group != "" || tag.TriggerGroup != "" || tag.Triggers != "" || tag.EnforceInterval != "" || tag.ReadTimeout != "" {
			return 0, 0
		}
		if tag.Protect == "write-only" {
			continue
		}
		next := tagInterval(tag, fallback)
		if count > 0 && period != next {
			return 0, 0
		}
		period = next
		count++
	}
	return period, count
}

// Different ports, units or racks on one host do not prove independence.
func collectionLink(d *core.DriverConfig) string {
	if host, ok := d.Settings["host"].(string); ok {
		return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	}
	if endpoint, ok := d.Settings["endpoint"].(string); ok {
		if u, err := url.Parse(endpoint); err == nil {
			return strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
		}
	}
	return ""
}
