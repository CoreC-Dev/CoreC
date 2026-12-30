package core

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// decodeValueByType reconstructs a DataPoint value from its
// raw JSON token using the declared DataType, restoring the exact Go type
// the driver originally produced: encoding/json decodes every JSON number
// into float64 when the target is `any`, silently rounding integers above
// ±2^53.
//
// Fallback rule: when the token does not match the declared type's
// expected JSON form, it decodes with the default `any` rules
// (numbers → float64).
func decodeValueByType(raw json.RawMessage, dt DataType) any {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	text := string(raw)
	switch dt {
	case TypeInt8, TypeInt16, TypeInt32, TypeInt64:
		return decodeSignedToken(text, dt)
	case TypeUint8, TypeUint16, TypeUint32, TypeUint64:
		return decodeUnsignedToken(text, dt)
	case TypeFloat32, TypeFloat64:
		return decodeFloatToken(text, dt)
	case TypeBool:
		return decodeBoolToken(text)
	case TypeString:
		return decodeStringToken(text)
	case TypeBytes:
		return decodeBytesToken(text)
	}
	return decodeDefaultAny([]byte(text))
}

// isNumberToken reports whether the raw JSON token is a number literal
// (digit or '-' lead), as opposed to a string, bool, null or object.
func isNumberToken(text string) bool {
	return text[0] == '-' || (text[0] >= '0' && text[0] <= '9')
}

// decodeSignedToken parses a number token exactly through ParseInt —
// never through float64 — and narrows to the declared width. Non-number
// or unparseable tokens fall back to the default `any` decode.
func decodeSignedToken(text string, dt DataType) any {
	if !isNumberToken(text) {
		return decodeDefaultAny([]byte(text))
	}
	v, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return decodeDefaultAny([]byte(text))
	}
	switch dt {
	case TypeInt8:
		return int8(v)
	case TypeInt16:
		return int16(v)
	case TypeInt32:
		return int32(v)
	default:
		return v
	}
}

// decodeUnsignedToken is decodeSignedToken for the unsigned widths.
func decodeUnsignedToken(text string, dt DataType) any {
	if !isNumberToken(text) {
		return decodeDefaultAny([]byte(text))
	}
	v, err := strconv.ParseUint(text, 10, 64)
	if err != nil {
		return decodeDefaultAny([]byte(text))
	}
	switch dt {
	case TypeUint8:
		return uint8(v)
	case TypeUint16:
		return uint16(v)
	case TypeUint32:
		return uint32(v)
	default:
		return v
	}
}

// decodeFloatToken parses a number token at the declared float width.
func decodeFloatToken(text string, dt DataType) any {
	if !isNumberToken(text) {
		return decodeDefaultAny([]byte(text))
	}
	if dt == TypeFloat32 {
		if v, err := strconv.ParseFloat(text, 32); err == nil {
			return float32(v)
		}
	} else if v, err := strconv.ParseFloat(text, 64); err == nil {
		return v
	}
	return decodeDefaultAny([]byte(text))
}

// decodeBoolToken accepts only the true/false literals.
func decodeBoolToken(text string) any {
	if text == "true" || text == "false" {
		return text == "true"
	}
	return decodeDefaultAny([]byte(text))
}

// decodeStringToken accepts only string tokens for TypeString.
func decodeStringToken(text string) any {
	if text != "" && text[0] == '"' {
		var s string
		if json.Unmarshal([]byte(text), &s) == nil {
			return s
		}
	}
	return decodeDefaultAny([]byte(text))
}

// decodeBytesToken accepts only base64 string tokens for TypeBytes, the
// form encoding/json produces when marshaling []byte.
func decodeBytesToken(text string) any {
	if text != "" && text[0] == '"' {
		var b []byte
		if json.Unmarshal([]byte(text), &b) == nil {
			return b
		}
	}
	return decodeDefaultAny([]byte(text))
}

// decodeDefaultAny is the plain `any` decode for token shapes that do
// not match the declared type.
func decodeDefaultAny(raw []byte) any {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	return v
}

// probeRawValue extracts the raw JSON token of the "value" field without
// interpreting it. The second pass only materializes the one key, so the
// cost is a single extra scan of the (small) payload document.
func probeRawValue(data []byte) json.RawMessage {
	var probe struct {
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return nil
	}
	return probe.Value
}

