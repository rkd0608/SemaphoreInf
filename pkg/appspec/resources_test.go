package appspec

import (
	"encoding/json"
	"math"
	"testing"
)

func TestResourceRequestBoundsAndCanonicalIdentity(t *testing.T) {
	old, err := Parse(encode(t, valid()))
	if err != nil {
		t.Fatal(err)
	}
	before, _ := old.Digest()
	raw, _ := json.Marshal(old)
	var doc map[string]any
	json.Unmarshal(raw, &doc)
	if _, ok := doc["resources"]; ok {
		t.Fatal("omitted request changed old document")
	}
	request := Resources{1000, 1 << 30, 10 << 30}
	old.Resources = &request
	if err := old.Validate(); err != nil {
		t.Fatal(err)
	}
	after, _ := old.Digest()
	if before == after {
		t.Fatal("resource request not bound to revision")
	}
	for _, bad := range []Resources{{0, 1 << 20, 1 << 20}, {-1, 1 << 20, 1 << 20}, {1<<40 + 1, 1 << 20, 1 << 20}, {1, 1<<20 - 1, 1 << 20}, {1, 1 << 20, 1<<20 - 1}, {1, math.MaxInt64, 1 << 20}, {1, 1 << 20, math.MaxInt64}} {
		if bad.Validate() == nil {
			t.Fatal("unbounded resource request accepted", bad)
		}
	}
	for _, good := range []Resources{{1, 1 << 20, 1 << 20}, {1 << 40, 1 << 60, 1 << 60}} {
		if good.Validate() != nil {
			t.Fatal("boundary refused", good)
		}
	}
}
