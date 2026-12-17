package appartifact

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// A weight bundle is stored as 16 MiB parts. Fetched one at a time, each part pays a request
// round trip and TCP slow start, which held a fresh H100 to about 50 MB/s (17.5 GB in about six
// minutes). Parts are fetched over several streams at once and written at their own offsets;
// they are hashed in order as they land, and the file must match its manifest digest before
// it is kept.
var (
	// weightDownloadStreams bounds concurrent object requests for one bundle.
	weightDownloadStreams = 16
	// weightDownloadFiles bounds files prepared at once; their parts share the streams.
	weightDownloadFiles = 4
)

// hashInOrder feeds the file's parts to hash in order as their downloads finish. Each part is
// read back as soon as every part before it is written, while it is still in the page cache,
// so verifying a large file costs no second pass over the disk. It returns an error unless
// every part was hashed.
func hashInOrder(ctx context.Context, hash io.Writer, file *os.File, sizes []int64, done <-chan int) error {
	ready, next := make([]bool, len(sizes)), 0
	for i := range done {
		ready[i] = true
		for next < len(sizes) && ready[next] {
			part := io.NewSectionReader(file, int64(next)*ObjectChunkBytes, sizes[next])
			if _, err := io.Copy(hash, contextReader{ctx, part}); err != nil {
				return err
			}
			next++
		}
	}
	if next != len(sizes) {
		return errors.New("artifact download incomplete")
	}
	return nil
}

// runBounded calls fn for 0..n-1 with at most limit calls running, and returns the first error.
// The first error cancels the context passed to the remaining calls.
func runBounded(ctx context.Context, n, limit int, fn func(context.Context, int) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg    sync.WaitGroup
		once  sync.Once
		first error
	)
	fail := func(err error) {
		once.Do(func() { first = err; cancel() })
	}
	slots := make(chan struct{}, max(1, limit))
	for i := range n {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			if err := fn(ctx, i); err != nil {
				fail(err)
			}
		}()
	}
	wg.Wait()
	if first != nil {
		return first
	}
	return ctx.Err()
}

// downloadFile writes one file's parts concurrently, each taking one of streams while it
// downloads, then verifies the file's SHA-256.
func downloadFile(ctx context.Context, client *http.Client, payload string, file appspec.ArtifactFile, grant ObjectGrant, streams chan struct{}) error {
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
	return writePreparedFile(payload, file, func(out io.Writer) error {
		output, ok := out.(*os.File)
		if !ok {
			return errors.New("artifact download requires a local file")
		}
		hash, done, hashed := sha256.New(), make(chan int, len(parts)), make(chan error, 1)
		go func() { hashed <- hashInOrder(ctx, hash, output, sizes, done) }()
		err := runBounded(ctx, len(parts), len(parts), func(ctx context.Context, i int) error {
			select {
			case streams <- struct{}{}:
			case <-ctx.Done():
				return ctx.Err()
			}
			defer func() { <-streams }()
			w := progressWriter(ctx, io.NewOffsetWriter(output, int64(i)*ObjectChunkBytes))
			if err := downloadObject(ctx, client, parts[i], sizes[i], w); err != nil {
				return err
			}
			done <- i
			return nil
		})
		close(done)
		hashErr := <-hashed
		if err != nil {
			return err
		}
		if hashErr != nil {
			return hashErr
		}
		if fmt.Sprintf("sha256:%x", hash.Sum(nil)) != file.SHA256 {
			return errArtifactMismatch
		}
		return nil
	})
}
