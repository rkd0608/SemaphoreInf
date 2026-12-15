package appspec

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWarmupOptionalAndRevisionBound(t *testing.T) {
	base, err := parseMap(t, valid())
	if err != nil {
		t.Fatal(err)
	}
	before, _ := base.Digest()
	raw, _ := json.Marshal(base)
	if strings.Contains(string(raw), `"warmup"`) {
		t.Fatal("omitted warmup changed old canonical form")
	}
	same, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if digest, _ := same.Digest(); digest != before {
		t.Fatal("old spec digest changed")
	}
	m := valid()
	m["warmup"] = map[string]any{"path": "/warmup", "timeout_s": 30}
	warm, err := parseMap(t, m)
	if err != nil {
		t.Fatal(err)
	}
	if digest, _ := warm.Digest(); digest == before {
		t.Fatal("warmup is not revision bound")
	}
}

func TestWarmupRefusesInvalidPolicy(t *testing.T) {
	for _, warm := range []map[string]any{
		{"path": "https://other/warmup", "timeout_s": 1},
		{"path": "//other/warmup", "timeout_s": 1},
		{"path": "/../warmup", "timeout_s": 1},
		{"path": "/%2e%2e/warmup", "timeout_s": 1},
		{"path": "/warmup?secret=x", "timeout_s": 1},
		{"path": "/warmup#x", "timeout_s": 1},
		{"path": ResidentControlPath, "timeout_s": 1},
		{"path": "/_semaphore%2fresident/v1/reset", "timeout_s": 1},
		{"path": "/warmup", "timeout_s": 0},
		{"path": "/warmup", "timeout_s": 901},
		{"path": "/warmup", "timeout_s": 1, "command": []string{"sh"}},
	} {
		m := valid()
		m["warmup"] = warm
		if _, err := parseMap(t, m); err == nil {
			t.Fatalf("invalid warmup accepted: %+v", warm)
		}
	}
}
