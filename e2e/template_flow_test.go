package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/CoreC-Dev/CoreC/config"
	"github.com/CoreC-Dev/CoreC/core"
	"github.com/CoreC-Dev/CoreC/engine"
	"github.com/goccy/go-yaml"
)

// TestDashboardTemplateFlows receives the Dashboard's presets and generated
// editor sample as a JSON array of {id, yaml}. The Go suite alone has no
// dependency on a Dashboard checkout or its build tools.
func TestDashboardTemplateFlows(t *testing.T) {
	raw, ok := os.LookupEnv("COREC_DASHBOARD_TEMPLATES")
	if !ok {
		t.Skip("run via Dashboard scripts/ux/check.mjs to supply template YAML")
	}
	var inputs []struct{ ID, YAML string }
	if err := json.Unmarshal([]byte(raw), &inputs); err != nil {
		t.Fatal(err)
	}
	// Count attempts at the actual transport boundary, not just rule hits.
	// Only totalizer fails: flow_rate must not be retried or mirrored.
	want := map[string]map[templateAttempt]int{
		"modbus-mqtt": {
			{"cloud-mqtt", "plc-modbus", "temperature", "", float32(21.5)}: 1,
			{"cloud-mqtt", "plc-modbus", "pressure", "", float32(4.5)}:     1,
			{"cloud-mqtt", "plc-modbus", "motor_status", "", true}:         1,
		},
		"opcua-http": {
			{"http-api", "opcua-server", "production_count", "", int32(42)}: 1,
			{"http-api", "opcua-server", "temperature", "", 21.5}:           1,
		},
		"s7-mqtt-transform": {
			{"cloud-mqtt", "plc-s7", "temp_fahrenheit", "", 77.0}:      1,
			{"cloud-mqtt", "plc-s7", "pressure_bar", "", float32(2.5)}: 1,
		},
		"relay-node": {
			{"cloud-mqtt", "upstream", "speed", "line-1", 1200.0}:   1,
			{"http-archive", "upstream", "speed", "line-1", 1200.0}: 1,
		},
		"mqtt-http-batch": {
			{"cloud-mqtt", "modbus-rtu", "flow_rate", "", float32(8.5)}:  1,
			{"cloud-mqtt", "modbus-rtu", "totalizer", "", float32(200)}:  4,
			{"http-backup", "modbus-rtu", "totalizer", "", float32(200)}: 1,
		},
		"sample": {
			{"cloud-mqtt", "plc-modbus", "temperature", "sensors", float32(21.5)}: 1,
		},
		"blank": {},
	}
	configs := make(map[string]*core.Config, len(inputs))
	for _, input := range inputs {
		if want[input.ID] == nil || configs[input.ID] != nil {
			t.Fatalf("unexpected or duplicate template %q", input.ID)
		}
		configs[input.ID] = parseTemplate(t, input.ID, input.YAML)
	}
	core.RegisterDriver("template-source", newTemplateSource)
	core.RegisterTransport("template-recorder", func(c core.TransportConfig) (core.Transport, error) {
		r, ok := c.Settings["recorder"].(*templateRecorder)
		if !ok {
			return nil, errors.New("missing local recorder")
		}
		return r, nil
	})
	for id, attempts := range want {
		t.Run(id, func(t *testing.T) {
			cfg := configs[id]
			if cfg == nil {
				t.Fatalf("missing template %q", id)
			}
			if id == "blank" {
				if len(cfg.Drivers)+len(cfg.Transports)+len(cfg.Rules)+len(cfg.RuleGroups) != 0 {
					t.Fatal("blank template must have no inputs, outputs or routes")
				}
				return
			}
			synctest.Test(t, func(t *testing.T) { checkTemplateFlow(t, id, cfg, attempts) })
		})
	}
}

