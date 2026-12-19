package main

import (
	"io"
	"strings"
	"testing"
)

func TestStartupCachePurgeRefusesAmbiguousRequests(t *testing.T) {
	t.Setenv("SEMA_APP_DSN", "")
	org := "org_" + strings.Repeat("a", 64)
	for name, args := range map[string][]string{
		"no organization": {"--all"},
		"no scope":        {"--org", org},
		"key and all":     {"--org", org, "--key", strings.Repeat("b", 64), "--all"},
		"positional":      {"--org", org, "--all", "extra"},
		"no database":     {"--org", org, "--all"},
	} {
		if err := runStartupCachePurge(args, io.Discard); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := runStartupCachePurge([]string{"--org", org, "--all"}, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "SEMA_APP_DSN") {
		t.Fatalf("missing credential: %v", err)
	}
}
