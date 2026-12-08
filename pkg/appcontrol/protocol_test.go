package appcontrol

import (
	"context"
	"errors"
	"testing"
)

// The local controller admits one session per WebSocket connection or streaming HTTP request;
// WebRTC needs the hosted signaling and relay authority.
func TestAcquireAdmitsWebSocketAndHTTPStreamOnly(t *testing.T) {
	for _, tc := range []struct {
		protocol string
		want     error
	}{
		{"websocket", nil},
		{"http_stream", nil},
		{"webrtc", ErrUnsupportedProtocol},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			spec := specForTest(t, 1)
			spec.Protocol = tc.protocol
			c, err := New(Config{Spec: spec, Replicas: []Replica{&fakeReplica{}}, Usage: noUsage})
			if err != nil {
				t.Fatal(err)
			}
			lease, err := c.Acquire(context.Background(), "tenant", "echo")
			if !errors.Is(err, tc.want) {
				t.Fatalf("acquire %s: %v, want %v", tc.protocol, err, tc.want)
			}
			if err != nil {
				if c.Snapshot().Held != 0 {
					t.Fatal("a refused protocol held a slot")
				}
				return
			}
			if err := c.Release(context.Background(), lease, "client_closed", true); err != nil {
				t.Fatal(err)
			}
			if c.Snapshot().Held != 0 {
				t.Fatal("admission leaked")
			}
		})
	}
}
