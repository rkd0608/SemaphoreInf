package modelintake

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestLicenceProposalBodyFollowsR4sContract(t *testing.T) {
	p := Proposal{
		Class: ClassCommercialConditions, Family: "nvidia-open-model-license", Families: []string{"nvidia-open-model-license", "cc-by-4.0"},
		Reasons: []string{"declared nvidia-open-model-license"}, EvidenceSHA256: strings.Repeat("a", 64),
		Evidence: Evidence{
			Declared:   "nvidia-open-model-license",
			TextSource: TextSource{Kind: SourceHFFile, URL: "https://huggingface.co/x/y/raw/abc/LICENSE", PinnedRef: "abc", SHA256: strings.Repeat("b", 64), SPDX: "apache-2.0"},
			BaseModels: []BaseLicence{{Repo: "kyutai/moshiko-pytorch-bf16", Declared: "cc-by-4.0"}, {Repo: "a/b"}},
			Narrowing:  []Narrowing{{Phrase: "released for research", Excerpt: strings.Repeat("x", 600)}},
			Problems:   []string{"model card not read"},
		},
	}
	b := LicenceProposalBody(p)
	src := b["text_source"].(map[string]any)
	if b["declared_tag"] != "nvidia-open-model-license" || b["proposed_class"] != ClassCommercialConditions ||
		b["family"] != "nvidia-open-model-license" || b["proposed_by"] != IntakeActor || src["kind"] != "hf_file" ||
		src["licence"] != "apache-2.0" || b["base_model"] != "kyutai/moshiko-pytorch-bf16" || b["base_licence"] != "cc-by-4.0" {
		t.Fatalf("body = %+v", b)
	}
	if n := b["narrowing"].([]string); len(n) != 1 || len([]rune(n[0])) != 500 {
		t.Fatalf("narrowing = %v", n)
	}
	note := b["note"].(string)
	for _, want := range []string{intakeTag(p.EvidenceSHA256), "families: nvidia-open-model-license, cc-by-4.0", "base model: a/b", "problem: model card not read"} {
		if !strings.Contains(note, want) {
			t.Errorf("note lacks %q:\n%s", want, note)
		}
	}
	// No usable text source or declared tag: R4 still gets a valid body.
	b = LicenceProposalBody(Proposal{Class: ClassNeedsReview, EvidenceSHA256: p.EvidenceSHA256})
	if _, ok := b["text_source"]; ok || b["declared_tag"] != "unknown" {
		t.Fatalf("bare body = %+v", b)
	}
}

// r4Fake serves the slice of R4's licence routes the watcher uses.
type r4Fake struct {
	mu       sync.Mutex
	records  []map[string]any
	posts    int
	families string
}

func (f *r4Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	reply := func(status int, data any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": data})
	}
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/licence-records"):
		reply(http.StatusOK, map[string]any{"records": f.records})
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/licence-proposals"):
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		f.posts++
		rec := map[string]any{"id": len(f.records) + 1, "status": "proposed", "class": body["proposed_class"], "note": body["note"]}
		f.records = append(f.records, rec)
		reply(http.StatusCreated, rec)
	case r.URL.Path == "/v1/operator/catalog/licence-families":
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, f.families)
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"ok":false,"error":"no route"}`)
	}
}

func TestOperatorAPIProposesOncePerEvidence(t *testing.T) {
	fake := &r4Fake{}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	api, err := NewOperatorAPI(srv.URL, "t", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	p := Proposal{Class: ClassCommercial, EvidenceSHA256: strings.Repeat("c", 64), Evidence: Evidence{Declared: "apache-2.0"}}
	first, err := api.ProposeLicence(t.Context(), "rel_x", p)
	if err != nil || !first.Created || first.ID != "1" || first.Class != ClassCommercial {
		t.Fatalf("first = %+v, %v", first, err)
	}
	again, err := api.ProposeLicence(t.Context(), "rel_x", p)
	if err != nil || again.Created || again.ID != "1" || fake.posts != 1 {
		t.Fatalf("again = %+v, %v (posts %d)", again, err, fake.posts)
	}
	p.EvidenceSHA256 = strings.Repeat("d", 64)
	if next, err := api.ProposeLicence(t.Context(), "rel_x", p); err != nil || !next.Created || next.ID != "2" {
		t.Fatalf("new evidence = %+v, %v", next, err)
	}
}

func TestOperatorAPIFamiliesComeFromTheCatalog(t *testing.T) {
	fake := &r4Fake{families: `{"ok":true,"data":{"families":[
		{"id":"nvidia-open-model-license","display_name":"NVIDIA Open Model License","licence_ids":["nvidia-open-model-license"],"approved_at":"2026-12-17T00:00:00Z"},
		{"id":"acme-open","display_name":"Acme Open","licence_ids":["acme-1.0"]}]}}`}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	api, err := NewOperatorAPI(srv.URL, "t", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	fams, err := api.Families(t.Context())
	if err != nil || len(fams) != 2 {
		t.Fatalf("families = %+v, %v", fams, err)
	}
	// A known family keeps our marker and URLs and takes the catalog's approval; cc-by-4.0,
	// not in this catalog, is not offered; an unknown one is matched by its licence ids.
	if fams[0].ID != "nvidia-open-model-license" || !fams[0].Approved || fams[0].Marker == "" || len(fams[0].URLPrefixes) == 0 {
		t.Fatalf("nvidia = %+v", fams[0])
	}
	if fams[1].ID != "acme-open" || fams[1].Approved || fams[1].Names[0] != "acme-1.0" || fams[1].Class != ClassCommercialConditions {
		t.Fatalf("acme = %+v", fams[1])
	}
}
