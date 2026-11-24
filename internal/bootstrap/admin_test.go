package bootstrap

import "testing"

func TestIsLoopbackAddr(t *testing.T) {
	cases := []struct {
		addr string
		want bool
	}{
		{addr: "127.0.0.1:8080", want: true},
		{addr: "127.0.0.1:0", want: true},
		{addr: "[::1]:8080", want: true},
		{addr: "localhost:8080", want: true},
		{addr: ":8080", want: false},
		{addr: "0.0.0.0:8080", want: false},
		{addr: "192.0.2.10:8080", want: false},
		{addr: "[::]:8080", want: false},
		{addr: "gateway.example.com:443", want: false},
		{addr: "", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.addr, func(t *testing.T) {
			if got := isLoopbackAddr(tc.addr); got != tc.want {
				t.Errorf("isLoopbackAddr(%q) = %v, want %v", tc.addr, got, tc.want)
			}
		})
	}
}

func TestValidateAdminPassword(t *testing.T) {
	cases := []struct {
		name     string
		password string
		addr     string
		wantErr  bool
	}{
		{name: "default password on all interfaces", password: "admin", addr: ":8080", wantErr: true},
		{name: "default password on a public address", password: "admin", addr: "0.0.0.0:8080", wantErr: true},
		{name: "default password on a hostname", password: "admin", addr: "gateway.example.com:443", wantErr: true},
		{name: "default password on loopback", password: "admin", addr: "127.0.0.1:8080"},
		{name: "custom password on all interfaces", password: "s3cret-and-long", addr: ":8080"},
		{name: "custom password on a public address", password: "s3cret-and-long", addr: "0.0.0.0:8080"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateAdminPassword(tc.password, tc.addr)
			if tc.wantErr && err == nil {
				t.Fatal("validateAdminPassword accepted the default password off-loopback")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("validateAdminPassword rejected a safe configuration: %v", err)
			}
		})
	}
}
