package core

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
)

func TestWriteCommandScalarBounds(t *testing.T) {
	for _, tc := range []struct {
		dt           DataType
		min, max     any
		below, above string
	}{
		{TypeInt8, int8(-128), int8(127), "-129", "128"},
		{TypeInt16, int16(-32768), int16(32767), "-32769", "32768"},
		{TypeInt32, int32(math.MinInt32), int32(math.MaxInt32), "-2147483649", "2147483648"},
		{TypeInt64, int64(math.MinInt64), int64(math.MaxInt64), "-9223372036854775809", "9223372036854775808"},
		{TypeUint8, uint8(0), uint8(255), "-1", "256"},
		{TypeUint16, uint16(0), uint16(65535), "-1", "65536"},
		{TypeUint32, uint32(0), uint32(math.MaxUint32), "-1", "4294967296"},
		{TypeUint64, uint64(0), uint64(math.MaxUint64), "-1", "18446744073709551616"},
	} {
		t.Run(tc.dt.String(), func(t *testing.T) {
			for _, want := range []any{tc.min, tc.max} {
				body := fmt.Sprintf(`{"driver":"p","tag":"t","type":%d,"value":%v}`, tc.dt, want)
				var cmd WriteCommand
				if err := json.Unmarshal([]byte(body), &cmd); err != nil || cmd.Value != want {
					t.Fatalf("%s: got %v (%T), err=%v", body, cmd.Value, cmd.Value, err)
				}
			}
			for _, invalid := range []string{tc.below, tc.above, "1.5", "1e1", "1.0", `"1"`, "true", "9007199254740991.1"} {
				body := fmt.Sprintf(`{"driver":"p","tag":"t","type":%q,"value":%s}`, tc.dt, invalid)
				var cmd WriteCommand
				if err := json.Unmarshal([]byte(body), &cmd); err == nil {
					t.Errorf("accepted %s as %v (%T)", body, cmd.Value, cmd.Value)
				}
			}
		})
	}
}

func TestWriteCommandStrictShape(t *testing.T) {
	const prefix = `{"driver":"plc","tag":"t",`
	for _, fields := range []string{
		`"value":true`, `"type":0`, `"type":null,"value":true`, `"type":0,"value":null`,
		`"type":"BOOL","value":true`, `"type":-1,"value":1`, `"type":13,"value":1`, `"type":1.5,"value":1`,
		`"type":0,"value":"true"`, `"type":"bool","value":1`, `"type":"string","value":0`,
		`"type":"bytes","value":[1]`, `"type":"bytes","value":"not-base64"`,
		`"type":"bytes","value":"AQI=\n"`, `"type":"bytes","value":"AQJ="`,
		`"type":"float32","value":3.5e38`, `"type":"float32","value":1e-60`,
		`"type":"float64","value":1e309`, `"type":"float64","value":1e-333`,
		`"type":10,"value":"1.2"`, `"type":10,"value":{}`, `"type":10,"value":[]`,
		`"type":0,"value":true,"tag":"other"`, `"type":0,"value":true,"Value":false`,
		`"type":0,"value":true,"value":false`, `"type":0,"value":true,"raw":null`,
		`"type":0,"value":true,"raw":"true"`, `"type":0,"value":true,"device":null`,
		`"type":0,"value":true,"request_id":""`, `"type":0,"value":true,"request_id":"x y"`,
		`"type":"string","value":"\udfff"`, `"type":"string","value":"\ud800\u0041"`,
		`"type":"bool","value":false,"device":"\ud801"`,
		`"type":0,"value":true,"write_revision":""`, `"type":0,"value":true,"write_revision":null`,
		`"type":0,"value":true,"write_revision":"one","write_revision":"two"`,
		`"type":0,"value":true,"write_revision":"two words"`,
		`"type":0,"value":true,"request_id":"é"`,
		`"type":0,"value":true,"request_id":"a","request_id":"b"`,
		`"type":0,"value":true,"request_id":"a","Request_ID":"b"`,
		`"type":0,"value":true,"request_id":null`, `"type":0,"value":true,"request_id":"a\n"`,
		`"type":0,"value":true,"request_id":"` + strings.Repeat("a", 129) + `"`,
	} {
		cmd := WriteCommand{Driver: "keep"}
		if err := json.Unmarshal([]byte(prefix+fields+`}`), &cmd); err == nil || cmd.Driver != "keep" {
			t.Errorf("unsafe command %s: %+v, err=%v", fields, cmd, err)
		}
	}
	for _, tc := range []struct {
		fields string
		want   any
	}{
		{`"type":"bytes","value":"AQI="`, []byte{1, 2}},
		{`"type":11,"value":"\u4e00\ud83d\ude00\\ud800"`, `一😀\ud800`},
		{`"type":11,"value":"  "`, "  "},
		{`"type":"bool","value":false`, false},
		{`"type":9,"value":1.25`, float32(1.25)},
		{`"type":10,"value":1e3`, float64(1000)},
		{`"type":"float32","value":1e-45`, float32(math.SmallestNonzeroFloat32)},
		{`"type":"float64","value":5e-324`, float64(math.SmallestNonzeroFloat64)},
		{`"type":"float64","value":0.00E-999`, float64(0)},
	} {
		var cmd WriteCommand
		body := prefix + tc.fields + `,"raw":true,"request_id":"a-0._:Z","source":"api","remote":"spoofed","timestamp":1,"signature":"sig"}`
		if err := json.Unmarshal([]byte(body), &cmd); err != nil || !reflect.DeepEqual(cmd.Value, tc.want) || !cmd.Raw || cmd.RequestID != "a-0._:Z" || cmd.Source != "" || cmd.Remote != "" {
			t.Errorf("%s: %+v err=%v", body, cmd, err)
		}
	}
}

