package main

import (
	"crypto/sha256"
	"fmt"
	"testing"
)

// SEMA_CLI_PROFILE keeps a separate stored session per profile on one origin, so two people or
// two accounts can be signed in at once. Without it the stored entry is unchanged.
func TestCLIProfileSeparatesStoredSessions(t *testing.T) {
	const origin = "https://api.example.test"
	legacy := fmt.Sprintf("%x", sha256.Sum256([]byte(origin)))
	if got := credentialAccount(origin, ""); got != legacy {
		t.Fatalf("default profile changed the stored entry: %s", got)
	}
	a, b := credentialAccount(origin, "alice"), credentialAccount(origin, "bob")
	if a == legacy || b == legacy || a == b {
		t.Fatalf("profiles share an entry: %s %s %s", legacy, a, b)
	}
	for _, valid := range []string{"", "alice", "team-2"} {
		if err := validCLIProfile(valid); err != nil {
			t.Errorf("profile %q refused: %v", valid, err)
		}
	}
	for _, invalid := range []string{"Alice", "a b", "../x", "x\x00", string(make([]byte, 40))} {
		if err := validCLIProfile(invalid); err == nil {
			t.Errorf("profile %q accepted", invalid)
		}
	}
}