// UnmarshalJSON decodes a DataPoint and then rebuilds Value with the
// exact Go type its Type names, so numeric values survive the JSON
// round-trip bit-exactly (see decodeValueByType).
func (dp *DataPoint) UnmarshalJSON(data []byte) error {
	type dataPointFields DataPoint // alias: same fields, no inherited methods
	var fields dataPointFields
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	raw := probeRawValue(data)
	v := decodeValueByType(raw, fields.Type)
	*dp = DataPoint(fields)
	dp.Value = v
	return nil
}

// WriteCommand represents a command to write a value to a device.
type WriteCommand struct {
	Driver string   `json:"driver"`
	Device string   `json:"device"`
	Tag    string   `json:"tag"`
	Value  any      `json:"value"`
	Type   DataType `json:"type"`

	// Source is stamped after decoding, never trusted from the payload.
	// The HTTP handlers set "api" for POST /write and "api-batch" for each
	// POST /write/batch item. The transport command listener sets "command".
	Source string `json:"source,omitempty"`

	// Remote is set from r.RemoteAddr for single and batch HTTP writes.
	// It is not a trusted peer address on the transport command channel.
	Remote string `json:"remote,omitempty"`

	// Raw requests a raw-device-value write: the driver skips the inverse
	// of the read path's scale/offset transform and encodes the command
	// value as-is. By default (Raw=false) a write carrying the
	// engineering value is converted back to the raw representation so
	// reads and writes round-trip for scaled tags.
	// Use Raw=true for commissioning flows that speak the device's own
	// units. Omitted when false.
	Raw bool `json:"raw,omitempty"`

	// RequestID is an optional client correlation label, not an identity
	// or an idempotency key. Multiple attempts may share the same label.
	RequestID string `json:"request_id,omitempty"`

	// WriteRevision pins an approved write to one installed driver instance.
	WriteRevision string `json:"write_revision,omitempty"`
}

var writeRequestID = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

// ValidWriteRequestID checks a supplied client label, not its uniqueness.
func ValidWriteRequestID(id string) bool { return writeRequestID.MatchString(id) }

// UnmarshalJSON decodes into the declared width directly. Unlike telemetry,
// commands never fall back to a different type or a rounded float64.
func (cmd *WriteCommand) UnmarshalJSON(data []byte) error {
	var c WriteCommand
	var value json.RawMessage
	fields := map[string]any{
		"driver": &c.Driver, "device": &c.Device, "tag": &c.Tag,
		"type": &c.Type, "value": &value, "raw": &c.Raw, "request_id": &c.RequestID,
		"write_revision": &c.WriteRevision,
	}
	if err := decodeCommandFields(data, fields); err != nil {
		return err
	}
	if fields["type"] != nil {
		return fmt.Errorf(`"type" is required (one of: %s)`, validDataTypeNames())
	}
	if strings.TrimSpace(c.Driver) == "" || strings.TrimSpace(c.Tag) == "" {
		return fmt.Errorf("driver and tag are required")
	}
	if fields["write_revision"] == nil && !writeRequestID.MatchString(c.WriteRevision) {
		return fmt.Errorf("invalid write_revision")
	}
	if fields["request_id"] == nil && !ValidWriteRequestID(c.RequestID) {
		return fmt.Errorf("invalid request_id: expected 1-128 ASCII letters, digits or ._:-")
	}
	var err error
	c.Value, err = decodeCommandValue(value, c.Type)
	if err != nil {
		return err
	}
	*cmd = c
	return nil
}

// A consumed field is marked nil. Reject duplicate selectors and case
// aliases instead of encoding/json's last-key-wins interpretation. Envelope
// metadata (including MQTT signatures) does not supply audit provenance.
func decodeCommandFields(data []byte, fields map[string]any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if start, err := dec.Token(); err != nil || start != json.Delim('{') || !utf8.Valid(data) {
		return fmt.Errorf("write command must be a JSON object encoded in UTF-8")
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return err
		}
		name := key.(string)
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return err
		}
		dest, ok := fields[name]
		if !ok {
			if _, alias := fields[strings.ToLower(name)]; alias {
				return fmt.Errorf("invalid write field %q", name)
			}
			continue
		}
		if dest == nil || string(raw) == "null" {
			return fmt.Errorf("duplicate or null write field %q", name)
		}
		if !validCommandEscapes(raw) {
			return fmt.Errorf("invalid Unicode escape pair in %s", name)
		}
		if err := json.Unmarshal(raw, dest); err != nil {
			return fmt.Errorf("invalid %s: %w", name, err)
		}
		fields[name] = nil
	}
	_, err := dec.Token()
	return err
}

