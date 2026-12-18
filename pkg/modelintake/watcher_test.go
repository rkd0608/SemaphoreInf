package modelintake

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/modelintake/intaketest"
)

// memStore is the operator API in memory.
type memStore struct {
	mu        sync.Mutex
	releases  map[string]StoredRelease // id -> release
	digest    map[string]string        // id -> weights digest
	readings  int
	cursors   map[string]time.Time
	proposals map[string]StoredProposal // release id + evidence hash -> proposal
}

func newMemStore() *memStore {
	return &memStore{releases: map[string]StoredRelease{}, digest: map[string]string{},
		cursors: map[string]time.Time{}, proposals: map[string]StoredProposal{}}
}

func (m *memStore) FindRelease(_ context.Context, repo, rev, digest string) (ReleaseMatch, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, r := range m.releases {
		if r.Repo == repo && r.Revision == rev {
			return ReleaseMatch{Release: r, Match: "revision"}, nil
		}
		if r.Repo == repo && digest != "" && m.digest[id] == digest {
			return ReleaseMatch{Release: r, Match: "weights"}, nil
		}
	}
	return ReleaseMatch{}, fmt.Errorf("find: %w", ErrNotFound)
}

func (m *memStore) CreateRelease(_ context.Context, r Release) (StoredRelease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := fmt.Sprintf("rel_%08d", len(m.releases)+1)
	s := StoredRelease{ID: id, Repo: r.Repo, Revision: r.Revision, LicenceClass: ClassNeedsReview, State: "new"}
	m.releases[id] = s
	return s, nil
}

func (m *memStore) RecordIntake(_ context.Context, id, _ string, o Observation) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d, ok := m.digest[id]; ok && d != o.WeightsDigest {
		return fmt.Errorf("other weights")
	}
	m.digest[id] = o.WeightsDigest
	m.readings++
	return nil
}

func (m *memStore) Cursor(_ context.Context, w, f string) (time.Time, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.cursors[w+"/"+f]
	return t, ok, nil
}

func (m *memStore) SetCursor(_ context.Context, w, f string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if at.After(m.cursors[w+"/"+f]) {
		m.cursors[w+"/"+f] = at
	}
	return nil
}

func (m *memStore) ProposeLicence(_ context.Context, id string, p Proposal) (StoredProposal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := id + "/" + p.EvidenceSHA256
	if sp, ok := m.proposals[key]; ok {
		return sp, nil
	}
	sp := StoredProposal{ID: fmt.Sprintf("lp_%08d", len(m.proposals)+1), Class: p.Class, State: "proposed", Created: true}
	m.proposals[key] = sp
	return sp, nil
}

func newWatcher(t *testing.T, f *intaketest.Transport, store Store, cfg Config) *Watcher {
	return &Watcher{Clients: testClients(f), Store: store, Families: StaticFamilies(DefaultFamilies()), Config: cfg}
}

