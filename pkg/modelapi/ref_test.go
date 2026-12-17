package modelapi

import (
	"strings"
	"testing"
)

func TestParseCatalogRef(t *testing.T) {
	ok := []struct {
		in, model, revision string
	}{
		{"qwen/qwen3-omni", "qwen/qwen3-omni", ""},
		{"qwen/qwen3-omni@2026-12-17", "qwen/qwen3-omni", "2026-12-17"},
		{"nvidia/personaplex-7b-v1.0", "nvidia/personaplex-7b-v1.0", ""},
		{"a/b", "a/b", ""},
	}
	for _, c := range ok {
		ref, err := ParseCatalogRef(c.in)
		if err != nil || ref.Model != c.model || ref.Revision != c.revision {
			t.Errorf("ParseCatalogRef(%q) = %+v, %v", c.in, ref, err)
		}
	}
	bad := []string{
		"", "qwen", "Qwen/omni", "qwen/omni@2026-13-01", "qwen/omni@2026-12-1", "qwen/omni@", "/omni", "qwen/",
		"qwen/omni/x", "-q/omni", "qwen/.omni", "qwen/omni@2026-02-30", strings.Repeat("a", 40) + "/omni",
		"qwen/" + strings.Repeat("a", 65), "qwen/omni@2026-12-17@2026-12-18",
	}
	for _, in := range bad {
		if _, err := ParseCatalogRef(in); err == nil {
			t.Errorf("ParseCatalogRef(%q) accepted", in)
		}
	}
}

func TestParseCatalogSeedFoldsPreview(t *testing.T) {
	doc := `{"models":[
 {"id":"omni","name":"Omni","category":"speech_to_speech","status":"preview","tagline":"t","provider":"Qwen"},
 {"id":"soon","name":"Soon","category":"speech","status":"coming_soon"}]}`
	c, err := ParseCatalogSeed(strings.NewReader(doc))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range c.Models() {
		if m.Status != "coming_soon" {
			t.Fatalf("%s: status %q, want coming_soon", m.ID, m.Status)
		}
	}
	// The legacy parser still reads today's file unchanged.
	legacy, err := ParseCatalog(strings.NewReader(doc))
	if err != nil {
		t.Fatal(err)
	}
	if m, _ := legacy.Model("omni"); m.Status != "preview" {
		t.Fatalf("legacy parse changed status to %q", m.Status)
	}
}

func TestNewCatalogValidates(t *testing.T) {
	if _, err := NewCatalog([]Model{{ID: "a", Name: "A", Category: "speech", Status: "preview"}}); err == nil {
		t.Fatal("NewCatalog accepted status preview")
	}
	c, err := NewCatalog(nil)
	if err != nil || len(c.Public()) != 0 {
		t.Fatalf("empty catalog: %v", err)
	}
}
