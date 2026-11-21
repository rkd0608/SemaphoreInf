package appapi

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type placementCopyFake struct {
	placement string
	copied    *appdir.PlacementArtifact
	err       error
	calls     int
}

func (f *placementCopyFake) WorkerPlacementCopy(context.Context, string) (string, *appdir.PlacementArtifact, error) {
	f.calls++
	return f.placement, f.copied, f.err
}

func testObjectStore(t *testing.T, bucket string) *appartifact.ObjectStore {
	t.Helper()
	store, err := appartifact.NewObjectStore(s3.New(s3.Options{Region: "us-east-1"}), bucket)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestWorkerArtifactStoreRoutesGrantsToThePlacementCopy(t *testing.T) {
	platform, nebius := testObjectStore(t, "platform"), testObjectStore(t, "nebius")
	input := appdir.WorkerArtifactInput{Allocation: "alloc-1", Revision: "rev_1", ArtifactSHA256: "aa"}
	copied := &appdir.PlacementArtifact{RevisionID: "rev_1", Placement: "nebius-l40s", ArtifactSHA256: "aa"}
	ctx := t.Context()

	// Without placement stores the API keeps the platform store and reads nothing more.
	plain := &Server{objects: platform}
	lookup := &placementCopyFake{placement: "nebius-l40s", copied: copied}
	if got, err := plain.workerArtifactStore(ctx, lookup, input); err != nil || got != platform || lookup.calls != 0 {
		t.Fatalf("no placement stores: %v %v calls=%d", got, err, lookup.calls)
	}

	s := &Server{objects: platform, placementObjects: map[string]*appartifact.ObjectStore{"nebius-l40s": nebius}}
	cases := []struct {
		name   string
		lookup placementCopyFake
		want   *appartifact.ObjectStore
		err    error
	}{
		{name: "nebius worker with a copy", lookup: placementCopyFake{placement: "nebius-l40s", copied: copied}, want: nebius},
		{name: "fleet worker on a placement without a store", lookup: placementCopyFake{placement: "aws-l4"}, want: platform},
		{name: "single-placement worker", lookup: placementCopyFake{}, want: platform},
		{name: "nebius worker before its copy", lookup: placementCopyFake{placement: "nebius-l40s"}, err: appdir.ErrArtifactUnprepared},
		{
			name: "a copy for another revision", err: appdir.ErrStateConflict,
			lookup: placementCopyFake{placement: "nebius-l40s", copied: &appdir.PlacementArtifact{RevisionID: "rev_2", ArtifactSHA256: "aa"}},
		},
		{
			name: "a copy of other bytes", err: appdir.ErrStateConflict,
			lookup: placementCopyFake{placement: "nebius-l40s", copied: &appdir.PlacementArtifact{RevisionID: "rev_1", ArtifactSHA256: "bb"}},
		},
		{
			// A copy exists but this API cannot sign from it: refuse rather than fall back.
			name: "a copy on a placement this API has no store for", err: appdir.ErrArtifactUnprepared,
			lookup: placementCopyFake{placement: "nebius-h100", copied: &appdir.PlacementArtifact{RevisionID: "rev_1", ArtifactSHA256: "aa"}},
		},
		{name: "lookup failure", lookup: placementCopyFake{err: errors.New("directory down")}, err: errors.New("any")},
	}
	for _, tc := range cases {
		got, err := s.workerArtifactStore(ctx, &tc.lookup, input)
		switch {
		case tc.err == nil && (err != nil || got != tc.want):
			t.Fatalf("%s: got %v %v", tc.name, got, err)
		case tc.err != nil && err == nil:
			t.Fatalf("%s: expected refusal, got %v", tc.name, got)
		case tc.err != nil && tc.err.Error() != "any" && !errors.Is(err, tc.err):
			t.Fatalf("%s: err %v, want %v", tc.name, err, tc.err)
		}
	}
}

func TestEnablePlacementArtifactStoresRequiresObjectsAndALookup(t *testing.T) {
	stores := map[string]*appartifact.ObjectStore{"nebius-l40s": testObjectStore(t, "nebius")}
	if err := (&Server{}).EnablePlacementArtifactStores(stores); err == nil {
		t.Fatal("placement stores without a platform object store")
	}
	s := &Server{objects: testObjectStore(t, "platform"), store: struct{ Store }{}}
	if err := s.EnablePlacementArtifactStores(stores); err == nil {
		t.Fatal("placement stores without a placement copy lookup")
	}
	if err := s.EnablePlacementArtifactStores(map[string]*appartifact.ObjectStore{"": nil}); err == nil {
		t.Fatal("an empty placement store was accepted")
	}
}