func TestWatcherIsIdempotent(t *testing.T) {
	store := newMemStore()
	w := newWatcher(t, newFixtures(t), store, Config{Repos: []string{qwenRepo, minicpm, haruRepo, ppRepo}})
	first, err := w.RunOnce(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	second, err := w.RunOnce(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range first {
		if r.Action != "created" || second[i].Action != "updated" || second[i].ReleaseID != r.ReleaseID || second[i].Recorded != r.Recorded {
			t.Fatalf("run 1 %+v\nrun 2 %+v", r, second[i])
		}
	}
	if len(store.releases) != 4 || len(store.proposals) != 4 || store.readings != 8 {
		t.Fatalf("releases %d proposals %d readings %d", len(store.releases), len(store.proposals), store.readings)
	}
}

// listing answers the audio-to-audio search newest first over two pages; fail names repos
// whose model read answers 400 (a failure, not a skip).
// listing serves a two-page audio-to-audio listing; a repo in fail answers its status.
func listing(f *intaketest.Transport, fail map[string]int, mu *sync.Mutex) {
	page := func(items ...string) string {
		var out []map[string]any
		for _, it := range items {
			id, mod, _ := strings.Cut(it, "@")
			out = append(out, map[string]any{"id": id, "sha": strings.Repeat("a", 40), "lastModified": mod, "pipeline_tag": "audio-to-audio"})
		}
		b, _ := json.Marshal(out)
		return string(b)
	}
	f.Func = func(r *http.Request) *Reply {
		if r.URL.Host != "huggingface.co" {
			return nil
		}
		if r.URL.Path == "/api/models" {
			if r.URL.Query().Get("cursor") == "p2" {
				return &Reply{Body: page("old/model@2024-01-01T00:00:00Z")}
			}
			h := http.Header{}
			h.Set("Link", `<https://huggingface.co/api/models?cursor=p2>; rel="next"`)
			return &Reply{Body: page(haruRepo+"@2026-11-13T01:22:38Z", ppRepo+"@2026-03-02T18:03:29Z"), Header: h}
		}
		mu.Lock()
		defer mu.Unlock()
		for repo, status := range fail {
			if r.URL.Path == "/api/models/"+repo {
				h := http.Header{}
				h.Set("Retry-After", "1")
				return &Reply{Status: status, Body: `{"error":"boom"}`, Header: h}
			}
		}
		return nil
	}
}

// Reply is shorthand in tests.
type Reply = intaketest.Reply

func TestWatcherFilterResumesFromItsCursor(t *testing.T) {
	f := newFixtures(t)
	var mu sync.Mutex
	fail := map[string]int{haruRepo: http.StatusServiceUnavailable}
	listing(f, fail, &mu)
	store := newMemStore()
	w := newWatcher(t, f, store, Config{Filters: []Filter{{PipelineTag: "audio-to-audio"}}, FirstRun: 365 * 24 * time.Hour})
	res, err := w.RunOnce(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 2 || res[0].Repo != ppRepo || res[0].Action != "created" || res[1].Repo != haruRepo ||
		res[1].Action != "failed" || !res[1].Retry {
		t.Fatalf("run 1 = %+v", res)
	}
	key := IntakeActor + "/pipeline:audio-to-audio"
	if got := store.cursors[key]; !got.Equal(time.Date(2026, 3, 2, 18, 3, 29, 0, time.UTC)) {
		t.Fatalf("cursor after failure = %v", got)
	}
	mu.Lock()
	delete(fail, haruRepo)
	mu.Unlock()
	res, err = w.RunOnce(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 2 || res[0].Action != "updated" || res[1].Repo != haruRepo || res[1].Action != "created" {
		t.Fatalf("run 2 = %+v", res)
	}
	if got := store.cursors[key]; !got.Equal(time.Date(2026, 11, 13, 1, 22, 38, 0, time.UTC)) {
		t.Fatalf("cursor = %v", got)
	}
	// Nothing new: the next run only re-reads the newest repo at the cursor.
	if res, err = w.RunOnce(t.Context()); err != nil || len(res) != 1 || res[0].Action != "updated" {
		t.Fatalf("run 3 = %+v, %v", res, err)
	}
}

func TestWatcherPassesAPermanentFailure(t *testing.T) {
	f := newFixtures(t)
	var mu sync.Mutex
	listing(f, map[string]int{ppRepo: http.StatusBadRequest}, &mu)
	store := newMemStore()
	w := newWatcher(t, f, store, Config{Filters: []Filter{{PipelineTag: "audio-to-audio"}}, FirstRun: 365 * 24 * time.Hour})
	res, err := w.RunOnce(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 2 || res[0].Repo != ppRepo || res[0].Action != "failed" || res[0].Retry || res[1].Action != "created" {
		t.Fatalf("run = %+v", res)
	}
	// A repo that would fail the same way again does not hold every newer repo back.
	if got := store.cursors[IntakeActor+"/pipeline:audio-to-audio"]; !got.Equal(time.Date(2026, 11, 13, 1, 22, 38, 0, time.UTC)) {
		t.Fatalf("cursor = %v", got)
	}
}

func TestWatcherKeepsTheCursorWhenTheListingIsTruncated(t *testing.T) {
	f := newFixtures(t)
	var mu sync.Mutex
	listing(f, map[string]int{}, &mu)
	store := newMemStore()
	w := newWatcher(t, f, store, Config{Filters: []Filter{{PipelineTag: "audio-to-audio"}}, FirstRun: 3650 * 24 * time.Hour, MaxPages: 1})
	res, err := w.RunOnce(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 3 || res[0].Action != "truncated" || res[1].Action != "created" || res[2].Action != "created" {
		t.Fatalf("run = %+v", res)
	}
	if _, ok := store.cursors[IntakeActor+"/pipeline:audio-to-audio"]; ok {
		t.Fatal("the cursor moved past repos the truncated listing never reached")
	}
}

func TestWatcherSkipsReposBelowTheLikesBar(t *testing.T) {
	f := newFixtures(t)
	var mu sync.Mutex
	listing(f, map[string]int{}, &mu)
	store := newMemStore()
	w := newWatcher(t, f, store, Config{Filters: []Filter{{PipelineTag: "audio-to-audio"}}, FirstRun: 365 * 24 * time.Hour, MinLikes: 2000})
	res, err := w.RunOnce(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 2 || res[0].Action != "created" || res[1].Action != "skipped" || !strings.Contains(res[1].Reason, "1475 likes") {
		t.Fatalf("results = %+v", res)
	}
}

func TestParseFilter(t *testing.T) {
	for _, s := range []string{"pipeline:any-to-any", "author:nvidia"} {
		f, err := ParseFilter(s)
		if err != nil || f.Key() != s {
			t.Fatalf("%s: %+v %v", s, f, err)
		}
	}
	for _, s := range []string{"", "nvidia", "org:x", "author:a/b", "pipeline:a&b=c"} {
		if _, err := ParseFilter(s); err == nil {
			t.Fatalf("%q accepted", s)
		}
	}
}
