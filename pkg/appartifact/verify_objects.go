package appartifact

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// newObjectClient is the HTTP client for signed, versioned artifact object downloads: bounded
// dial and header waits, no compression, no redirects, one warm connection per stream.
func newObjectClient() (*http.Client, func()) {
	transport := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 30 * time.Second, DisableCompression: true,
		MaxIdleConnsPerHost: weightDownloadStreams,
	}
	client := &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return client, transport.CloseIdleConnections
}

// VerifyObjects checks every file of a revision's weights against its manifest by hashing the
// signed object versions as they stream, writing nothing to disk, and returns the manifest
// digest the prepared receipt records. It is the API host's preparation check (ADR-141,
// amended 2026-12-17 for Plan 39 B4): the host's disk no longer bounds a model's size. A
// worker still materializes the files with LocalStore.PrepareFromObjects before it mounts them.
//
// Up to weightDownloadFiles files are verified at once. A multi-part file keeps up to
// verifyPartWindow parts in flight and hashes them in order from memory, so one large file still
// gets several streams and memory stays below files × window × 16 MiB (256 MiB). With fixed
// grants every fetch must start before they expire; VerifyObjectsRenewing re-signs them.
func VerifyObjects(ctx context.Context, spec appspec.Spec, grants []ObjectGrant) (string, error) {
	fixed := func(context.Context) ([]ObjectGrant, error) { return grants, nil }
	return VerifyObjectsRenewing(ctx, spec, fixed, 0)
}

// GrantSource signs the revision's download grants. It is called once at the start and again
// whenever the grants in hand are older than the refresh age, so a revision that takes longer
// than one grant's lifetime to stream keeps going (ADR-141 amendment 2, 2026-12-17). It must
// sign no further than the caller's live preparation lease.
type GrantSource func(ctx context.Context) ([]ObjectGrant, error)

// VerifyObjectsRenewing is VerifyObjects with grants re-signed from source once they are
// refreshAfter old; 0 never re-signs. Each fetch starts with the newest grant set, and a fetch
// already started finishes on the grant it began with (a signed GET is checked when it starts).
func VerifyObjectsRenewing(ctx context.Context, spec appspec.Spec, source GrantSource, refreshAfter time.Duration) (string, error) {
	if spec.Artifacts == nil {
		return "", errors.New("artifacts: verification requires a manifest")
	}
	if err := spec.Validate(); err != nil {
		return "", fmt.Errorf("artifacts: verify: %w", err)
	}
	files := spec.Artifacts.Canonical().Files
	digest, err := spec.Artifacts.Digest()
	if err != nil {
		return "", fmt.Errorf("artifacts: verify: %w", err)
	}
	grants := &grantSet{source: source, refreshAfter: refreshAfter, files: files}
	if err := grants.sign(ctx); err != nil {
		return "", err
	}
	client, closeIdle := newObjectClient()
	defer closeIdle()
	err = runBounded(ctx, len(files), weightDownloadFiles, func(ctx context.Context, i int) error {
		if err := verifyObject(ctx, client, files[i], grants.parted(i), func(ctx context.Context, part int) (ObjectGrant, error) {
			return grants.part(ctx, i, part)
		}); err != nil {
			return fmt.Errorf("verify artifact %s: %w", files[i].Path, err)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return digest, nil
}

// grantSet holds the newest signed grants and re-signs them when they reach refreshAfter.
type grantSet struct {
	source       GrantSource
	refreshAfter time.Duration
	files        []appspec.ArtifactFile

	mu       sync.Mutex
	grants   []ObjectGrant
	signedAt time.Time
	// generation counts signings, so concurrent refusals of one set renew it once.
	generation int
}

// ErrArtifactGrants is a failure to sign or re-sign download grants, not of the download.
var ErrArtifactGrants = errors.New("artifact grants could not be signed")

func (g *grantSet) sign(ctx context.Context) error {
	grants, err := g.source(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrArtifactGrants, err)
	}
	if len(grants) != len(g.files) {
		return errors.New("artifact grants must match the spec manifest")
	}
	for i, grant := range grants {
		if len(grant.Parts) > 0 && len(grant.Parts) != objectPartCount(g.files[i].Size) {
			return errors.New("invalid artifact download part count")
		}
		if g.grants != nil && (len(grant.Parts) > 0) != (len(g.grants[i].Parts) > 0) {
			return errors.New("re-signed artifact grants changed shape")
		}
	}
	g.grants, g.signedAt = grants, time.Now()
	g.generation++
	return nil
}

// parted reports whether a file is fetched as parts (fixed by the first signing).
func (g *grantSet) parted(file int) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.grants[file].Parts) > 0
}

