package appartifact

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"hash"
	"io"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// Placement copies (P22-B4, ADR-112). Preparation copies a completed bundle from the platform's
// store into each allowed placement's own versioned bucket. The target store is constructed with
// only that placement's endpoint and credentials, so a worker on the placement is later signed a
// grant from its own store and never sees the platform store's endpoint or keys.

// CopyBundle copies the completed bundle for org/app/manifest into target and returns the target
// prefix. It reads exactly the source versions the completion receipt names, verifies each file's
// SHA-256 across all its parts, writes every 16 MiB part with a SHA-256 content checksum, and
// publishes the target's own receipt only after every file verified. A target that already holds
// a completed copy is only verified.
func (s *ObjectStore) CopyBundle(ctx context.Context, target *ObjectStore, org, app string, manifest appspec.ArtifactManifest) (string, error) {
	if target == nil || target == s {
		return "", errors.New("artifacts: a distinct placement store is required")
	}
	prefix, err := ObjectPrefix(org, app, manifest)
	if err != nil {
		return "", err
	}
	if _, err := target.readReceipt(ctx, prefix, manifest); err == nil {
		return prefix, nil
	} else if !errors.Is(err, ErrUploadNotFound) {
		return "", err
	}
	source, err := s.readReceipt(ctx, prefix, manifest)
	if err != nil {
		return "", err
	}
	files := manifest.Canonical().Files
	copied := objectReceipt{Prefix: prefix, Parts: make([][]string, len(files)), Layout: blobLayout}
	for i, file := range files {
		versions, err := target.reuseBlob(ctx, org, file)
		if err != nil {
			versions, err = s.copyBlob(ctx, target, org, prefix, source, i, file)
		}
		if err != nil {
			return "", fmt.Errorf("copy artifact %s: %w", file.Path, err)
		}
		copied.Parts[i] = versions
	}
	if err := target.publishReceipt(ctx, copied, manifest); err != nil {
		return "", err
	}
	return prefix, nil
}

// copyBlob copies one file into the organization's blob for its SHA-256, publishes the blob
// receipt after the whole file verified, and returns the part versions. Up to copyParallelism
// parts are read and uploaded at once (each upload is a cross-cloud round trip); the file hash is
// still computed over the parts in order.
func (s *ObjectStore) copyBlob(ctx context.Context, target *ObjectStore, org, prefix string, source objectReceipt, index int, file appspec.ArtifactFile) ([]string, error) {
	upload := func(ctx context.Context, part int, data []byte) (string, error) {
		return target.uploadPart(ctx, blobPartKey(org, file.SHA256, part), data)
	}
	sum := sha256.New()
	var versions []string
	var err error
	if len(source.Parts) == 0 {
		versions, err = s.copyWholeObject(ctx, prefix+"files/"+file.Path, source.Versions[index], file.Size, upload, sum)
	} else {
		if len(source.Parts[index]) != objectPartCount(file.Size) {
			return nil, errArtifactMismatch
		}
		fetch := func(ctx context.Context, part int) ([]byte, error) {
			return s.readChunk(ctx, source, index, file, part)
		}
		versions, err = copyParts(ctx, objectPartCount(file.Size), copyParallelism, false, fetch, upload, sum)
	}
	if err != nil {
		return nil, err
	}
	if fmt.Sprintf("sha256:%x", sum.Sum(nil)) != file.SHA256 {
		return nil, errArtifactMismatch
	}
	return target.publishBlob(ctx, org, file, versions)
}

// copyParallelism is how many 16 MiB parts of one file are in flight to a placement at once,
// bounding the copy's memory to about copyParallelism parts.
const copyParallelism = 8

