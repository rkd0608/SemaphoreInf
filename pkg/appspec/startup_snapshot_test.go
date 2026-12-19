package appspec

import (
	"strings"
	"testing"
)

func snapshotSpec(startup string) []byte {
	return []byte(`{"health":{"path":"/health","startup_timeout_s":900},"startup":` + startup + `}`)
}

func TestParseStartupSnapshot(t *testing.T) {
	t.Setenv(SnapshotSpecFlagEnv, "1")
	s, err := ParseStartupSnapshot(snapshotSpec(`{"phases":"stdout","snapshot":{"contract":"v1","point":"phase","resume_path":"/snapshot/resume"}}`))
	if err != nil || s == nil || s.PhaseName() != DefaultSnapshotPhase || s.HookTimeout() != 120 || s.Limit() != 160<<30 {
		t.Fatalf("phase point: %+v %v", s, err)
	}
	s, err = ParseStartupSnapshot(snapshotSpec(`{"snapshot":{"contract":"v1","point":"hook","pause_path":"/sleep","resume_path":"/wake_up","hook_timeout_s":30,"max_bytes":107374182400}}`))
	if err != nil || s.HookTimeout() != 30 || s.Limit() != 100<<30 {
		t.Fatalf("hook point: %+v %v", s, err)
	}
	for _, none := range []string{`{"phases":"stdout"}`, `{"snapshot":null}`} {
		if s, err := ParseStartupSnapshot(snapshotSpec(none)); s != nil || err != nil {
			t.Errorf("%s: %+v %v", none, s, err)
		}
	}
	if s, err := ParseStartupSnapshot([]byte(`{"health":{"path":"/h"}}`)); s != nil || err != nil {
		t.Errorf("no startup: %+v %v", s, err)
	}
}

func TestParseStartupSnapshotRefusals(t *testing.T) {
	t.Setenv(SnapshotSpecFlagEnv, "1")
	cases := map[string]string{
		"contract missing":     `{"snapshot":{"point":"hook","pause_path":"/p","resume_path":"/r"}}`,
		"contract v2":          `{"snapshot":{"contract":"v2","point":"hook","pause_path":"/p","resume_path":"/r"}}`,
		"unknown point":        `{"snapshot":{"contract":"v1","point":"signal","resume_path":"/r"}}`,
		"phase without stdout": `{"snapshot":{"contract":"v1","point":"phase","resume_path":"/r"}}`,
		"bad phase name":       `{"phases":"stdout","snapshot":{"contract":"v1","point":"phase","phase":"Ready Now","resume_path":"/r"}}`,
		"long phase name":      `{"phases":"stdout","snapshot":{"contract":"v1","point":"phase","phase":"a_phase_name_longer_than_32_chars","resume_path":"/r"}}`,
		"pause on phase":       `{"phases":"stdout","snapshot":{"contract":"v1","point":"phase","pause_path":"/p","resume_path":"/r"}}`,
		"phase on hook":        `{"snapshot":{"contract":"v1","point":"hook","phase":"x","pause_path":"/p","resume_path":"/r"}}`,
		"no pause":             `{"snapshot":{"contract":"v1","point":"hook","resume_path":"/r"}}`,
		"no resume":            `{"snapshot":{"contract":"v1","point":"hook","pause_path":"/p"}}`,
		"relative resume":      `{"snapshot":{"contract":"v1","point":"hook","pause_path":"/p","resume_path":"r"}}`,
		"query in path":        `{"snapshot":{"contract":"v1","point":"hook","pause_path":"/p?x=1","resume_path":"/r"}}`,
		"health as pause":      `{"snapshot":{"contract":"v1","point":"hook","pause_path":"/health","resume_path":"/r"}}`,
		"resident path":        `{"snapshot":{"contract":"v1","point":"hook","pause_path":"/p","resume_path":"/_semaphore/resident/v1/x"}}`,
		"same paths":           `{"snapshot":{"contract":"v1","point":"hook","pause_path":"/p","resume_path":"/p"}}`,
		"timeout":              `{"snapshot":{"contract":"v1","point":"hook","pause_path":"/p","resume_path":"/r","hook_timeout_s":601}}`,
		"too small":            `{"snapshot":{"contract":"v1","point":"hook","pause_path":"/p","resume_path":"/r","max_bytes":1024}}`,
		"unknown field":        `{"snapshot":{"contract":"v1","point":"hook","pause_path":"/p","resume_path":"/r","leave_running":true}}`,
		"wrong type":           `{"snapshot":"yes"}`,
	}
	for name, startup := range cases {
		if s, err := ParseStartupSnapshot(snapshotSpec(startup)); err == nil {
			t.Errorf("%s accepted: %+v", name, s)
		}
	}
	if _, err := ParseStartupSnapshot([]byte("{")); err == nil {
		t.Error("bad JSON accepted")
	}
}

func TestStartupSnapshotFlag(t *testing.T) {
	t.Setenv(SnapshotSpecFlagEnv, "")
	_, err := ParseStartupSnapshot(snapshotSpec(`{"snapshot":{"contract":"v1","point":"hook","pause_path":"/p","resume_path":"/r"}}`))
	if err == nil || !strings.Contains(err.Error(), SnapshotSpecFlagEnv) {
		t.Errorf("flag off: %v", err)
	}
	for v, want := range map[string]bool{"1": true, "true": true, "0": false} {
		t.Setenv(SnapshotSpecFlagEnv, v)
		if SnapshotSpecEnabled() != want {
			t.Errorf("%q", v)
		}
	}
}
