package core

import (
	"bytes"
	"encoding/json"
)

// Archived writes are evidence, not executable commands. Keep incomplete
// records readable and never narrow or round a mismatched historical value.
func archivedWriteValue(raw json.RawMessage, dt DataType) any {
	if v, err := decodeCommandValue(raw, dt); err == nil {
		return v
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil
	}
	return v
}

// UnmarshalJSON restores the exact command value after a history JSONL replay.
func (entry *WriteAuditEntry) UnmarshalJSON(data []byte) error {
	type auditFields WriteAuditEntry
	var fields struct {
		auditFields
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	*entry = WriteAuditEntry(fields.auditFields)
	entry.Value = archivedWriteValue(fields.Value, entry.Type)
	return nil
}

// UnmarshalJSON reads the recorded command, including its original provenance.
func (entry *DeadLetterEntry) UnmarshalJSON(data []byte) error {
	type deadLetterFields DeadLetterEntry
	type commandFields WriteCommand
	var fields struct {
		deadLetterFields
		Command struct {
			commandFields
			Value json.RawMessage `json:"value"`
		} `json:"command"`
	}
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	*entry = DeadLetterEntry(fields.deadLetterFields)
	entry.Command = WriteCommand(fields.Command.commandFields)
	entry.Command.Value = archivedWriteValue(fields.Command.Value, entry.Command.Type)
	return nil
}
