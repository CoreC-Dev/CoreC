package opcua

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/CoreC-Dev/CoreC/core"
	"github.com/gopcua/opcua"
	"github.com/gopcua/opcua/ua"
)

func TestOPCUAReadPlannedSlots(t *testing.T) {
	cfg := chunkReadConfig("slots")
	cfg.Tags[1].Address = cfg.Tags[0].Address
	cfg.Tags[1].Scale, cfg.Tags[1].Offset = 2, 1
	d := initConnectedOPCUA(t, cfg)
	names := []string{"t2", "missing", "t1", "t3", "t2", "t5"}
	var requests [][]string
	nodeBytes := 0
	values, err := d.read(t.Context(), names, func(_ *opcua.Client, _ context.Context, req *ua.ReadRequest) (*ua.ReadResponse, error) {
		if req.TimestampsToReturn != ua.TimestampsToReturnBoth {
			t.Fatal("timestamp request changed")
		}
		encoded, err := ua.Encode(req.NodesToRead)
		if err != nil {
			t.Fatal(err)
		}
		nodeBytes += len(encoded)
		var ids []string
		for _, n := range req.NodesToRead {
			if n.AttributeID != ua.AttributeIDValue || n.NodeID.Namespace() != 2 {
				t.Fatalf("unexpected descriptor: %+v", n)
			}
			ids = append(ids, n.NodeID.StringID())
		}
		requests = append(requests, ids)
		data := [][]*ua.DataValue{
			{{Value: ua.MustVariant(3.0)}, {Value: ua.MustVariant(4.0)}},
			{{Status: ua.StatusBadNodeIDUnknown, Value: ua.MustVariant(99.0)}, {Value: ua.MustVariant(5.0)}},
			{{Status: ua.StatusOK}},
		}
		return &ua.ReadResponse{Results: data[len(requests)-1]}, nil
	})
	if err != nil || len(values) != 5 || d.ReadCount() != 5 || d.ErrorCount() != 0 {
		t.Fatalf("values=%+v err=%v status=%+v", values, err, d.Status())
	}
	want := [][]string{{"Node1", "Node1"}, {"Node3", "Node1"}, {"Node5"}}
	if !slices.EqualFunc(requests, want, slices.Equal[[]string]) {
		t.Fatalf("requests: %v", requests)
	}
	// Five string NodeIDs in three arrays, excluding service and transport headers.
	if nodeBytes != 5*26+3*4 {
		t.Fatalf("encoded NodesToRead: %d bytes", nodeBytes)
	}
	checkPlannedValues(t, values, d.Status())
}

func checkPlannedValues(t *testing.T, values []core.TagValue, status core.DriverStatus) {
	t.Helper()
	for i, name := range []string{"t2", "t1", "t3", "t2", "t5"} {
		v := values[i]
		if v.Tag != name || !v.Timestamp.Equal(status.LastRead) {
			t.Fatalf("slot %d: %+v", i, v)
		}
		if i == 2 || i == 4 {
			if v.Quality != core.QualityBad || v.Error == nil || v.Value != nil {
				t.Fatalf("bad slot %d: %+v", i, v)
			}
		} else if v.Quality != core.QualityGood || v.Value != []float64{7, 4, 0, 11, 0}[i] {
			t.Fatalf("good slot %d: %+v", i, v)
		}
	}
}

func TestOPCUAReadPlanLaterFailure(t *testing.T) {
	good := &ua.DataValue{Value: ua.MustVariant(1.0)}
	for _, tc := range []struct {
		name string
		resp *ua.ReadResponse
		err  error
	}{
		{"service", nil, errors.New("service rejected")},
		{"bad service status", &ua.ReadResponse{ResponseHeader: &ua.ResponseHeader{ServiceResult: ua.StatusBadTooManyOperations}, Results: []*ua.DataValue{good, good}}, nil},
		{"nil", nil, nil},
		{"short", &ua.ReadResponse{Results: []*ua.DataValue{good}}, nil},
		{"extra", &ua.ReadResponse{Results: []*ua.DataValue{good, good, good}}, nil},
		{"nil entry", &ua.ReadResponse{Results: []*ua.DataValue{good, nil}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := initConnectedOPCUA(t, chunkReadConfig("later"))
			calls := 0
			got, err := d.read(t.Context(), chunkReadTags, func(_ *opcua.Client, _ context.Context, _ *ua.ReadRequest) (*ua.ReadResponse, error) {
				calls++
				if calls == 1 {
					return &ua.ReadResponse{Results: []*ua.DataValue{good, good}}, nil
				}
				return tc.resp, tc.err
			})
			s := d.Status()
			if got != nil || err == nil || calls != 2 || s.ErrorCount != 1 || s.ReadCount != 0 || !s.LastRead.IsZero() || s.LastError == "" {
				t.Fatalf("values=%v err=%v calls=%d status=%+v", got, err, calls, s)
			}
		})
	}
}

