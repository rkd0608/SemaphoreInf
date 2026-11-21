package imagemirror

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

// recordingRegistry is an in-memory OCI registry that records the basic-auth users it saw.
type recordingRegistry struct {
	mu    sync.Mutex
	users map[string]bool
	host  string
}

func newRecordingRegistry(t *testing.T) *recordingRegistry {
	t.Helper()
	r := &recordingRegistry{users: map[string]bool{}}
	inner := registry.New()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if user, _, ok := req.BasicAuth(); ok {
			r.mu.Lock()
			r.users[user] = true
			r.mu.Unlock()
		}
		inner.ServeHTTP(w, req)
	}))
	t.Cleanup(server.Close)
	r.host = strings.TrimPrefix(server.URL, "http://")
	return r
}

func (r *recordingRegistry) seen() map[string]bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]bool{}
	for k := range r.users {
		out[k] = true
	}
	return out
}

func basic(user string) authn.Authenticator {
	return &authn.Basic{Username: user, Password: user + "-secret"}
}

func pushRandom(t *testing.T, ctx context.Context, reg *recordingRegistry, repo, user string) name.Digest {
	t.Helper()
	img, err := random.Image(1024, 2)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}
	ref, err := name.NewDigest(reg.host+"/"+repo+"@"+digest.String(), name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(ref, img, remote.WithContext(ctx), remote.WithAuth(basic(user))); err != nil {
		t.Fatal(err)
	}
	return ref
}

func TestMirrorCopiesTheExactManifestWithOnlyTheTargetsCredentials(t *testing.T) {
	ctx := t.Context()
	source, target := newRecordingRegistry(t), newRecordingRegistry(t)
	ref := pushRandom(t, ctx, source, "platform/voice", "platform-user")
	m, err := New(Config{
		SourceAuth: basic("platform-user"), Target: target.host + "/nebius/voice", TargetAuth: basic("nebius-user"),
		Insecure: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	mirrored, err := m.Mirror(ctx, ref.String())
	if err != nil {
		t.Fatal(err)
	}
	if want := target.host + "/nebius/voice@" + ref.DigestStr(); mirrored != want {
		t.Fatalf("mirrored %q, want %q", mirrored, want)
	}
	// The placement registry now serves the same manifest digest.
	got, err := name.NewDigest(mirrored, name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	head, err := remote.Head(got, remote.WithContext(ctx), remote.WithAuth(basic("nebius-user")))
	if err != nil || head.Digest.String() != ref.DigestStr() {
		t.Fatalf("target head %v %v", head, err)
	}
	if users := target.seen(); len(users) != 1 || !users["nebius-user"] {
		t.Fatalf("target registry saw %v", users)
	}
	if source.seen()["nebius-user"] {
		t.Fatal("placement credentials reached the platform registry")
	}
	// A repeated mirror finds the manifest and copies nothing new.
	if again, err := m.Mirror(ctx, ref.String()); err != nil || again != mirrored {
		t.Fatalf("repeat mirror %q %v", again, err)
	}
}

func TestMirrorRefusesUnpinnedOrMissingImages(t *testing.T) {
	ctx := t.Context()
	source, target := newRecordingRegistry(t), newRecordingRegistry(t)
	m, err := New(Config{SourceAuth: authn.Anonymous, Target: target.host + "/nebius/voice", TargetAuth: authn.Anonymous, Insecure: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Mirror(ctx, source.host+"/platform/voice:latest"); err == nil {
		t.Fatal("a tag was mirrored")
	}
	missing := source.host + "/platform/voice@sha256:" + strings.Repeat("a", 64)
	if _, err := m.Mirror(ctx, missing); err == nil {
		t.Fatal("a missing image was mirrored")
	}
	for _, bad := range []Config{
		{Target: "", TargetAuth: authn.Anonymous},
		{Target: target.host + "/nebius/voice:tag", TargetAuth: authn.Anonymous},
		{Target: target.host + "/nebius/voice"},
	} {
		if _, err := New(bad); err == nil {
			t.Fatalf("config %+v accepted", bad)
		}
	}
}

func TestDeleteRemovesOnlyTheMirroredManifest(t *testing.T) {
	ctx := t.Context()
	source, target := newRecordingRegistry(t), newRecordingRegistry(t)
	ref := pushRandom(t, ctx, source, "platform/voice", "platform-user")
	m, err := New(Config{SourceAuth: basic("platform-user"), Target: target.host + "/nebius/voice", TargetAuth: basic("nebius-user"), Insecure: true})
	if err != nil {
		t.Fatal(err)
	}
	mirrored, err := m.Mirror(ctx, ref.String())
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Delete(ctx, mirrored); err != nil {
		t.Fatal(err)
	}
	got, _ := name.NewDigest(mirrored, name.Insecure)
	if _, err := remote.Head(got, remote.WithContext(ctx), remote.WithAuth(basic("nebius-user"))); err == nil {
		t.Fatal("mirrored manifest survived")
	}
	// The source image is untouched, a repeat delete is a no-op, and another repository is refused.
	if _, err := remote.Head(ref, remote.WithContext(ctx), remote.WithAuth(basic("platform-user"))); err != nil {
		t.Fatalf("source image was affected: %v", err)
	}
	if err := m.Delete(ctx, mirrored); err != nil {
		t.Fatalf("repeat delete: %v", err)
	}
	if err := m.Delete(ctx, ref.String()); err == nil {
		t.Fatal("deleted an image outside the placement repository")
	}
}
