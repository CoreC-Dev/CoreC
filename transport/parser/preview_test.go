package parser

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/CoreC-Dev/CoreC/core"
)

func TestPreviewIngestMatchesTransportParser(t *testing.T) {
	tests := []struct {
		name     string
		settings map[string]any
		payload  string
		topic    string
	}{
		{
			name:    "default exact integer",
			payload: `{"driver":"upstream","tag":"counter","value":9007199254740993,"type":"int64","timestamp":"2026-01-01T00:00:00Z"}`,
		},
		{
			name: "jsonpath topic and timestamp",
			settings: map[string]any{
				"type": "jsonpath", "driver": "gateway", "tag": "{{ .topic }}",
				"value": "{{ .payload.value }}", "data-type": "uint64",
				"timestamp": "{{ .payload.ts }}", "timestamp-format": "unixmilli",
			},
			payload: `{"value":18446744073709551615,"ts":1700000000000}`,
			topic:   "plant/counter",
		},
		{
			name:     "raw topic tag",
			settings: map[string]any{"type": "raw", "driver": "gateway", "data-type": "int64", "tag-from-topic": 2},
			payload:  "9007199254740993",
			topic:    "plant/counter",
		},
		{
			name:     "raw retains runtime conversion semantics",
			settings: map[string]any{"type": "raw", "data-type": "float64"},
			payload:  "not a number",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before, err := json.Marshal(tt.settings)
			if err != nil {
				t.Fatal(err)
			}
			p, err := New(map[string]any{"parser": tt.settings})
			if err != nil {
				t.Fatal(err)
			}
			want, err := p.Parse([]byte(tt.payload), tt.topic)
			if err != nil {
				t.Fatal(err)
			}
			got, err := (Previewer{}).PreviewIngest(tt.settings, []byte(tt.payload), tt.topic)
			if err != nil {
				t.Fatal(err)
			}
			if got.Timestamp.IsZero() {
				t.Fatal("preview did not fill timestamp")
			}
			// Raw parsers supply the current clock on each independent parse.
			if tt.settings["type"] == "raw" {
				want.Timestamp = got.Timestamp
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("preview = %#v, transport parser = %#v", got, want)
			}
			after, err := json.Marshal(tt.settings)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("preview mutated settings: before %s, after %s, err %v", before, after, err)
			}
		})
	}
}

func TestPreviewIngestPreservesExactValues(t *testing.T) {
	point, err := (Previewer{}).PreviewIngest(map[string]any{
		"type": "jsonpath", "value": "{{ .payload.value }}", "data-type": "uint64",
	}, []byte(`{"value":18446744073709551615}`), "")
	if err != nil {
		t.Fatal(err)
	}
	if value, ok := point.Value.(uint64); !ok || value != ^uint64(0) || point.Type != core.TypeUint64 {
		t.Fatalf("point = %#v; exact uint64 value lost", point)
	}
}

func TestPreviewIngestParserErrors(t *testing.T) {
	for _, tt := range []struct {
		name     string
		settings map[string]any
		payload  string
		want     string
	}{
		{"unknown parser", map[string]any{"type": "not-a-parser"}, "sample", "unknown type"},
		{"invalid default payload", nil, "not JSON", "default parser"},
		{"invalid jsonpath payload", map[string]any{"type": "jsonpath"}, "not JSON", "invalid JSON"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := (Previewer{}).PreviewIngest(tt.settings, []byte(tt.payload), "")
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
		})
	}
}
