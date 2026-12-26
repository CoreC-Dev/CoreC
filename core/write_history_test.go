package core

import (
	"encoding/json"
	"math"
	"reflect"
	"testing"
	"time"
)

func TestWriteHistoryRetainsDistinctAttempts(t *testing.T) {
	at := time.Unix(123, 456).UTC()
	failed := WriteAuditEntry{
		Timestamp: at, Driver: "plc", Device: "cell", Tag: "counter",
		Type: TypeUint64, Value: uint64(math.MaxUint64), Raw: true,
		Source: "api-batch", Remote: "127.0.0.1:1234", RequestID: "batch:1", Error: "write refused",
	}
	succeeded := failed
	succeeded.Timestamp = at.Add(time.Second)
	succeeded.Success, succeeded.Error = true, ""
	var got WriteAuditEntry
	for _, want := range []WriteAuditEntry{failed, succeeded} {
		data, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &got); err != nil || got != want {
			t.Fatalf("replay %s: got %+v, err=%v", data, got, err)
		}
	}
}

func TestDeadLetterReplayKeepsRecordedCommand(t *testing.T) {
	want := DeadLetterEntry{
		Command: WriteCommand{
			Driver: "plc", Device: "cell", Tag: "count", Type: TypeInt64, Value: int64(1<<53 + 1),
			Raw: true, Source: "command", RequestID: "cmd:1",
		},
		Error: "command queue full", FailedAt: time.Unix(123, 456).UTC(), Transport: "mqtt",
	}
	data, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	got := DeadLetterEntry{Attempts: 3}
	if err := json.Unmarshal(data, &got); err != nil || got != want {
		t.Fatalf("replay %s: got %+v, err=%v", data, got, err)
	}
}

func TestWriteArchivesPreserveIncompleteEvidence(t *testing.T) {
	for _, tc := range []struct {
		record string
		want   any
	}{
		{`{"type":"uint64"}`, nil},
		{`{"type":"int64","value":null}`, nil},
		{`{"type":"int8","value":9007199254740993}`, json.Number("9007199254740993")},
		{`{"type":"bytes","value":"AQI="}`, []byte{1, 2}},
		{`{"type":"bytes","value":"not-base64"}`, "not-base64"},
		{`{"value":{"counter":18446744073709551616}}`, map[string]any{"counter": json.Number("18446744073709551616")}},
	} {
		var audit WriteAuditEntry
		if err := json.Unmarshal([]byte(tc.record), &audit); err != nil || !reflect.DeepEqual(audit.Value, tc.want) {
			t.Errorf("audit %s: got %T(%v), err=%v, want %T(%v)", tc.record, audit.Value, audit.Value, err, tc.want, tc.want)
		}
		var dead DeadLetterEntry
		if err := json.Unmarshal([]byte(`{"command":`+tc.record+`}`), &dead); err != nil || !reflect.DeepEqual(dead.Command.Value, tc.want) {
			t.Errorf("dead letter %s: got %T(%v), err=%v, want %T(%v)", tc.record, dead.Command.Value, dead.Command.Value, err, tc.want, tc.want)
		}
	}
}

func TestWriteArchivesRejectCorruptMetadataAtomically(t *testing.T) {
	audit := WriteAuditEntry{RequestID: "old", Success: true}
	prevAudit := audit
	if err := json.Unmarshal([]byte(`{"timestamp":"invalid","request_id":"new"}`), &audit); err == nil || audit != prevAudit {
		t.Errorf("bad audit timestamp: got %+v, err=%v", audit, err)
	}
	dead := DeadLetterEntry{Attempts: 2, Error: "old"}
	prevDead := dead
	if err := json.Unmarshal([]byte(`{"command":{"type":"invalid"},"attempts":3}`), &dead); err == nil || dead != prevDead {
		t.Errorf("bad dead letter type: got %+v, err=%v", dead, err)
	}
}
