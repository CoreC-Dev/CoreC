package modbus

import (
	"context"
	"testing"

	"github.com/CoreC-Dev/CoreC/common/util"
	"github.com/CoreC-Dev/CoreC/core"
)

// TestReadBatchNilClientErrors pins the batch-path nil-client guard:
// a PLC power-cycle mid-read-cycle leaves the refreshed Modbus client nil
// until reconnect; dereferencing that nil would SIGSEGV, taking down the
// ENTIRE engine for an ordinary device fault.
// The guard returns a connection-class error instead (keyword-scanned by
// util.IsConnectionError, so retry paths treat it like any device fault).
func TestReadBatchNilClientErrors(t *testing.T) {
	b := &modbusBase{}
	batch := readBatch{area: areaHoldingRegister, start: 0, qty: 2}
	err := b.readBatch(nil, batch, nil, nil)
	if err == nil {
		t.Fatal("nil client must return an error, not dereference nil")
	}
	if !util.IsConnectionError(err) {
		t.Errorf("nil-client error must be connection-class for retry handling, got: %v", err)
	}

	checkNilRetry(t, b)
}

// TestReadTagNilClientErrors pins the corresponding per-tag fallback guard.
func TestReadTagNilClientErrors(t *testing.T) {
	b := &modbusBase{}
	ai := addrInfo{addr: 0, area: areaHoldingRegister}

	_, err := b.readTag(nil, ai, core.TypeFloat32, "t")
	if err == nil {
		t.Fatal("readTag(nil) must return an error, not dereference nil")
	}
	if !util.IsConnectionError(err) {
		t.Errorf("nil-client error must be connection-class, got: %v", err)
	}

	checkNilRetry(t, b)
}

func checkNilRetry(t *testing.T, b *modbusBase) {
	t.Helper()
	cycle := modbusReadCycle{base: b, index: &modbusReadIndex{}}
	err := cycle.retry(context.Background(), nil)
	if !util.IsConnectionError(err) || cycle.client != nil {
		t.Errorf("nil retry: err=%v client=%v", err, cycle.client)
	}
}
