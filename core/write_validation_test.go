package core

import (
	"bytes"
	"encoding/json"
	"math"
	"testing"
)

func TestCheckedWriteValuePreservesDeclaredType(t *testing.T) {
	for _, tc := range []struct {
		dt          DataType
		input, want any
	}{
		{TypeBool, false, false},
		{TypeString, " 温度 ", " 温度 "},
		{TypeInt8, -128, int8(-128)},
		{TypeUint16, float64(65535), uint16(65535)},
		{TypeInt32, float32(1<<24 - 1), int32(1<<24 - 1)},
		{TypeInt64, float64(-(1<<53 - 1)), int64(-(1<<53 - 1))},
		{TypeInt64, int64(1<<53 + 1), int64(1<<53 + 1)},
		{TypeUint64, json.Number("18446744073709551615"), uint64(math.MaxUint64)},
		{TypeFloat32, 1.25, float32(1.25)},
		{TypeFloat64, float64(1 << 53), float64(1 << 53)},
	} {
		if got, err := tc.dt.CheckedWriteValue(tc.input); err != nil || got != tc.want {
			t.Errorf("%s from %T(%v): got %T(%v), err=%v, want %T(%v)", tc.dt, tc.input, tc.input, got, got, err, tc.want, tc.want)
		}
	}
}

func TestCheckedWriteValueRejectsLossyConversions(t *testing.T) {
	for _, tc := range []struct {
		dt    DataType
		input any
	}{
		{TypeInt8, 128}, {TypeUint16, 65536}, {TypeUint64, -1},
		{TypeInt8, json.Number("")}, {TypeFloat32, json.Number("")},
		{TypeInt64, 1.5}, {TypeInt64, json.Number("9007199254740991.1")},
		{TypeInt32, float32(-1 << 24)}, {TypeUint32, float32(1 << 24)},
		{TypeInt64, float64(-1 << 53)}, {TypeUint64, float64(1 << 53)},
		{TypeFloat32, math.MaxFloat64}, {TypeFloat32, math.SmallestNonzeroFloat64},
		{TypeFloat64, math.Inf(1)}, {TypeFloat64, math.NaN()}, {TypeFloat64, json.Number("bad")},
		{TypeBool, 1}, {TypeUint8, true}, {TypeInt8, "42"},
		{TypeString, "\xff"}, {TypeString, []byte("text")}, {TypeBytes, "AQI="},
		{TypeBytes, []byte(nil)}, {TypeBool, nil}, {DataType(999), 0},
	} {
		if got, err := tc.dt.CheckedWriteValue(tc.input); err == nil || got != nil {
			t.Errorf("%s from %T(%v): got %T(%v), err=%v, want nil and an error", tc.dt, tc.input, tc.input, got, got, err)
		}
	}
}

func TestDecodeCommandValueRejectsUnknownType(t *testing.T) {
	if got, err := decodeCommandValue([]byte(`42`), DataType(999)); err == nil || got != nil {
		t.Errorf("unknown write type decoded as %T(%v), err=%v", got, got, err)
	}
}

func TestCheckedWriteBytesOwnTheirStorage(t *testing.T) {
	for _, input := range [][]byte{{}, {0xff, 0}} {
		value, err := TypeBytes.CheckedWriteValue(input)
		got, ok := value.([]byte)
		if err != nil || !ok || got == nil || !bytes.Equal(got, input) {
			t.Fatalf("checked %x: got %T(%v), err=%v", input, value, value, err)
		}
		clear(input)
		if len(got) > 0 && got[0] != 0xff {
			t.Errorf("write changed after caller reused its buffer: %x", got)
		}
	}
}

func TestEffectiveWriteRoute(t *testing.T) {
	for _, tc := range []struct {
		writable    bool
		route, want WriteRoute
	}{
		{false, "", WriteRouteNone},
		{false, WriteRouteDeviceTag, WriteRouteNone},
		{false, WriteRouteDriverTag, WriteRouteNone},
		{true, "", WriteRouteDriverTag},
		{true, WriteRouteDriverTag, WriteRouteDriverTag},
		{true, WriteRouteDeviceTag, WriteRouteDeviceTag},
		{true, WriteRouteNone, WriteRouteNone},
		{true, "unrecognized", WriteRouteNone},
	} {
		caps := DriverCapabilities{CanWrite: tc.writable, WriteRoute: tc.route}
		if got := caps.EffectiveWriteRoute(); got != tc.want {
			t.Errorf("can_write=%t write_route=%q: got %q, want %q", tc.writable, tc.route, got, tc.want)
		}
	}
}
