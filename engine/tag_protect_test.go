package engine

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/CoreC-Dev/CoreC/core"
)

// registerTaggedDriver installs a recording driver plus the driverConfigs
// snapshot the write-protection guard consults. Tests drive WriteTag /
// executeWriteWithRetry directly, so no full Start() is needed.
func registerTaggedDriver(e *CoreCEngine, name string, tags []core.TagConfig) *recordingDriver {
	d := newRecordingDriver(name)
	e.driverReg.installDriver(d, core.DriverConfig{Name: name, Type: "mock", Tags: tags})
	return d
}

func TestTagIndexMatchesScanAcrossInstallations(t *testing.T) {
	e := newTestEngine(t)
	for _, tags := range [][]core.TagConfig{
		{{Name: "ro", Protect: "read-only"}, {Name: "rw", Group: "g"}, {Name: "dup", Group: "first"}, {Name: "dup", Group: "second"}, {Name: "dup"}, {Name: "x", Protect: "invalid"}},
		{{Name: "rw", Protect: "read-only"}, {Name: "ro", Protect: "write-only"}},
	} {
		registerTaggedDriver(e, "d", tags)
		idx := e.driverReg.tagIndexes["d"]
		for _, name := range []string{"ro", "rw", "dup", "x", "dynamic"} {
			want, wantErr := writableTag(tags, name)
			got, gotErr := idx.writable(name)
			if !reflect.DeepEqual(want, got) || fmt.Sprint(wantErr) != fmt.Sprint(gotErr) {
				t.Fatalf("%s: got %v %v; want %v %v", name, got, gotErr, want, wantErr)
			}
		}
		if len(tags) > 2 && (idx.group("dup") != "second" || idx.group("rw") != "g") {
			t.Fatal("group projection changed")
		}
		if len(tags) == 2 && idx.group("rw") != "" {
			t.Fatal("group leaked across revisions")
		}
	}
}

func TestWriteProtectionFollowsInstalledRevisionNotCallerDraft(t *testing.T) {
	e := newTestEngine(t)
	tags := []core.TagConfig{{Name: "setpoint", Protect: "read-only", Type: "float32"}, {Name: "other", Type: "float32"}}
	d := registerTaggedDriver(e, "plc", tags)
	cmd := core.WriteCommand{Driver: "plc", Tag: "setpoint", Type: core.TypeFloat32, Value: 1.0}
	tags[0], tags[1] = tags[1], tags[0]
	tags[1].Protect = "read-write"
	if _, err := e.WriteTag(t.Context(), cmd); err == nil || !strings.Contains(err.Error(), "read-only") || len(d.GetWritten()) != 0 {
		t.Fatalf("draft changed installed permissions: %v", err)
	}
	d = registerTaggedDriver(e, "plc", tags)
	if res, err := e.WriteTag(t.Context(), cmd); err != nil || !res.Success || len(d.GetWritten()) != 1 {
		t.Fatalf("new installation did not apply: %+v, %v", res, err)
	}
}

// TestWriteProtectReadOnlyRejectsSingleWrite: a read-only tag must be
// rejected before the driver sees the command, and the rejection must be
// auditable and carry the reason.
func TestWriteProtectReadOnlyRejectsSingleWrite(t *testing.T) {
	e := newTestEngine(t)
	d := registerTaggedDriver(e, "plc", []core.TagConfig{
		{Name: "setpoint", Address: "40010", Type: "float32", Protect: "read-only"},
		{Name: "writable", Address: "40011", Type: "float32"},
	})

	_, err := e.WriteTag(context.Background(), core.WriteCommand{Driver: "plc", Tag: "setpoint", Value: 1.0, Type: core.TypeFloat32})
	if err == nil {
		t.Fatal("expected write to a read-only tag to be rejected")
	}
	if !strings.Contains(err.Error(), "read-only") || !strings.Contains(err.Error(), "setpoint") {
		t.Errorf("error should name the tag and the protection, got %q", err.Error())
	}
	if got := len(d.GetWritten()); got != 0 {
		t.Errorf("driver must not receive the write, got %d command(s)", got)
	}

	// The rejection is recorded in the write audit history.
	hist := e.WriteHistory()
	if len(hist) != 1 || hist[0].Success {
		t.Fatalf("expected one failed audit entry, got %+v", hist)
	}
	if !strings.Contains(hist[0].Error, "read-only") {
		t.Errorf("audit entry should carry the reason, got %q", hist[0].Error)
	}

	// A tag without protection still writes normally (no behaviour change).
	if _, err := e.WriteTag(context.Background(), core.WriteCommand{Driver: "plc", Tag: "writable", Value: 1.0, Type: core.TypeFloat32}); err != nil {
		t.Fatalf("unprotected tag must remain writable: %v", err)
	}
	if got := len(d.GetWritten()); got != 1 {
		t.Errorf("expected the unprotected write to reach the driver, got %d", got)
	}
}