func TestOPCUAReadPlanIdentity(t *testing.T) {
	cfg := chunkReadConfig("identity")
	cfg.Settings["mode"], cfg.Settings["username"] = "subscription", "first-user"
	d := initConnectedOPCUA(t, cfg)
	names := []string{"t2", "t1", "t2"}
	first := d.plan(names, 2)
	if first != d.plan(slices.Clone(names), 2) {
		t.Fatal("equal layout was not reused")
	}
	names[0] = "t3"
	if next := d.plan(names, 2); next == first || next.tags[0].name != "t3" || first.tags[0].name != "t2" {
		t.Fatal("caller slice reused or request order ignored")
	}
	if next := d.plan(names, 1); len(next.chunks) != 3 {
		t.Fatal("chunk size ignored")
	}
	before := d.last.Load()
	d.plan([]string{"missing"}, 1)
	d.plan([]string{"t2", "t2", "t2", "t2", "t2", "t2"}, 1)
	if d.last.Load() != before {
		t.Fatal("unresolved or oversized request retained")
	}
	cfg.Settings = map[string]any{"endpoint": "opc.tcp://second:4840"}
	cfg.Tags = []core.TagConfig{{Name: "t2", Address: "ns=9;s=replaced", Type: "uint16", Offset: 10}}
	if err := d.Init(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	if d.subMode || d.username != "" {
		t.Fatal("retained mode or credentials across endpoints")
	}
	p := d.plan([]string{"t2"}, 1)
	if len(d.tags) != 1 || p.tags[0].dt != core.TypeUint16 || p.tags[0].offset != 10 || p.chunks[0][0].NodeID.Namespace() != 9 {
		t.Fatalf("stale configuration: %+v", p)
	}
}

func TestOPCUAReadPlanConcurrentPolls(t *testing.T) {
	d := initConnectedOPCUA(t, chunkReadConfig("concurrent"))
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			names := []string{fmt.Sprintf("t%d", 1+i%5), "t1"}
			values, err := d.read(t.Context(), names, func(_ *opcua.Client, _ context.Context, req *ua.ReadRequest) (*ua.ReadResponse, error) {
				if req.NodesToRead[0].NodeID.StringID() != "Node"+names[0][1:] {
					t.Error("wrong request identity")
				}
				v := &ua.DataValue{Value: ua.MustVariant(float64(i))}
				return &ua.ReadResponse{Results: []*ua.DataValue{v, v}}, nil
			})
			if err != nil || len(values) != 2 || values[0].Tag != names[0] || values[0].Value != float64(i) {
				t.Errorf("values=%+v err=%v", values, err)
			}
		})
	}
	wg.Wait()
}

func TestOPCUAReadPlanCanceledBetweenChunks(t *testing.T) {
	for _, names := range [][]string{chunkReadTags, chunkReadTags[:2]} {
		d := initConnectedOPCUA(t, chunkReadConfig("cancel"))
		ctx, cancel := context.WithCancel(t.Context())
		calls := 0
		values, err := d.read(ctx, names, func(_ *opcua.Client, _ context.Context, _ *ua.ReadRequest) (*ua.ReadResponse, error) {
			calls++
			cancel()
			v := &ua.DataValue{Value: ua.MustVariant(1.0)}
			return &ua.ReadResponse{Results: []*ua.DataValue{v, v}}, nil
		})
		cancel()
		if calls != 1 || !errors.Is(err, context.Canceled) || values != nil || d.ReadCount() != 0 || !d.Status().LastRead.IsZero() {
			t.Fatalf("calls=%d values=%v err=%v", calls, values, err)
		}
	}
}

func TestOPCUAReadPlanClientChanged(t *testing.T) {
	d := initConnectedOPCUA(t, chunkReadConfig("old"))
	fresh := initConnectedOPCUA(t, chunkReadConfig("new"))
	calls := 0
	got, err := d.read(t.Context(), chunkReadTags, func(_ *opcua.Client, _ context.Context, _ *ua.ReadRequest) (*ua.ReadResponse, error) {
		calls++
		d.Lock()
		d.client = fresh.client
		d.Unlock()
		v := &ua.DataValue{Value: ua.MustVariant(1.0)}
		return &ua.ReadResponse{Results: []*ua.DataValue{v, v}}, nil
	})
	if err == nil || got != nil || calls != 1 || d.ReadCount() != 0 || !d.Status().LastRead.IsZero() {
		t.Fatalf("calls=%d got=%+v err=%v status=%+v", calls, got, err, d.Status())
	}
}
