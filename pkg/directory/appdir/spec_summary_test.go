package appdir

import "testing"

func TestSummarizeSpecRealtimeAdapter(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{"declared", `{"protocol":"websocket","session":{"realtime_adapter":"2026-12-17"}}`, "2026-12-17"},
		{"absent", `{"protocol":"websocket"}`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := summarizeSpec([]byte(tt.raw))
			if got == nil || got.RealtimeAdapter != tt.want {
				t.Fatalf("summary = %+v, want realtime_adapter %q", got, tt.want)
			}
		})
	}
	if summarizeSpec(nil) != nil {
		t.Fatal("empty spec must have no summary")
	}
}