func parseTemplate(t *testing.T, id, text string) *core.Config {
	t.Helper()
	// Parse expands environment variables and loads external tag files. Only
	// allow self-contained presets before invoking the normal plugin validators.
	var inline core.Config
	if strings.TrimSpace(text) == "" || strings.Contains(text, "${") || yaml.Unmarshal([]byte(text), &inline) != nil || len(inline.RuleProviders) != 0 {
		t.Fatalf("%s: expected self-contained template YAML", id)
	}
	for i := range inline.Drivers {
		if inline.Drivers[i].TagsFile != "" {
			t.Fatalf("%s: external tag files are not allowed in templates", id)
		}
	}
	cfg, err := config.Parse([]byte(text))
	if err != nil {
		t.Fatalf("%s: %v", id, err)
	}
	return cfg
}

type templateAttempt struct {
	target, driver, tag, group string
	value                      any
}

func checkTemplateFlow(t *testing.T, id string, cfg *core.Config, want map[templateAttempt]int) {
	// Never start the authored config. Keep only the rule graph, tag schedule
	// and delivery policy; no endpoints, discovery, credentials or disk stores.
	local := &core.Config{Rules: cfg.Rules, RuleGroups: cfg.RuleGroups}
	local.Global.Engine.Workers = 1
	for i := range cfg.Drivers {
		d := &cfg.Drivers[i]
		local.Drivers = append(local.Drivers, core.DriverConfig{Name: d.Name, Type: "template-source", Tags: d.Tags})
	}
	out := make(chan templateAttempt, 32)
	var inbound chan core.DataPoint
	for _, tr := range cfg.Transports {
		r := &templateRecorder{name: tr.Name, out: out}
		if tr.Name == "inbound-mqtt" && tr.Type == "mqtt" && tr.Settings["data-topic"] == "corec/data/#" {
			inbound = make(chan core.DataPoint, 1)
			r.in = inbound
		}
		local.Transports = append(local.Transports, core.TransportConfig{
			Name: tr.Name, Type: "template-recorder", Settings: map[string]any{"recorder": r},
			BatchSize: tr.BatchSize, FlushInterval: tr.FlushInterval, RetryCount: tr.RetryCount, Fallback: tr.Fallback,
		})
	}
	eng := engine.New()
	if err := eng.Start(t.Context(), local); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := eng.Stop(); err != nil {
			t.Error(err)
		}
		if len(out) != 0 {
			t.Errorf("extra delivery attempt: %+v", <-out)
		}
	}()
	if inbound != nil {
		inbound <- core.DataPoint{Driver: "upstream", Tag: "speed", Group: "line-1", Value: 1200.0,
			Type: core.TypeFloat64, Quality: core.QualityGood, Timestamp: time.Now()}
	}
	// The scheduler, flush intervals and retry backoff run on synctest's
	// virtual clock. Stop also flushes partial batches, exposing extra sends.
	deadline := time.After(time.Minute)
	for len(want) != 0 {
		select {
		case attempt := <-out:
			if want[attempt] == 0 {
				t.Fatalf("unexpected delivery attempt: %+v", attempt)
			}
			want[attempt]--
			if want[attempt] == 0 {
				delete(want, attempt)
			}
		case <-deadline:
			t.Fatalf("missing delivery attempts: %+v", want)
		}
	}
	synctest.Wait()
	if id == "mqtt-http-batch" {
		checkTemplateFallback(t, eng)
	}
}

func checkTemplateFallback(t *testing.T, eng core.Engine) {
	t.Helper()
	statuses := eng.ListTransports()
	for i := range statuses {
		if statuses[i].Name != "cloud-mqtt" {
			continue
		}
		d := statuses[i].Delivery
		if d == nil || d.Fallback != "http-backup" || d.Primary != 1 || d.FallbackAttempted != 1 || d.FallbackDelivered != 1 {
			t.Errorf("expected one primary and one fallback delivery, got %+v", d)
		}
		return
	}
	t.Fatal("missing cloud-mqtt route")
}

// Each scheduled tag produces at most one reading, even across batch retries.
type templateSource struct {
	name    string
	mu      sync.Mutex
	pending map[string]core.TagValue
}