// TestWriteProtectReadOnlyStopsCommandPath: the MQTT command path funnels
// through WriteTag too and must dead-letter immediately (no retries) —
// retrying a configuration-level rejection can never succeed.
func TestWriteProtectReadOnlyStopsCommandPath(t *testing.T) {
	e := newTestEngine(t)
	d := registerTaggedDriver(e, "plc", []core.TagConfig{
		{Name: "setpoint", Address: "40010", Type: "float32", Protect: "read-only"},
	})

	e.writes.executeWriteWithRetry(core.WriteCommand{Driver: "plc", Tag: "setpoint", Value: 1.0, Type: core.TypeFloat32})

	if got := len(d.GetWritten()); got != 0 {
		t.Errorf("driver must not receive the command, got %d", got)
	}
	dl := e.writes.DeadLetterEntries()
	if len(dl) != 1 {
		t.Fatalf("expected the rejected command in the dead-letter queue, got %d entries", len(dl))
	}
	if !strings.Contains(dl[0].Error, "read-only") {
		t.Errorf("dead letter should carry the reason, got %q", dl[0].Error)
	}
	if dl[0].Attempts != 1 {
		t.Errorf("config-level rejection must not retry: attempts = %d, want 1", dl[0].Attempts)
	}
}

// TestWriteProtectWriteOnlyNotScheduled: write-only tags accept writes but
// must never be collected.
func TestWriteProtectWriteOnlyNotScheduled(t *testing.T) {
	e := newTestEngine(t)
	tags := []core.TagConfig{
		{Name: "readable", Address: "40001", Type: "float32", Interval: "1s"},
		{Name: "cmd_only", Address: "40002", Type: "float32", Interval: "1s", Protect: "write-only"},
	}
	d := registerTaggedDriver(e, "plc", tags)
	// AddTask launches the task goroutine immediately, so the callbacks must be
	// non-nil no-ops and the scheduler must be stopped on cleanup (goleak).
	e.lifecycle.scheduler = NewScheduler(
		func(context.Context, string, []string) ([]core.TagValue, error) { return nil, nil },
		func(string, []core.TagValue, *triggerPlan, int) {},
		0,
	)
	t.Cleanup(func() { _ = e.lifecycle.scheduler.Stop() })

	e.driverReg.scheduleDriverTags(e.driverReg.driverConfigs["plc"])

	s := e.lifecycle.scheduler
	s.mu.RLock()
	schedTasks := make([]*taskRunner, 0, len(s.tasks))
	for _, r := range s.tasks {
		schedTasks = append(schedTasks, r)
	}
	s.mu.RUnlock()

	if len(schedTasks) != 1 {
		t.Fatalf("expected one schedule task (readable only), got %d", len(schedTasks))
	}
	for _, runner := range schedTasks {
		for _, tag := range runner.task.Tags {
			if tag == "cmd_only" {
				t.Errorf("write-only tag must not be scheduled, task tags = %v", runner.task.Tags)
			}
		}
		if len(runner.task.Tags) != 1 || runner.task.Tags[0] != "readable" {
			t.Errorf("expected the readable tag only, got %v", runner.task.Tags)
		}
	}

	// The write path still accepts the write-only tag.
	if _, err := e.WriteTag(context.Background(), core.WriteCommand{Driver: "plc", Tag: "cmd_only", Value: 1.0, Type: core.TypeFloat32}); err != nil {
		t.Fatalf("write-only tag must accept writes: %v", err)
	}
	if got := len(d.GetWritten()); got != 1 {
		t.Errorf("expected the write to reach the driver, got %d", got)
	}
}

// TestTagWriteProtectionReason unit-tests the reason helper, including the
// two cases that must stay permissive: absent tag (left to the driver's
// "tag not found") and explicit read-write.
func TestTagWriteProtectionReason(t *testing.T) {
	tags := []core.TagConfig{
		{Name: "ro", Protect: "read-only"},
		{Name: "rw", Protect: "read-write"},
		{Name: "plain"},
		{Name: "wo", Protect: "write-only"},
	}
	for _, tc := range []struct {
		tag  string
		want string
	}{
		{"ro", "read-only"},
		{"rw", ""},
		{"plain", ""},
		{"wo", ""},     // write-only is about reads, not writes
		{"absent", ""}, // unknown tag keeps the driver's own error
	} {
		_, err := writableTag(tags, tc.tag)
		got := ""
		if err != nil {
			got = err.Error()
		}
		if tc.want == "" {
			if got != "" {
				t.Errorf("%s: expected no rejection, got %q", tc.tag, got)
			}
			continue
		}
		if !strings.Contains(got, tc.want) {
			t.Errorf("%s: expected reason containing %q, got %q", tc.tag, tc.want, got)
		}
	}
}

// TestWriteProtectAbsentConfigSnapshot: when the engine has no driverConfigs
// entry (e.g. a driver registered without a config snapshot), the guard
// allows the write through.
func TestWriteProtectAbsentConfigSnapshot(t *testing.T) {
	e := newTestEngine(t)
	d := newRecordingDriver("bare")
	e.driverReg.drivers["bare"] = d // deliberately no driverConfigs entry

	if _, err := e.WriteTag(context.Background(), core.WriteCommand{Driver: "bare", Tag: "any", Value: 1.0, Type: core.TypeFloat32}); err != nil {
		t.Fatalf("write without a config snapshot must not be rejected: %v", err)
	}
	if got := len(d.GetWritten()); got != 1 {
		t.Errorf("expected the write to reach the driver, got %d", got)
	}
}