// copyParts fetches and uploads parts 0..n-1 with up to width in flight and adds each part to sum
// in order. With sequential set, fetch is called in part order from one goroutine (a single
// stream); otherwise parts are fetched concurrently. It returns the uploaded versions in order.
func copyParts(ctx context.Context, n, width int, sequential bool,
	fetch func(context.Context, int) ([]byte, error),
	upload func(context.Context, int, []byte) (string, error), sum hash.Hash,
) ([]string, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	versions := make([]string, n)
	slots := make(chan struct{}, width)
	var (
		mu       sync.Mutex
		ready    = make(map[int][]byte, width)
		hashed   int
		wg       sync.WaitGroup
		failOnce sync.Once
		failure  error
	)
	fail := func(err error) {
		failOnce.Do(func() { failure = err; cancel(err) })
	}
	// Hash parts in order; a part's slot is freed once it is hashed, so at most width parts
	// are held in memory. The next part to hash always holds a slot, so this cannot stall.
	hashInOrder := func(part int, data []byte) {
		mu.Lock()
		defer mu.Unlock()
		ready[part] = data
		for next, ok := ready[hashed]; ok; next, ok = ready[hashed] {
			_, _ = sum.Write(next)
			delete(ready, hashed)
			hashed++
			<-slots
		}
	}
dispatch:
	for part := range n {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			break dispatch
		}
		var data []byte
		if sequential {
			fetched, err := fetch(ctx, part)
			if err != nil {
				fail(err)
				break
			}
			data = fetched
		}
		wg.Add(1)
		go func(part int, data []byte) {
			defer wg.Done()
			if !sequential {
				fetched, err := fetch(ctx, part)
				if err != nil {
					fail(err)
					return
				}
				data = fetched
			}
			version, err := upload(ctx, part, data)
			if err != nil {
				fail(err)
				return
			}
			versions[part] = version
			hashInOrder(part, data)
		}(part, data)
	}
	wg.Wait()
	if failure != nil {
		return nil, failure
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if hashed != n {
		return nil, errArtifactMismatch
	}
	return versions, nil
}

// copyWholeObject copies a single-object file: it is read as one stream, split into parts in
// order, and the parts are uploaded concurrently.
func (s *ObjectStore) copyWholeObject(ctx context.Context, key, version string, size int64,
	upload func(context.Context, int, []byte) (string, error), sum hash.Hash,
) ([]string, error) {
	readCtx, stop := context.WithCancel(ctx)
	defer stop()
	parts := make(chan []byte)
	readErr := make(chan error, 1)
	go func() {
		readErr <- s.readWholeObject(readCtx, key, version, size, func(_ int, data []byte) error {
			select {
			case parts <- data:
				return nil
			case <-readCtx.Done():
				return readCtx.Err()
			}
		})
		close(parts)
	}()
	fetch := func(ctx context.Context, _ int) ([]byte, error) {
		select {
		case data, ok := <-parts:
			if !ok {
				if err := <-readErr; err != nil {
					return nil, err
				}
				return nil, errArtifactMismatch
			}
			return data, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	versions, err := copyParts(ctx, objectPartCount(size), copyParallelism, true, fetch, upload, sum)
	if err != nil {
		return nil, err
	}
	// The reader still checks that the object ends exactly after the last part.
	if err := <-readErr; err != nil {
		return nil, errArtifactMismatch
	}
	return versions, nil
}

func (s *ObjectStore) openVersion(ctx context.Context, key, version string, size int64) (io.ReadCloser, error) {
	obj, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key), VersionId: aws.String(version)})
	if err != nil {
		return nil, objectError(err)
	}
	if aws.ToString(obj.VersionId) != version || obj.ContentLength == nil || *obj.ContentLength != size {
		_ = obj.Body.Close()
		return nil, errArtifactMismatch
	}
	return obj.Body, nil
}

// readWholeObject splits one verified single-object file into upload-sized parts.
func (s *ObjectStore) readWholeObject(ctx context.Context, key, version string, size int64, emit func(int, []byte) error) error {
	body, err := s.openVersion(ctx, key, version, size)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	reader := contextReader{ctx, body}
	for part := range objectPartCount(size) {
		data := make([]byte, objectPartSize(size, part))
		if _, err := io.ReadFull(reader, data); err != nil {
			return errArtifactMismatch
		}
		if err := emit(part, data); err != nil {
			return err
		}
	}
	return expectEOF(reader)
}

