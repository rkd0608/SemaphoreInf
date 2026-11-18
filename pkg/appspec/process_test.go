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

// CORE-02c (ADR-069): the process section can declare an explicit user and opt in to the
// strict container profile. A spec that only sets pid1 keeps the digest it had before these
// fields existed.
func TestProcessSectionUserAndStrictProfile(t *testing.T) {
	m := valid()
	m["process"] = map[string]any{"pid1": true}
	pid1, err := parseMap(t, m)
	if err != nil {
		t.Fatal(err)
	}
	if d, err := pid1.Digest(); err != nil || d != "66b5fb6f14ff17ca4849e287d977fe1b7fcbb3537baf297a11bd9967fecf92e3" {
		t.Fatalf("a pid1-only spec changed its digest: %s %v", d, err)
	}
	if pid1.ContainerUser() != "" || pid1.StrictContainer() {
		t.Fatal("pid1 alone changed the container profile")
	}
	for _, tc := range []struct {
		section map[string]any
		user    string
		strict  bool
	}{
		{map[string]any{"user": "1000:1000"}, "1000:1000", false},
		{map[string]any{"user": "0"}, "0", false},
		{map[string]any{"strict": true}, "65532:65532", true},
		{map[string]any{"strict": true, "user": "1001"}, "1001", true},
		{map[string]any{"pid1": true, "strict": true}, "65532:65532", true},
	} {
		m := valid()
		m["process"] = tc.section
		s, err := parseMap(t, m)
		if err != nil {
			t.Fatalf("%v refused: %v", tc.section, err)
		}
		if s.ContainerUser() != tc.user || s.StrictContainer() != tc.strict {
			t.Fatalf("%v: user %q strict %v", tc.section, s.ContainerUser(), s.StrictContainer())
		}
	}
	for name, section := range map[string]any{
		"name":         map[string]any{"user": "root"},
		"empty gid":    map[string]any{"user": "1000:"},
		"empty uid":    map[string]any{"user": ":1000"},
		"negative":     map[string]any{"user": "-1"},
		"too large":    map[string]any{"user": "4294967296"},
		"three parts":  map[string]any{"user": "1:2:3"},
		"strict false": map[string]any{"strict": false},
	} {
		m := valid()
		m["process"] = section
		if _, err := parseMap(t, m); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}
