package appspec

import "testing"

// The optional process section binds the digest when present and leaves every spec without
// it unchanged (the shipped example digests are pinned in TestWebRTCSectionPreservesExistingDigests).
func TestProcessSectionBindsTheDigestOnlyWhenPresent(t *testing.T) {
	m := valid()
	without, err := parseMap(t, m)
	if err != nil || without.Process != nil || without.AppIsPID1() {
		t.Fatalf("spec without the section: %+v %v", without.Process, err)
	}
	before, err := without.Digest()
	if err != nil {
		t.Fatal(err)
	}
	m["process"] = map[string]any{"pid1": true}
	with, err := parseMap(t, m)
	if err != nil || with.Process == nil || !with.AppIsPID1() {
		t.Fatalf("process section: %+v %v", with.Process, err)
	}
	after, err := with.Digest()
	if err != nil || after == before {
		t.Fatalf("the process section must bind the digest: %v", err)
	}
}

func TestProcessSectionValidation(t *testing.T) {
	for name, section := range map[string]any{
		"pid1 false":    map[string]any{"pid1": false},
		"empty":         map[string]any{},
		"unknown field": map[string]any{"pid1": true, "init": "tini"},
		"not a bool":    map[string]any{"pid1": "yes"},
		"null":          nil,
	} {
		m := valid()
		m["process"] = section
		if _, err := parseMap(t, m); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}