// encoding/json silently substitutes U+FFFD for an unpaired surrogate.
// The decoder already verified escape syntax; prevent a changed target or value.
func validCommandEscapes(raw []byte) bool {
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if raw[i] != 'u' {
			continue
		}
		code, _ := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		i += 4
		if code < 0xd800 || code > 0xdfff {
			continue
		}
		if code >= 0xdc00 || i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
			return false
		}
		low, _ := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
		if low < 0xdc00 || low > 0xdfff {
			return false
		}
		i += 6
	}
	return true
}

// CheckedWriteValue checks Go callers and device-side transform results
// against the same scalar ranges as commands received over JSON. In
// particular strings and byte slices are not interchangeable Go values.
func (dt DataType) CheckedWriteValue(value any) (any, error) {
	switch v := value.(type) {
	case bool:
		if dt == TypeBool {
			return v, nil
		}
	case string:
		if dt == TypeString && utf8.ValidString(v) {
			return v, nil
		}
	case []byte:
		if dt == TypeBytes && v != nil {
			return bytes.Clone(v), nil
		}
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64, json.Number:
		if dt >= TypeInt8 && dt <= TypeFloat64 && v != json.Number("") {
			if dt <= TypeUint64 && unsafeIntegerFloat(v) {
				return nil, fmt.Errorf("unsafe floating point input for %s", dt)
			}
			raw, err := json.Marshal(v)
			if err == nil {
				return decodeCommandValue(raw, dt)
			}
		}
	}
	return nil, fmt.Errorf("invalid value for write type %s", dt)
}

func unsafeIntegerFloat(value any) bool {
	switch v := value.(type) {
	case float64:
		return math.Abs(v) >= 1<<53
	case float32:
		return math.Abs(float64(v)) >= 1<<24
	}
	return false
}

// ValidJSONText reports whether data contains one JSON value without invalid
// UTF-8 or unpaired surrogate escapes that encoding/json would replace.
func ValidJSONText(data []byte) bool {
	return json.Valid(data) && utf8.Valid(data) && validCommandEscapes(data)
}

// DecodeJSONValue decodes a non-null scalar directly at its declared width.
// Unlike DataPoint.UnmarshalJSON, it never falls back to a different type.
func (dt DataType) DecodeJSONValue(raw json.RawMessage) (any, error) {
	if !ValidJSONText(raw) {
		return nil, fmt.Errorf("invalid JSON value for %s", dt)
	}
	return decodeCommandValue(bytes.TrimSpace(raw), dt)
}

func decodeCommandValue(raw json.RawMessage, dt DataType) (any, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, fmt.Errorf(`"value" is required`)
	}
	switch dt {
	case TypeBool:
		return commandScalar[bool](raw, dt)
	case TypeInt8:
		return commandScalar[int8](raw, dt)
	case TypeInt16:
		return commandScalar[int16](raw, dt)
	case TypeInt32:
		return commandScalar[int32](raw, dt)
	case TypeInt64:
		return commandScalar[int64](raw, dt)
	case TypeUint8:
		return commandScalar[uint8](raw, dt)
	case TypeUint16:
		return commandScalar[uint16](raw, dt)
	case TypeUint32:
		return commandScalar[uint32](raw, dt)
	case TypeUint64:
		return commandScalar[uint64](raw, dt)
	case TypeFloat32, TypeFloat64:
		return commandFloat(raw, dt)
	case TypeString:
		return commandScalar[string](raw, dt)
	case TypeBytes:
		var s string
		if err := json.Unmarshal(raw, &s); err != nil || strings.ContainsAny(s, "\r\n") {
			return nil, fmt.Errorf("bytes value must be a base64 string")
		}
		return base64.StdEncoding.Strict().DecodeString(s)
	default:
		return nil, fmt.Errorf("unsupported write type: %d", dt)
	}
}

func commandScalar[T any](raw json.RawMessage, dt DataType) (any, error) {
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("value must be a valid %s within its range", dt)
	}
	return v, nil
}

func commandFloat(raw json.RawMessage, dt DataType) (any, error) {
	bits := 64
	if dt == TypeFloat32 {
		bits = 32
	}
	text := string(raw)
	v, err := strconv.ParseFloat(text, bits)
	// ParseFloat reports overflow but silently rounds underflow to zero.
	mantissa, _, _ := strings.Cut(strings.ToLower(text), "e")
	if err != nil || (v == 0 && strings.ContainsAny(mantissa, "123456789")) {
		return nil, fmt.Errorf("value must be a finite %s within its range", dt)
	}
	if dt == TypeFloat32 {
		return float32(v), nil
	}
	return v, nil
}
