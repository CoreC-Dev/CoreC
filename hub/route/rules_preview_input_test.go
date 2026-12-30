package route

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPreviewTypedBoundary(t *testing.T) {
	ts := batchServer(t, &ruleBatchMock{})
	for _, fields := range []string{`"value":256,"type":"uint8"`, `"value":-129,"type":"int8"`, `"value":1e2,"type":"int32"`, `"value":"false","type":"bool"`, `"value":1e-100,"type":"float32"`, `"value":9007199254740993`, `"value":null`, `"value":true,"value":false`, `"Value":123`, `"tag":"\ud800"`, `"quality":3`, `"timestamp":"2000-01-02T01:02:03.1234567891Z"`, `"type":"int"`, `"type":"uint16"`} {
		sample := `{"point":{` + fields + `}}`
		if _, status := postBatch(t, ts, `{"match":"value == 0","cases":[`+sample+`]}`); status != 400 {
			t.Errorf("batch %s: %d", fields, status)
		}
		resp := postJSONBody(t, ts, "/rules/preview", `{"match":"value == 0","point":{`+fields+`}}`)
		resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Errorf("single %s: %d", fields, resp.StatusCode)
		}
	}
	for _, body := range []string{`{"match":"true","cases":[{}]}`, `{"match":"true","cases":[{"point":{},"expected":null}]}`, `{"match":"true","cases":[{"point":{}}]}[]`, `{"match":"true","match":"false","cases":[{"point":{}}]}`} {
		if _, status := postBatch(t, ts, body); status != 400 {
			t.Errorf("%s: %d", body, status)
		}
	}
	var p previewPoint
	if err := json.Unmarshal([]byte(`{"type":"uint64","value":18446744073709551615,"timestamp":"2025-01-02T13:34:12.234567892Z","metadata":{"a":"b"}}`), &p); err != nil || p.Value != ^uint64(0) {
		t.Fatal(p, err)
	}
	eng := &mockEngineWithPreview{}
	ts = batchServer(t, eng)
	match := "value>10" + strings.Repeat(" ", 2010) + "&& value<20"
	resp := postJSONBody(t, ts, "/rules/preview", `{"match":"`+match+`","point":{"value":30}}`)
	resp.Body.Close()
	if eng.previewGot != match {
		t.Fatal("changed expression")
	}
}
