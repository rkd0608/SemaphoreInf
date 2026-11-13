package appspec

import (
	"encoding/json"
	"strings"
	"testing"
)

func parseMap(t *testing.T, m map[string]any) (Spec, error) {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return Parse(raw)
}

func TestNativeProbeIsOptionalAndBindsTheDigest(t *testing.T) {
	base, err := parseMap(t, valid())
	if err != nil {
		t.Fatal(err)
	}
	before, err := base.Digest()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(base)
	if err != nil || strings.Contains(string(raw), `"probe"`) {
		t.Fatal("a spec without a probe gained a probe field")
	}
	reparsed, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := reparsed.Digest(); again != before {
		t.Fatal("omitting the probe changed the canonical digest")
	}
	withProbe := valid()
	withProbe["probe"] = map[string]any{"send": []byte("ping"), "expect": []byte("po"), "timeout_s": 5}
	spec, err := parseMap(t, withProbe)
	if err != nil {
		t.Fatal(err)
	}
	if spec.Probe == nil || string(spec.Probe.Send) != "ping" || string(spec.Probe.Expect) != "po" || spec.Probe.Text {
		t.Fatalf("probe not decoded: %+v", spec.Probe)
	}
	after, err := spec.Digest()
	if err != nil || after == before {
		t.Fatal("the probe is not bound by the canonical digest")
	}
}

func TestNativeProbeRefusals(t *testing.T) {
	big := []byte(strings.Repeat("x", MaxNativeProbeBytes+1))
	cases := map[string]map[string]any{
		"empty send":      {"send": []byte{}, "expect": []byte("a"), "timeout_s": 5},
		"empty expect":    {"send": []byte("a"), "expect": []byte{}, "timeout_s": 5},
		"oversized send":  {"send": big, "expect": []byte("a"), "timeout_s": 5},
		"no timeout":      {"send": []byte("a"), "expect": []byte("a")},
		"long timeout":    {"send": []byte("a"), "expect": []byte("a"), "timeout_s": 61},
		"invalid text":    {"send": []byte{0xff}, "expect": []byte("a"), "text": true, "timeout_s": 5},
		"unknown field":   {"send": []byte("a"), "expect": []byte("a"), "timeout_s": 5, "script": "rm"},
		"null expectancy": {"send": []byte("a"), "expect": nil, "timeout_s": 5},
	}
	for name, probe := range cases {
		m := valid()
		m["probe"] = probe
		if _, err := parseMap(t, m); err == nil {
			t.Fatalf("%s was accepted", name)
		}
	}
	m := valid()
	m["protocol"] = "webrtc"
	m["probe"] = map[string]any{"send": []byte("a"), "expect": []byte("a"), "timeout_s": 5}
	if _, err := parseMap(t, m); err == nil {
		t.Fatal("a probe was accepted for a non-websocket app")
	}
}
