package appartifact

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// blobDirectory holds one organization's downloaded files by content hash. It is not a valid
// app name, so it cannot collide with an app's bundle directory beside it.
const blobDirectory = ".blobs"

// PrepareReport says how a bundle's files were obtained. Empty files count but add no bytes.
type PrepareReport struct {
	Downloaded      int   `json:"downloaded_files"`
	DownloadedBytes int64 `json:"downloaded_bytes"`
	Reused          int   `json:"reused_files"`
	ReusedBytes     int64 `json:"reused_bytes"`
}

// blobStore is the content-addressed file store of one organization. A bundle file and its
// stored copy are hard links to the same read-only bytes, so an unchanged file is downloaded
// once however many manifests of that organization name it. Files never cross organizations.
type blobStore struct{ dir string }

// blobs opens the organization's file store, creating it on first use.
func (s *LocalStore) blobs(org string) (blobStore, error) {
	if !organizationID.MatchString(org) {
		return blobStore{}, errors.New("artifacts: invalid organization")
	}
	dir := filepath.Join(s.root, org, blobDirectory)
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return blobStore{}, fmt.Errorf("artifacts: create file store: %w", err)
	}
	if err := checkDir(dir, true); err != nil {
		return blobStore{}, err
	}
	return blobStore{dir: dir}, nil
}

func (b blobStore) path(file appspec.ArtifactFile) (string, error) {
	name := strings.TrimPrefix(file.SHA256, "sha256:")
	if !bundleID.MatchString(name) {
		return "", errors.New("artifacts: invalid file digest")
	}
	return filepath.Join(b.dir, name), nil
}

// reuse links the stored copy into the bundle and verifies the linked bytes. A missing copy
// reports false. A copy that is not the declared read-only bytes is removed and reports
// false, so the caller downloads a fresh one and a corrupt copy is never served again.
func (b blobStore) reuse(ctx context.Context, payload string, file appspec.ArtifactFile) (bool, error) {
	blob, err := b.path(file)
	if err != nil {
		return false, err
	}
	name := filepath.Join(payload, filepath.FromSlash(file.Path))
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return false, err
	}
	if err := os.Link(blob, name); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("artifacts: link stored file: %w", err)
	}
	if err := verifyStoredFile(ctx, payload, file); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return false, ctxErr
		}
		if err := errors.Join(os.Remove(name), os.Remove(blob)); err != nil {
			return false, fmt.Errorf("artifacts: discard corrupt stored file: %w", err)
		}
		return false, nil
	}
	return true, nil
}

func verifyStoredFile(ctx context.Context, payload string, file appspec.ArtifactFile) error {
	root, err := os.OpenRoot(payload)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if info, err := root.Lstat(file.Path); err != nil || info.Mode().Perm() != 0o444 {
		return errors.New("artifacts: stored file is not read-only")
	}
	return checkArtifact(ctx, root, file, io.Discard)
}

// keep stores a freshly downloaded and verified bundle file for later manifests. Another
// preparer may have stored the same bytes first; either copy is equally good.
func (b blobStore) keep(payload string, file appspec.ArtifactFile) error {
	blob, err := b.path(file)
	if err != nil {
		return err
	}
	err = os.Link(filepath.Join(payload, filepath.FromSlash(file.Path)), blob)
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("artifacts: store downloaded file: %w", err)
	}
	return nil
}

// materialize fills the staged payload: each file is reused from the organization's store
// when present and intact, and otherwise downloaded through a resumable partial, verified and
// stored. Files are prepared concurrently and their parts share a bounded number of download
// streams. Partials of files this manifest does not name are reaped first.
func (b blobStore) materialize(ctx context.Context, client *http.Client, payload string, files []appspec.ArtifactFile, grants *grantSet) (PrepareReport, error) {
	var (
		report PrepareReport
		mu     sync.Mutex
	)
	streams := make(chan struct{}, weightDownloadStreams)
	// Files with the same contents are prepared one after another: the first stores the copy
	// and the rest link it, instead of downloading the same bytes twice or racing to discard a
	// corrupt stored copy.
	same := map[string]*sync.Mutex{}
	keep := map[string]bool{}
	for _, f := range files {
		if same[f.SHA256] == nil {
			same[f.SHA256] = &sync.Mutex{}
		}
		keep[strings.TrimPrefix(f.SHA256, "sha256:")] = true
	}
	if err := b.reapPartials(keep); err != nil {
		return report, err
	}
	err := runBounded(ctx, len(files), weightDownloadFiles, func(ctx context.Context, i int) error {
		file := files[i]
		lock := same[file.SHA256]
		lock.Lock()
		defer lock.Unlock()
		reused, err := b.reuse(ctx, payload, file)
		if err != nil {
			return fmt.Errorf("prepare artifact %s: %w", file.Path, err)
		}
		if !reused {
			grant := func(ctx context.Context, part, stale int) (ObjectGrant, int, error) {
				return grants.partAt(ctx, i, part, stale)
			}
			if reused, err = b.download(ctx, client, payload, file, grants.parted(i), grant, streams); err != nil {
				return fmt.Errorf("prepare artifact %s: %w", file.Path, err)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		if reused {
			report.Reused++
			report.ReusedBytes += file.Size
		} else {
			report.Downloaded++
			report.DownloadedBytes += file.Size
		}
		return nil
	})
	return report, err
}
