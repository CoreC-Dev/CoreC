package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/CoreC-Dev/CoreC/driver/modbus"
)

func TestLoadModbusTarget(t *testing.T) {
	t.Setenv("COREC_SLAVE_VALID", "7")
	t.Setenv("COREC_SLAVE_MISSING", "")
	if err := os.Unsetenv("COREC_SLAVE_MISSING"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "local.yaml")
	for _, tc := range []struct {
		setting string
		address string
		wantErr string
	}{
		{"", "40001", ""},
		{"slave-id: 247", "65535", ""},
		{"slave-id: ${COREC_SLAVE_VALID}", "00001", ""},
		{"port: 65535", "0", ""},
		{"slave-id: 257", "40001", "slave-id"},
		{"slave-id: -1", "40001", "slave-id"},
		{"slave-id: 1.5", "40001", "slave-id"},
		{"slave-id: null", "40001", "slave-id"},
		{"slave-id: true", "40001", "slave-id"},
		{`slave-id: "7"`, "40001", "slave-id"},
		{"slave-id: bad", "40001", "slave-id"},
		{"slave-id: ${COREC_SLAVE_MISSING}", "40001", "slave-id"},
		{"port: 65536", "40001", "port"},
		{"port: ${COREC_SLAVE_MISSING}", "40001", "port"},
		{"address: 40001", "40001", "address"},
		{"", "65536", "address"},
		{"", "${COREC_SLAVE_MISSING}", "address"},
	} {
		t.Run(tc.setting+"/"+tc.address, func(t *testing.T) {
			data := fmt.Sprintf(`drivers:
  - name: plc
    type: modbus-tcp
    settings:
      host: 127.0.0.1
      %s
    tags: [{name: level, address: "%s", type: uint16}]
`, tc.setting, tc.address)
			if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := Load(path)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "driver plc") || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("want driver and %s error, got %v", tc.wantErr, err)
			}
		})
	}
}
