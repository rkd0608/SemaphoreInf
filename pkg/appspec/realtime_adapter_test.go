package appspec

import (
	"strings"
	"testing"
)

func TestRealtimeAdapterOptIn(t *testing.T) {
	for _, tt := range []struct {
		name     string
		adapter  any
		protocol string
		ok       bool
	}{
		{"absent", nil, "websocket", true},
		{"websocket", "2026-12-17", "websocket", true},
		{"webrtc", "2026-12-17", "webrtc", true},
		{"http_stream refused", "2026-12-17", "http_stream", false},
		{"not a date", "v1", "websocket", false},
		{"impossible date", "2026-13-40", "websocket", false},
		{"empty string", "", "websocket", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := valid()
			s["protocol"] = tt.protocol
			session := map[string]any{"idle_timeout_s": 120, "max_duration_s": 3600}
			if tt.adapter != nil {
				session["realtime_adapter"] = tt.adapter
			}
			s["session"] = session
			spec, err := Parse(encode(t, s))
			if tt.ok != (err == nil) {
				t.Fatalf("err = %v, want ok %v", err, tt.ok)
			}
			if err != nil && !strings.Contains(err.Error(), "realtime_adapter") {
				t.Fatalf("refusal must name the field: %v", err)
			}
			if err == nil && tt.adapter != nil && spec.Session.RealtimeAdapter != tt.adapter {
				t.Fatalf("adapter = %q", spec.Session.RealtimeAdapter)
			}
		})
	}
}

// An app that does not declare the adapter keeps its digest: the field is omitted when empty.
func TestRealtimeAdapterAbsentKeepsDigest(t *testing.T) {
	before, err := Parse(encode(t, valid()))
	if err != nil {
		t.Fatal(err)
	}
	s := valid()
	s["session"] = map[string]any{"idle_timeout_s": 120, "max_duration_s": 7200, "realtime_adapter": ""}
	after, err := Parse(encode(t, s))
	if err != nil {
		t.Fatal(err)
	}
	a, errA := before.Digest()
	b, errB := after.Digest()
	if errA != nil || errB != nil || a != b {
		t.Fatal("an empty realtime_adapter changed the spec digest")
	}
}