func TestWriteCommandRejectsInvalidTargetsAtomically(t *testing.T) {
	prev := WriteCommand{Driver: "old", Tag: "running", Type: TypeBool, Value: true, RequestID: "original"}
	for _, body := range []string{
		`{"tag":"t","type":"bool","value":true}`,
		`{"driver":"plc","type":"bool","value":true}`,
		`{"driver":" \t","tag":"t","type":"bool","value":true}`,
		`{"driver":"plc","tag":"\u3000","type":"bool","value":true}`,
		`{"driver":"plc","tag":"` + "\xff" + `","type":"bool","value":true}`,
		`{"driver":"plc",bad}`, `{"driver":"plc","tag":`, `{"driver":"plc"`,
	} {
		cmd := prev
		if err := cmd.UnmarshalJSON([]byte(body)); err == nil || cmd != prev {
			t.Errorf("invalid command %q: got %+v, err=%v", body, cmd, err)
		}
	}
}

func TestWriteCommandRequestLabelDoesNotSupplyProvenance(t *testing.T) {
	for _, id := range []string{"A", strings.Repeat("aZ0._:-x", 16)} {
		body := fmt.Sprintf(`{"driver":"plc","device":"cell","tag":"t","type":"bool","value":false,"request_id":%q,"source":"api","remote":"client"}`, id)
		want := WriteCommand{Driver: "plc", Device: "cell", Tag: "t", Type: TypeBool, Value: false, RequestID: id}
		cmd := WriteCommand{Source: "command", Remote: "old", Raw: true}
		if err := json.Unmarshal([]byte(body), &cmd); err != nil || cmd != want {
			t.Fatalf("request_id %q: got %+v, err=%v", id, cmd, err)
		}
		if err := json.Unmarshal([]byte(`{"driver":"plc","tag":"t","type":"bool","value":true}`), &cmd); err != nil || cmd.RequestID != "" || cmd.Device != "" {
			t.Errorf("unlabeled command retained previous identity: %+v, err=%v", cmd, err)
		}
	}
}

func TestWriteHistoryDoesNotNarrowLegacyEvidence(t *testing.T) {
	var entry DeadLetterEntry
	data := `{"command":{"driver":"d","tag":"t","type":"int8","value":128,"source":"command","request_id":"id","raw":true},"attempts":2}`
	if err := json.Unmarshal([]byte(data), &entry); err != nil || entry.Command.Value != json.Number("128") || !entry.Command.Raw || entry.Command.RequestID != "id" || entry.Command.Source != "command" || entry.Attempts != 2 {
		t.Fatalf("invalid archived representation %+v, err=%v", entry, err)
	}
}
