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
// gets several streams and memory stays below files × window × 16 MiB (256 MiB). The whole
// revision must still arrive before its grants expire (at most ten minutes after signing) and
// within the job's 20-minute lease.
func VerifyObjects(ctx context.Context, spec appspec.Spec, grants []ObjectGrant) (string, error) {
	if spec.Artifacts == nil {
		return "", errors.New("artifacts: verification requires a manifest")
	}
	if err := spec.Validate(); err != nil {
		return "", fmt.Errorf("artifacts: verify: %w", err)
	}
	files := spec.Artifacts.Canonical().Files
	if len(grants) != len(files) {
		return "", errors.New("artifact grants must match the spec manifest")
	}
	digest, err := spec.Artifacts.Digest()
	if err != nil {
		return "", fmt.Errorf("artifacts: verify: %w", err)
	}
	client, closeIdle := newObjectClient()
	defer closeIdle()
	err = runBounded(ctx, len(files), weightDownloadFiles, func(ctx context.Context, i int) error {
		if err := verifyObject(ctx, client, files[i], grants[i]); err != nil {
			return fmt.Errorf("verify artifact %s: %w", files[i].Path, err)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return digest, nil
}

func verifyObject(ctx context.Context, client *http.Client, file appspec.ArtifactFile, grant ObjectGrant) error {
	parts, sizes := []ObjectGrant{grant}, []int64{file.Size}
	if len(grant.Parts) > 0 {
		if len(grant.Parts) != objectPartCount(file.Size) {
			return errors.New("invalid artifact download part count")
		}
		parts, sizes = grant.Parts, make([]int64, len(grant.Parts))
		for i := range sizes {
			sizes[i] = objectPartSize(file.Size, i)
		}
	}
	hash := sha256.New()
	if err := hashPartsInOrder(ctx, client, parts, sizes, progressWriter(ctx, hash)); err != nil {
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
func hashPartsInOrder(ctx context.Context, client *http.Client, parts []ObjectGrant, sizes []int64, out io.Writer) error {
	if len(parts) == 1 {
		return downloadObject(ctx, client, parts[0], sizes[0], out)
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
	results := make([]chan fetched, len(parts))
	for i := range results {
		results[i] = make(chan fetched, 1)
	}
	slots := make(chan struct{}, verifyPartWindow)
	wg.Add(1) // the launcher; it adds each fetch while it is itself still counted
	go func() {
		defer wg.Done()
		for i := range parts {
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				for ; i < len(parts); i++ {
					results[i] <- fetched{err: ctx.Err()}
				}
				return
			}
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				buffer := bytes.NewBuffer(make([]byte, 0, sizes[i]))
				err := downloadObject(ctx, client, parts[i], sizes[i], buffer)
				results[i] <- fetched{data: buffer.Bytes(), err: err}
			}(i)
		}
	}()
	for i := range parts {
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
