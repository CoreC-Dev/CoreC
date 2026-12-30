package route

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"strings"

	"github.com/CoreC-Dev/CoreC/core"
)

// Each object has one exact spelling per key. Validate tokens before decoding
// into structs: the ordinary telemetry decoder permits fallback conversions.
func previewObject(raw []byte, fields map[string]any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return fmt.Errorf("expected an object")
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return err
		}
		name := key.(string)
		dst := fields[name]
		if dst == nil {
			return fmt.Errorf("unknown or duplicate preview field %q", name)
		}
		var v json.RawMessage
		if err = d.Decode(&v); err != nil {
			return err
		}
		if string(v) == "null" && name != "value" {
			return fmt.Errorf("null %s", name)
		}
		if err = json.Unmarshal(v, dst); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		fields[name] = nil
	}
	_, err := d.Token()
	return err
}

func decodePreview(r *http.Request, match *string, key string, payload any) error {
	raw, err := io.ReadAll(limitedBody(r).Body)
	if err != nil || !core.ValidJSONText(raw) {
		return fmt.Errorf("expected one valid JSON request")
	}
	if err = previewObject(raw, map[string]any{"match": match, key: payload}); err != nil {
		return err
	}
	if strings.TrimSpace(*match) == "" {
		return fmt.Errorf("match is required")
	}
	return nil
}

func (c *previewBatchCase) UnmarshalJSON(raw []byte) error {
	fields := map[string]any{"point": &c.Point, "expected": &c.Expected}
	if err := previewObject(raw, fields); err != nil {
		return err
	}
	if fields["point"] != nil {
		return fmt.Errorf("case point required")
	}
	return nil
}

type previewPoint core.DataPoint

var previewTime = regexp.MustCompile(`^\d{4}-\d\d-\d\dT([01]\d|2[0-3]):[0-5]\d:[0-5]\d(\.\d{1,9})?(Z|[+-]([01]\d|2[0-3]):[0-5]\d)$`)

func (p *previewPoint) UnmarshalJSON(raw []byte) error {
	var value, metadata json.RawMessage
	var timestamp string
	fields := map[string]any{"driver": &p.Driver, "tag": &p.Tag, "device": &p.Device, "group": &p.Group, "quality": &p.Quality, "timestamp": &timestamp, "is_stale": &p.IsStale, "metadata": &metadata, "type": &p.Type, "value": &value}
	if err := previewObject(raw, fields); err != nil {
		return err
	}
	if p.Quality < core.QualityGood || p.Quality > core.QualityUncertain {
		return fmt.Errorf("invalid quality")
	}
	if fields["timestamp"] == nil {
		if !previewTime.MatchString(timestamp) {
			return fmt.Errorf("expected RFC3339 timestamp")
		}
		if err := p.Timestamp.UnmarshalText([]byte(timestamp)); err != nil {
			return err
		}
	}
	if metadata != nil {
		var entries map[string]*string
		if err := json.Unmarshal(metadata, &entries); err != nil {
			return err
		}
		values := make(map[string]any, len(entries))
		p.Metadata = make(map[string]string, len(entries))
		for k, v := range entries {
			if v == nil {
				return fmt.Errorf("invalid metadata")
			}
			values[k] = v
			p.Metadata[k] = *v
		}
		if err := previewObject(metadata, values); err != nil {
			return err
		}
	}
	return p.decodeValue(value, fields["type"] == nil)
}

func (p *previewPoint) decodeValue(value json.RawMessage, typed bool) error {
	if string(value) == "null" && p.Quality == core.QualityBad {
		return nil
	}
	if typed {
		v, err := p.Type.DecodeJSONValue(value)
		p.Value = v
		return err
	}
	if len(value) == 0 {
		return nil
	}
	if value[0] == '"' || value[0] == 't' || value[0] == 'f' {
		return json.Unmarshal(value, &p.Value)
	}
	v, err := core.TypeFloat64.DecodeJSONValue(value)
	if err != nil || math.Abs(v.(float64)) >= 1<<53 {
		return fmt.Errorf("expected a scalar or an explicit type for a large integer")
	}
	p.Value = v
	return nil
}
