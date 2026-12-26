package main

import "testing"

func TestListenAddr(t *testing.T) {
	for _, tc := range []struct{ host, port, want string }{
		{"", "", "127.0.0.1:1502"},
		{"", "2502", "127.0.0.1:2502"},
		{"0.0.0.0", "502", "0.0.0.0:502"},
	} {
		t.Setenv("MOCKPLC_HOST", tc.host)
		t.Setenv("MOCKPLC_PORT", tc.port)
		if got := listenAddr(); got != tc.want {
			t.Errorf("listenAddr() = %q, want %q", got, tc.want)
		}
	}
}
