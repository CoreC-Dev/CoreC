package s7

import (
	"errors"
	"testing"

	"github.com/CoreC-Dev/CoreC/core"
	"github.com/robinson/gos7"
)

func TestS7WriteOutcome(t *testing.T) {
	cmd := core.WriteCommand{Tag: "flag", Type: core.TypeBool, Value: true}
	for _, tc := range []struct {
		readErr, writeErr error
		unknown           bool
	}{
		{errors.New("missing read response"), nil, false},
		{nil, errors.New("missing write response"), true},
		{nil, &gos7.S7Error{High: 0xd2, Low: 0x41}, false},
	} {
		client := &mockS7Client{readErr: tc.readErr, writeErr: tc.writeErr}
		d := initConnectedMockDriver(t, []core.TagConfig{{Name: "flag", Address: "DB2.DBX0.3", Type: "bool"}}, client)
		results, err := d.Write(t.Context(), []core.WriteCommand{cmd})
		if err != nil || len(results) != 1 || results[0].Success || results[0].OutcomeUnknown != tc.unknown {
			t.Fatalf("%+v: results=%+v err=%v", tc, results, err)
		}
	}
}

func TestWriteByteAndBitEncoding(t *testing.T) {
	h := new(gos7.Helper)
	for _, tc := range []struct {
		dt    core.DataType
		value any
		want  byte
	}{
		{core.TypeInt8, int8(-128), 128}, {core.TypeUint8, uint8(255), 255}, {core.TypeBool, true, 1}, {core.TypeBool, false, 0},
	} {
		b, err := encodeS7Value(tc.value, s7Address{size: 1, isBit: tc.dt == core.TypeBool}, tc.dt, h)
		if err != nil || len(b) != 1 || b[0] != tc.want {
			t.Errorf("%v: %v, %v", tc.value, b, err)
		}
	}
	for _, tc := range []struct {
		dt    core.DataType
		value any
		bit   bool
	}{
		{core.TypeBool, 1, true}, {core.TypeUint8, uint8(1), true}, {core.TypeBytes, []byte{0, 1}, false},
	} {
		if _, err := encodeS7Value(tc.value, s7Address{size: 1, isBit: tc.bit}, tc.dt, h); err == nil {
			t.Errorf("unsafe write accepted: %+v", tc)
		}
	}
}
