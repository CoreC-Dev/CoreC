package engine

import (
	"fmt"
	"log/slog"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

// A readable detail must never fall back to an ordinary read when its
// condition is absent from the collection schedule.
func validateTriggerTags(config core.DriverConfig) error {
	conditions := make(map[string]bool)
	for i := range config.Tags {
		t := &config.Tags[i]
		if t.TriggerGroup == "" {
			continue
		}
		if t.Triggers != "" {
			return fmt.Errorf("driver %s: tag %q: trigger-group and triggers are mutually exclusive", config.Name, t.Name)
		}
		conditions[t.Name] = t.Protect != "write-only"
	}
	for i := range config.Tags {
		t := &config.Tags[i]
		if t.Protect != "write-only" && t.Triggers != "" && !conditions[t.Triggers] {
			return fmt.Errorf("driver %s: tag %q: triggers %q is not a readable trigger-group condition", config.Name, t.Name, t.Triggers)
		}
	}
	return nil
}

func tagInterval(t *core.TagConfig, fallback time.Duration) time.Duration {
	if t.Interval != "" {
		if d, err := time.ParseDuration(t.Interval); err == nil && d > 0 {
			return d
		}
	}
	if fallback > 0 {
		return fallback
	}
	return core.DefaultTagInterval
}

// Clamp before grouping: each effective (driver, interval) has one task,
// in tag declaration order, with one shared deadline for both read passes.
func driverTasks(config core.DriverConfig, fallback, floor time.Duration) []core.ScheduleTask {
	var tasks []core.ScheduleTask
	groups := make(map[time.Duration]int)
	var raised map[time.Duration][]string
	for i := range config.Tags {
		tag := &config.Tags[i]
		if tag.Protect == "write-only" {
			continue
		}
		interval := tagInterval(tag, fallback)
		if interval < floor {
			if raised == nil {
				raised = make(map[time.Duration][]string)
			}
			raised[interval] = append(raised[interval], tag.Name)
			interval = floor
		}
		idx, ok := groups[interval]
		if !ok {
			idx = len(tasks)
			groups[interval] = idx
			task := core.ScheduleTask{Driver: config.Name, ID: config.Name + "_" + interval.String(), Interval: interval}
			if interval <= core.DefaultHighPriorityInterval {
				task.Priority = 1
			}
			tasks = append(tasks, task)
		}
		addTaskTag(&tasks[idx], tag)
	}
	for interval, tags := range raised {
		slog.Warn("collection interval raised to the driver minimum", "driver", config.Name,
			"interval", interval.String(), "min_interval", floor.String(), "tags", tags)
	}
	return tasks
}

func addTaskTag(task *core.ScheduleTask, tag *core.TagConfig) {
	task.Tags = append(task.Tags, tag.Name)
	if tag.DeadBand > 0 {
		if task.DeadBands == nil {
			task.DeadBands = make(map[string]float64)
		}
		task.DeadBands[tag.Name] = tag.DeadBand
	}
	if tag.EnforceInterval != "" {
		if d, err := time.ParseDuration(tag.EnforceInterval); err == nil && d > 0 {
			if task.EnforceIntervals == nil {
				task.EnforceIntervals = make(map[string]time.Duration)
			}
			task.EnforceIntervals[tag.Name] = d
		}
	}
	if tag.ReadTimeout != "" {
		if d, err := time.ParseDuration(tag.ReadTimeout); err == nil {
			task.ReadTimeout = max(task.ReadTimeout, d)
		}
	}
	if condition := tag.Triggers; condition != "" {
		// The reference names the condition, not its display group. Two
		// different conditions may even declare the same group label.
		if task.GroupGated == nil {
			task.GroupTrigger = make(map[string]string)
			task.GroupGated = make(map[string][]string)
		}
		task.GroupTrigger[condition] = condition
		task.GroupGated[condition] = append(task.GroupGated[condition], tag.Name)
	}
}