// readChunk reads one part of a chunked file from the exact version the receipt names.
func (s *ObjectStore) readChunk(ctx context.Context, source objectReceipt, index int, file appspec.ArtifactFile, part int) ([]byte, error) {
	partSize := objectPartSize(file.Size, part)
	body, err := s.openVersion(ctx, source.partKey(index, file, part), source.Parts[index][part], partSize)
	if err != nil {
		return nil, err
	}
	defer func() { _ = body.Close() }()
	data := make([]byte, partSize)
	reader := contextReader{ctx, body}
	if _, err := io.ReadFull(reader, data); err != nil {
		return nil, errArtifactMismatch
	}
	if err := expectEOF(reader); err != nil {
		return nil, err
	}
	return data, nil
}

func expectEOF(r io.Reader) error {
	var extra [1]byte
	if n, err := r.Read(extra[:]); n != 0 || (err != nil && !errors.Is(err, io.EOF)) {
		return errArtifactMismatch
	}
	return nil
}

// putPart writes one part with its SHA-256 checksum, so the store refuses altered bytes, and
// adds the bytes to the running file hash.
func (s *ObjectStore) putPart(ctx context.Context, key string, data []byte, sum hash.Hash) (string, error) {
	version, err := s.uploadPart(ctx, key, data)
	if err != nil {
		return "", err
	}
	_, _ = sum.Write(data)
	return version, nil
}

// uploadPart writes one part with its SHA-256 checksum, so the store refuses altered bytes.
func (s *ObjectStore) uploadPart(ctx context.Context, key string, data []byte) (string, error) {
	digest := sha256.Sum256(data)
	checksum := base64.StdEncoding.EncodeToString(digest[:])
	out, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(s.bucket), Key: aws.String(key), Body: bytes.NewReader(data),
		ContentLength: aws.Int64(int64(len(data))), ChecksumSHA256: aws.String(checksum),
	})
	if err != nil {
		return "", err
	}
	version := aws.ToString(out.VersionId)
	if !immutableVersion(version) {
		return "", errors.New("placement store has no immutable object version")
	}
	return version, nil
}

// DeleteBundle removes every object version of one copied bundle (a placement copy being cleaned
// up). The completion receipt goes first, so an interrupted delete never leaves a bundle that
// still looks complete. Deleting a missing bundle is a no-op.
func (s *ObjectStore) DeleteBundle(ctx context.Context, prefix string) error {
	// Only an exact release bundle prefix, rebuilt from its validated parts, can be deleted.
	parts := strings.Split(strings.TrimSuffix(prefix, "/"), "/")
	if len(parts) != 4 || !strings.HasSuffix(prefix, "/") {
		return errors.New("artifacts: not a release bundle prefix")
	}
	if want, err := objectPrefix(parts[1], parts[2], parts[3]); err != nil || want != prefix {
		return errors.New("artifacts: not a release bundle prefix")
	}
	receipt := prefix + "complete.json"
	if err := s.deleteVersions(ctx, receipt); err != nil {
		return fmt.Errorf("delete bundle receipt: %w", err)
	}
	return s.deleteVersions(ctx, prefix)
}

// deleteVersions deletes every version of every object whose key starts with prefix.
func (s *ObjectStore) deleteVersions(ctx context.Context, prefix string) error {
	_, err := s.deleteVersionsCount(ctx, prefix)
	return err
}

func (s *ObjectStore) deleteVersionsCount(ctx context.Context, prefix string) (int, error) {
	removed := 0
	pages := s3.NewListObjectVersionsPaginator(s.client, &s3.ListObjectVersionsInput{Bucket: aws.String(s.bucket), Prefix: aws.String(prefix)})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return removed, err
		}
		for _, v := range page.Versions {
			if _, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(s.bucket), Key: v.Key, VersionId: v.VersionId}); err != nil {
				return removed, err
			}
			removed++
		}
		for _, m := range page.DeleteMarkers {
			if _, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(s.bucket), Key: m.Key, VersionId: m.VersionId}); err != nil {
				return removed, err
			}
			removed++
		}
	}
	return removed, nil
}
