package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"net/http"
	"strings"
)

// Only a correlated, unambiguous driver acknowledgement is a success. Do
// not pass through a contradictory success flag or unsolicited error text.
type controlReceipt struct {
	Outcome   string `json:"outcome"`
	RequestID string `json:"request_id,omitempty"`
	Status    int    `json:"http_status,omitempty"`
	Note      string `json:"note"`
}

func (receipt controlReceipt) result() (string, bool) {
	text, bad := evidenceJSON(receipt)
	return text, bad || receipt.Outcome != "confirmed"
}

func unsent(reason string) (string, bool) {
	return controlReceipt{Outcome: "unsent", Note: reason}.result()
}

func (s *server) callControl(name string, args map[string]any) (string, bool) {
	if !s.write || name != "write_tag" {
		return unsent("control cannot bind this driver or alert occurrence; no request sent")
	}
	if why := s.verifyWrite(args); why != "" {
		return unsent(why)
	}
	var nonce [16]byte
	rand.Read(nonce[:])
	id := hex.EncodeToString(nonce[:])
	cmd := map[string]any{
		"driver": args["driver"], "tag": args["tag"], "type": args["type"],
		"value": args["value"], "raw": args["raw"],
		"write_revision": args["write_revision"], "request_id": id,
	}
	if device, ok := args["device"]; ok {
		cmd["device"] = device
	}
	payload, err := json.Marshal(cmd)
	if err != nil {
		return unsent("cannot encode command")
	}
	r := s.exchange(http.MethodPost, "/write", payload)
	if !r.attempted {
		return unsent(r.problem())
	}
	return writeReceipt(id, r).result()
}

func writeReceipt(id string, r restReply) controlReceipt {
	receipt := controlReceipt{
		Outcome: "unknown", RequestID: id, Status: r.status,
		Note: "The write may have taken effect. Check /write/history by request_id and verify the device. Do not retry automatically.",
	}
	if r.issue != "" {
		return receipt
	}
	switch r.status {
	case http.StatusOK:
		var ack struct {
			ID      string          `json:"request_id"`
			Success *bool           `json:"success"`
			Unknown json.RawMessage `json:"outcome_unknown"`
			Error   json.RawMessage `json:"error"`
		}
		if jsonv2.Unmarshal(r.body, &ack, jsonv2.RejectUnknownMembers(true)) != nil || ack.ID != id || ack.Success == nil ||
			(ack.Unknown != nil && string(ack.Unknown) != "false") || (ack.Error != nil && ack.Error[0] != '"') {
			return receipt
		}
		if !*ack.Success {
			receipt.Outcome, receipt.Note = "rejected", "Driver refused the write. Review the target and command."
		} else if ack.Error == nil || string(ack.Error) == `""` {
			receipt.Outcome, receipt.Note = "confirmed", "Driver acknowledged the write; this is not field readback."
		}
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound,
		http.StatusMethodNotAllowed, http.StatusPreconditionFailed, http.StatusTooManyRequests:
		var refusal struct {
			Error string `json:"error"`
		}
		if jsonv2.Unmarshal(r.body, &refusal, jsonv2.RejectUnknownMembers(true)) != nil || strings.TrimSpace(refusal.Error) == "" {
			return receipt
		}
		switch r.status {
		case http.StatusPreconditionFailed:
			receipt.Outcome, receipt.Note = "unsent", "Revision precondition failed before device dispatch; review the destination again."
		case http.StatusTooManyRequests:
			receipt.Outcome, receipt.Note = "rejected", "Rate limited; not queued. Do not retry automatically."
		default:
			receipt.Outcome, receipt.Note = "rejected", "Control plane refused the request. Review authorization, target and command."
		}
	}
	return receipt
}
