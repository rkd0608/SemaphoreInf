package main

import (
	"strings"
	"testing"
)

func TestParseTurnRelay(t *testing.T) {
	token := strings.Repeat("t", 40)
	env := func(name string) string {
		if name == "SEMA_TURN_CONTROL_TOKEN" {
			return token
		}
		return ""
	}
	good := []string{"--public-host", "turn.example.com", "--listen-ip", "203.0.113.5", "--relay-ip", "10.0.1.5", "--ports", "40000-40999"}
	cmd, err := parseTurnRelay(good, env)
	if err != nil || cmd.relay.PortMin != 40000 || cmd.relay.PortMax != 40999 || cmd.control != "127.0.0.1:8099" || cmd.token != token || cmd.relay.TLS != nil || cmd.metrics != "" {
		t.Fatalf("parse %+v %v", cmd, err)
	}
	if cmd, err := parseTurnRelay(append(append([]string(nil), good...), "--metrics-listen", "10.0.1.5:9101"), env); err != nil || cmd.metrics != "10.0.1.5:9101" {
		t.Fatalf("metrics listen: %+v %v", cmd, err)
	}
	for name, args := range map[string][]string{
		"public control": append(append([]string(nil), good...), "--control", "203.0.113.5:8099"),
		"host control":   append(append([]string(nil), good...), "--control", "relay.internal:8099"),
		"bad ports":      {"--public-host", "h", "--listen-ip", "203.0.113.5", "--relay-ip", "10.0.1.5", "--ports", "40000"},
		"no relay ip":    {"--public-host", "h", "--listen-ip", "203.0.113.5", "--ports", "40000-40001"},
		"cert only":      append(append([]string(nil), good...), "--tls-cert", "x.pem"),
		"missing cert":   append(append([]string(nil), good...), "--tls-cert", "/nonexistent/x.pem", "--tls-key", "/nonexistent/k.pem"),
		"positional":     append(append([]string(nil), good...), "extra"),
		"public metrics": append(append([]string(nil), good...), "--metrics-listen", "203.0.113.5:9101"),
	} {
		if _, err := parseTurnRelay(args, env); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	if _, err := parseTurnRelay(good, func(string) string { return "short" }); err == nil {
		t.Fatal("short control token accepted")
	}
	if c, err := gatewayRelays("", env); c != nil || err != nil {
		t.Fatalf("no relay configured: %v %v", c, err)
	}
	if _, err := gatewayRelays("http://10.0.1.5:8099", func(string) string { return "" }); err == nil {
		t.Fatal("gateway relay client without a token")
	}
}