func newTemplateSource(d core.DriverConfig) (core.Driver, error) {
	temperature := core.TagValue{Type: core.TypeFloat32, Value: float32(21.5)}
	if d.Name == "opcua-server" {
		temperature = core.TagValue{Type: core.TypeFloat64, Value: 21.5}
	}
	pending := map[string]core.TagValue{
		"temperature":      temperature,
		"pressure":         {Type: core.TypeFloat32, Value: float32(4.5)},
		"motor_status":     {Type: core.TypeBool, Value: true},
		"production_count": {Type: core.TypeInt32, Value: int32(42)},
		"temp_celsius":     {Type: core.TypeFloat32, Value: float32(25)},
		"pressure_bar":     {Type: core.TypeFloat32, Value: float32(2.5)},
		"flow_rate":        {Type: core.TypeFloat32, Value: float32(8.5)},
		"totalizer":        {Type: core.TypeFloat32, Value: float32(200)},
	}
	for i := range d.Tags {
		tag := &d.Tags[i]
		if v, ok := pending[tag.Name]; !ok || v.Type.String() != tag.Type {
			return nil, fmt.Errorf("missing illustrative %s input for %s.%s", tag.Type, d.Name, tag.Name)
		}
	}
	return &templateSource{name: d.Name, pending: pending}, nil
}

func (d *templateSource) Read(_ context.Context, tags []string) ([]core.TagValue, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var readings []core.TagValue
	for _, tag := range tags {
		if v, ok := d.pending[tag]; ok {
			delete(d.pending, tag)
			v.Tag, v.Quality, v.Timestamp = tag, core.QualityGood, time.Now()
			readings = append(readings, v)
		}
	}
	return readings, nil
}

func (d *templateSource) Name() string                                   { return d.name }
func (*templateSource) Type() string                                     { return "template-source" }
func (*templateSource) Init(context.Context, core.DriverConfig) error    { return nil }
func (*templateSource) Start(context.Context) error                      { return nil }
func (*templateSource) Stop() error                                      { return nil }
func (*templateSource) Restart(context.Context, core.DriverConfig) error { return nil }
func (*templateSource) Status() core.DriverStatus {
	return core.DriverStatus{State: core.StateConnected}
}
func (*templateSource) Capabilities() core.DriverCapabilities {
	return core.DriverCapabilities{CanRead: true}
}
func (*templateSource) Write(context.Context, []core.WriteCommand) ([]core.WriteResult, error) {
	return nil, errors.New("read-only template source")
}
func (*templateSource) Subscribe(context.Context, []string) (<-chan core.DataPoint, error) {
	return nil, core.ErrSubscribeNotSupported
}

type templateRecorder struct {
	name string
	in   chan core.DataPoint
	out  chan<- templateAttempt
}

func (r *templateRecorder) Name() string                                   { return r.name }
func (*templateRecorder) Type() string                                     { return "template-recorder" }
func (*templateRecorder) Init(context.Context, core.TransportConfig) error { return nil }
func (*templateRecorder) Start(context.Context) error                      { return nil }
func (*templateRecorder) Stop() error                                      { return nil }
func (r *templateRecorder) Status() core.TransportStatus {
	return core.TransportStatus{Name: r.name, State: core.StateConnected}
}
func (*templateRecorder) OnCommand() <-chan core.WriteCommand { return nil }
func (r *templateRecorder) OnData() <-chan core.DataPoint     { return r.in }
func (r *templateRecorder) Publish(ctx context.Context, p core.DataPoint) error {
	return r.PublishBatch(ctx, []core.DataPoint{p})
}
func (r *templateRecorder) PublishBatch(_ context.Context, points []core.DataPoint) error {
	var failed []int
	for i := range points {
		p := &points[i]
		r.out <- templateAttempt{r.name, p.Driver, p.Tag, p.Group, p.Value}
		if r.name == "cloud-mqtt" && p.Tag == "totalizer" {
			failed = append(failed, i)
		}
	}
	if len(failed) > 0 {
		return &core.BatchPublishError{Failed: failed, Err: errors.New("simulated MQTT outage")}
	}
	return nil
}
