package modbus

import (
	"io"
	"net"
	"testing"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
	mb "github.com/simonvetter/modbus"
)

func TestModbusWriteOutcome(t *testing.T) {
	for _, test := range []struct {
		name      string
		exception byte
		unknown   bool
	}{
		{"illegal address", 2, false},
		{"busy", 6, false},
		{"gateway lost response", 11, true},
		{"dropped acknowledgement", 0, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			d := newTCPDriver(t, listener.Addr().(*net.TCPAddr).Port, []core.TagConfig{{Name: "v", Address: "40001", Type: "uint16"}})
			defer d.Stop()
			conn, err := listener.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				var frame [12]byte
				_, err := io.ReadFull(conn, frame[:])
				if err == nil && test.exception != 0 {
					frame[5], frame[7], frame[8] = 3, 0x86, test.exception
					_, err = conn.Write(frame[:9])
				}
				_ = conn.Close()
				done <- err
			}()
			results, err := d.Write(t.Context(), []core.WriteCommand{
				{Tag: "missing", Type: core.TypeUint16, Value: uint16(1)},
				{Tag: "v", Type: core.TypeUint16, Value: uint16(2)},
			})
			if peerErr := <-done; peerErr != nil {
				t.Fatal(peerErr)
			}
			if err != nil || len(results) != 2 || results[0].OutcomeUnknown || results[1].Success || results[1].OutcomeUnknown != test.unknown {
				t.Fatalf("results=%+v err=%v", results, err)
			}
		})
	}
	for _, err := range []error{mb.ErrRequestTimedOut, mb.ErrBadCRC, mb.ErrBadTransactionId, mb.ErrAcknowledge} {
		if modbusWriteRefused(err) {
			t.Errorf("%v is not proof of refusal", err)
		}
	}
}
