package appartifact

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
	"time"
)

// Single-file object transfer for archives that are not revision weights (ADR-153 startup
// caches). The grants are the same signed, versioned object grants weights use; the file is
// fetched part by part in parallel and accepted only at its exact size and SHA-256.

// FetchObjectFile downloads one object (whole, or as its upload parts) to path, which it
// creates or truncates, and verifies size and SHA-256 (64 lowercase hex digits). A file that
// fails verification is removed.
func FetchObjectFile(ctx context.Context, grant ObjectGrant, size int64, sha256Hex, path string) (err error) {
	if size <= 0 || len(sha256Hex) != sha256.Size*2 {
		return errors.New("object file: size and SHA-256 are required")
	}
	parts := []ObjectGrant{grant}
	if len(grant.Parts) != 0 {
		parts = grant.Parts
	}
	if len(parts) != objectPartCount(size) && len(grant.Parts) != 0 {
		return fmt.Errorf("%w: object grant parts do not match the size", errDownloadPermanent)
	}
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			_ = os.Remove(path)
		}
	}()
	client, closeIdle := newObjectClient()
	defer closeIdle()
	if err := fetchObjectParts(ctx, client, grant, parts, size, file); err != nil {
		return err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(h, contextReader{ctx, file})
	if err != nil {
		return err
	}
	if n != size || hex.EncodeToString(h.Sum(nil)) != sha256Hex {
		return errArtifactMismatch
	}
	return nil
}

// fetchObjectParts downloads every part into file at its offset, at most weightDownloadStreams at
// once, and returns the first failure after cancelling the rest.
func fetchObjectParts(ctx context.Context, client *http.Client, grant ObjectGrant, parts []ObjectGrant, size int64, file *os.File) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg    sync.WaitGroup
		once  sync.Once
		first error
		slots = make(chan struct{}, weightDownloadStreams)
	)
	for i, part := range parts {
		offset, length := int64(0), size
		if len(grant.Parts) != 0 {
			offset, length = int64(i)*ObjectChunkBytes, objectPartSize(size, i)
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func() {
			defer func() { <-slots; wg.Done() }()
			if err := downloadObject(ctx, client, part, length, io.NewOffsetWriter(file, offset)); err != nil {
				once.Do(func() { first = err; cancel() })
			}
		}()
	}
	wg.Wait()
	if first != nil {
		return first
	}
	return ctx.Err()
}

// PutObjectChunk uploads one chunk through an upload grant from SignUploadChunk. A replay the
// store already holds (412 on the conditional put) counts as done: completion re-hashes it.
func PutObjectChunk(ctx context.Context, grant UploadGrant, chunk []byte) error {
	u, err := objectURL(grant.URL)
	if err != nil || u.Query().Get("X-Amz-Signature") == "" {
		return errors.New("invalid object upload grant")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, grant.URL, bytes.NewReader(chunk))
	if err != nil {
		return errors.New("invalid object upload request")
	}
	req.Header = grant.Headers.Clone()
	req.ContentLength = int64(len(chunk))
	client, closeIdle := newObjectClient()
	defer closeIdle()
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("object upload failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusPreconditionFailed && grant.Headers.Get("If-None-Match") == "*" {
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("object upload returned HTTP %d", resp.StatusCode)
	}
	return nil
}

// ChunkChecksum is the base64 SHA-256 a chunk's upload grant is signed for.
func ChunkChecksum(chunk []byte) string {
	sum := sha256.Sum256(chunk)
	return base64.StdEncoding.EncodeToString(sum[:])
}
