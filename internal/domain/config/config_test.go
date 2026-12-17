package config

import (
	"testing"
	"time"
)

func validConfig() Config {
	return Config{
		HTTP:          HTTP{Addr: ":8080", ShutdownTimeout: 15 * time.Second},
		GatewayAPIKey: "sk-gateway",
	}
}

func TestValidateAcceptsValidConfig(t *testing.T) {
	if err := validConfig().Validate(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
}

func TestValidateRejectsBadHTTPBlock(t *testing.T) {
	missingAddr := validConfig()
	missingAddr.HTTP.Addr = ""
	if err := missingAddr.Validate(); err == nil {
		t.Fatal("empty http address accepted")
	}

	zeroTimeout := validConfig()
	zeroTimeout.HTTP.ShutdownTimeout = 0
	if err := zeroTimeout.Validate(); err == nil {
		t.Fatal("zero shutdown timeout accepted")
	}

	negativeTimeout := validConfig()
	negativeTimeout.HTTP.ShutdownTimeout = -time.Second
	if err := negativeTimeout.Validate(); err == nil {
		t.Fatal("negative shutdown timeout accepted")
	}
}

func TestValidateRejectsBadMITMListenAddress(t *testing.T) {
	cfg := validConfig()
	cfg.MITM = MITM{Enabled: true, ListenAddr: "not-a-host-port"}
	if err := cfg.Validate(); err == nil {
		t.Fatal("invalid MITM listen address accepted")
	}
}

func TestValidateRejectsBadMITMUpstreamDNS(t *testing.T) {
	cfg := validConfig()
	cfg.MITM = MITM{UpstreamDNS: "not-a-host-port"}
	if err := cfg.Validate(); err == nil {
		t.Fatal("invalid MITM upstream DNS accepted")
	}
}

func TestValidateAcceptsMITMConfig(t *testing.T) {
	cfg := validConfig()
	cfg.MITM = MITM{Enabled: true, ListenAddr: "127.0.0.1:8443", UpstreamDNS: "1.1.1.1:53"}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid MITM config rejected: %v", err)
	}
}
