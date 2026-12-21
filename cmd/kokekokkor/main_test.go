package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestListenAddrOverridesOnlyGivenComponent(t *testing.T) {
	tests := []struct {
		name             string
		current          string
		host             string
		port             int
		hostSet, portSet bool
		want             string
	}{
		{name: "host only", current: ":8080", host: "127.0.0.1", hostSet: true, want: "127.0.0.1:8080"},
		{name: "port only", current: ":8080", port: 9090, portSet: true, want: ":9090"},
		{name: "both", current: "0.0.0.0:8080", host: "127.0.0.1", port: 9090, hostSet: true, portSet: true, want: "127.0.0.1:9090"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := listenAddr(tt.current, tt.host, tt.port, tt.hostSet, tt.portSet); got != tt.want {
				t.Fatalf("listenAddr() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRunVersion(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"version"}, &stdout, &stderr); code != 0 {
		t.Fatalf("run(version) code = %d, stderr = %q", code, stderr.String())
	}
	if !strings.HasPrefix(stdout.String(), "kokekokkor ") {
		t.Fatalf("version output = %q", stdout.String())
	}
}

func TestRunServeVersionFlag(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--version"}, &stdout, &stderr); code != 0 {
		t.Fatalf("run(--version) code = %d, stderr = %q", code, stderr.String())
	}
	if !strings.HasPrefix(stdout.String(), "kokekokkor ") {
		t.Fatalf("--version output = %q", stdout.String())
	}
}

func TestRunUnknownCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"bogus"}, &stdout, &stderr); code != 2 {
		t.Fatalf("run(bogus) code = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), `unknown command "bogus"`) {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestRunStatusReadyAndUnready(t *testing.T) {
	ready := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/health/version":
			_, _ = w.Write([]byte(`{"version":"v1.2.3","go_version":"go1.27.0","commit":"abc123"}`))
		case "/health/ready":
			if ready {
				_, _ = w.Write([]byte(`{"status":"ready"}`))
				return
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status":"not_ready"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	var stdout, stderr bytes.Buffer
	if code := run([]string{"status", "--url", server.URL}, &stdout, &stderr); code != 0 {
		t.Fatalf("ready status code = %d, stderr = %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "version:    v1.2.3") || !strings.Contains(stdout.String(), "ready:      true") {
		t.Fatalf("ready status output = %q", stdout.String())
	}

	ready = false
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"status", "--url", server.URL, "--json"}, &stdout, &stderr); code != 1 {
		t.Fatalf("unready status code = %d, want 1; stderr = %q", code, stderr.String())
	}
	var report statusReport
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("decode status JSON: %v (output %q)", err, stdout.String())
	}
	if report.Version.Version != "v1.2.3" || report.Ready.Status != "not_ready" {
		t.Fatalf("status report = %+v", report)
	}
}
