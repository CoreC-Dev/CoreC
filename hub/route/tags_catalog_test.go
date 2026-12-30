package route

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"

	"github.com/CoreC-Dev/CoreC/core"
)

func catalogConfig() *core.Config {
	return &core.Config{
		Drivers: []core.DriverConfig{
			{
				Name: "plc1",
				Type: "modbus",
				Tags: []core.TagConfig{
					{Name: "temp", Address: "40001", Type: "float32", Interval: "1s"},
					{Name: "press", Address: "40002", Type: "float32", Protect: "read-only"},
				},
			},
			{
				Name: "plc2",
				Type: "opcua",
				Tags: []core.TagConfig{
					{Name: "level", Address: "ns=2;s=Level", Type: "float64", Group: "tank"},
				},
			},
		},
	}
}

func catalogServer(t *testing.T, cfg *core.Config) *httptest.Server {
	t.Helper()
	GetConfigFunc = func() *core.Config { return cfg }
	t.Cleanup(func() { GetConfigFunc = nil })
	ts := httptest.NewServer(router(context.Background(), "secret-123", nil, 0, false, false))
	t.Cleanup(ts.Close)
	return ts
}

func getCatalog(t *testing.T, ts *httptest.Server, query url.Values) (out catalogResponse, status int) {
	t.Helper()
	path := "/tags/catalog"
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	var body string
	body, status = getAuthed(t, ts, path)
	if status == http.StatusOK {
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatalf("decode: %v (%s)", err, body)
		}
	}
	return out, status
}

func TestTagsCatalogListsConfiguredPoints(t *testing.T) {
	ts := catalogServer(t, catalogConfig())
	out, status := getCatalog(t, ts, nil)
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	if out.Total != 3 || len(out.Tags) != 3 {
		t.Fatalf("tags = %d total %d, want 3", len(out.Tags), out.Total)
	}
	if out.Tags[0].Driver != "plc1" || out.Tags[0].Name != "temp" {
		t.Errorf("first tag = %+v", out.Tags[0])
	}
	if out.Tags[1].Protect != "read-only" {
		t.Errorf("protect not carried: %+v", out.Tags[1])
	}
	if out.Tags[2].Group != "tank" {
		t.Errorf("group not carried: %+v", out.Tags[2])
	}
}

func TestTagsCatalogPaginates(t *testing.T) {
	ts := catalogServer(t, catalogConfig())
	first, status := getCatalog(t, ts, url.Values{"limit": {"2"}})
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	if len(first.Tags) != 2 || first.NextCursor != "2" || first.Total != 3 {
		t.Fatalf("first page = %+v", first)
	}

	second, status := getCatalog(t, ts, url.Values{"limit": {"2"}, "cursor": {first.NextCursor}})
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	if len(second.Tags) != 1 || second.NextCursor != "" {
		t.Fatalf("second page = %+v", second)
	}
	if second.Tags[0].Name != "level" {
		t.Errorf("second page tag = %+v", second.Tags[0])
	}
}

func TestTagsCatalogCursorAcrossDrivers(t *testing.T) {
	cfg := catalogConfig()
	cfg.Drivers = append(cfg.Drivers, core.DriverConfig{Name: "empty"}, core.DriverConfig{Name: "plc3", Tags: []core.TagConfig{{Name: "final"}}})
	ts := catalogServer(t, cfg)
	out, status := getCatalog(t, ts, url.Values{"cursor": {"1"}, "limit": {"2"}})
	if status != http.StatusOK || out.Total != 4 || len(out.Tags) != 2 || out.Tags[0].Name != "press" || out.Tags[1].Name != "level" || out.NextCursor != "3" {
		t.Fatal(status, out)
	}
	out, status = getCatalog(t, ts, url.Values{"cursor": {"3"}})
	if status != http.StatusOK || out.Total != 4 || len(out.Tags) != 1 || out.Tags[0].Name != "final" || out.NextCursor != "" {
		t.Fatal(status, out)
	}
	out, status = getCatalog(t, ts, url.Values{"cursor": {strconv.Itoa(int(^uint(0) >> 1))}})
	if status != http.StatusOK || out.Total != 4 || out.Tags == nil || len(out.Tags) != 0 || out.NextCursor != "" {
		t.Fatal(status, out)
	}
}

func TestTagsCatalogFiltersByDriver(t *testing.T) {
	ts := catalogServer(t, catalogConfig())
	out, status := getCatalog(t, ts, url.Values{"driver": {"plc2"}})
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	if len(out.Tags) != 1 || out.Tags[0].Driver != "plc2" {
		t.Fatalf("filtered = %+v", out.Tags)
	}

	empty, status := getCatalog(t, ts, url.Values{"driver": {"missing"}})
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	if len(empty.Tags) != 0 || empty.Total != 0 {
		t.Errorf("unknown driver = %+v", empty)
	}
}

func TestTagsCatalogRejectsBadParams(t *testing.T) {
	ts := catalogServer(t, catalogConfig())
	for _, query := range []url.Values{
		{"limit": {"0"}},
		{"limit": {"abc"}},
		{"cursor": {"-1"}},
		{"cursor": {"abc"}},
	} {
		_, status := getCatalog(t, ts, query)
		if status != http.StatusBadRequest {
			t.Errorf("%v: status = %d, want 400", query, status)
		}
	}
}

func TestTagsCatalogWithoutConfig(t *testing.T) {
	GetConfigFunc = nil
	t.Cleanup(func() { GetConfigFunc = nil })
	ts := httptest.NewServer(router(context.Background(), "secret-123", nil, 0, false, false))
	defer ts.Close()

	_, status := getCatalog(t, ts, nil)
	if status != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", status)
	}
}