// part returns the grant for one file part (part 0 of a single-object file is the file).
func (g *grantSet) part(ctx context.Context, file, part int) (ObjectGrant, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.refreshAfter > 0 && time.Since(g.signedAt) >= g.refreshAfter {
		if err := g.sign(ctx); err != nil {
			return ObjectGrant{}, err
		}
	}
	grant := g.grants[file]
	if len(grant.Parts) == 0 {
		return grant, nil
	}
	return grant.Parts[part], nil
}

func verifyObject(ctx context.Context, client *http.Client, file appspec.ArtifactFile, parted bool, grant func(context.Context, int) (ObjectGrant, error)) error {
	sizes := []int64{file.Size}
	if parted {
		sizes = make([]int64, objectPartCount(file.Size))
		for i := range sizes {
			sizes[i] = objectPartSize(file.Size, i)
		}
	}
	hash := sha256.New()
	if err := hashPartsInOrder(ctx, client, grant, sizes, progressWriter(ctx, hash)); err != nil {
		return err
	}
	if fmt.Sprintf("sha256:%x", hash.Sum(nil)) != file.SHA256 {
		return errArtifactMismatch
	}
	return nil
}

// verifyPartWindow is how many parts of one file are fetched ahead of the hash.
const verifyPartWindow = 4

// hashPartsInOrder fetches parts with up to verifyPartWindow in flight and writes them to out in
// part order. The first failure cancels the rest and is the error returned.
func hashPartsInOrder(ctx context.Context, client *http.Client, grant func(context.Context, int) (ObjectGrant, error), sizes []int64, out io.Writer) error {
	if len(sizes) == 1 {
		g, err := grant(ctx, 0)
		if err != nil {
			return err
		}
		return downloadObject(ctx, client, g, sizes[0], out)
	}
	// Cancel before waiting, so an early return stops in-flight fetches instead of waiting them out.
	var wg sync.WaitGroup
	defer wg.Wait()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type fetched struct {
		data []byte
		err  error
	}
	results := make([]chan fetched, len(sizes))
	for i := range results {
		results[i] = make(chan fetched, 1)
	}
	slots := make(chan struct{}, verifyPartWindow)
	wg.Add(1) // the launcher; it adds each fetch while it is itself still counted
	go func() {
		defer wg.Done()
		for i := range sizes {
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				for ; i < len(sizes); i++ {
					results[i] <- fetched{err: ctx.Err()}
				}
				return
			}
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				buffer := bytes.NewBuffer(make([]byte, 0, sizes[i]))
				// The grant is taken when the fetch starts, so a re-signed set reaches later parts.
				g, err := grant(ctx, i)
				if err == nil {
					err = downloadObject(ctx, client, g, sizes[i], buffer)
				}
				results[i] <- fetched{data: buffer.Bytes(), err: err}
			}(i)
		}
	}()
	for i := range sizes {
		var r fetched
		select {
		case r = <-results[i]:
		case <-ctx.Done():
			return ctx.Err()
		}
		if r.err != nil {
			return r.err
		}
		if _, err := out.Write(r.data); err != nil {
			return err
		}
		<-slots // this part's buffer is released; the next part may start
	}
	return nil
}
