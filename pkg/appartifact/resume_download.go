package appartifact

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// A worker's weight download can outlive one set of signed grants (10 minutes) and can fail part
// way. Grants come from a GrantSource that is re-signed by age and again when the object store
// refuses one (403), and the file is written into the organization's file store as a partial
// that survives a failed attempt: parts that landed are kept with a mark each, the next attempt
// fetches only the parts still missing, and the whole file is re-hashed from disk and checked
// against its manifest digest before it is kept. A partial that fails that check is discarded.
//
// Marks are written after each part's bytes without an fsync per part, so a host crash can keep
// a mark for bytes that never reached the disk; the final SHA-256 check refuses such a file and
// the partial is discarded, costing one full download, never a corrupt mount.

// partialDirectory holds partly downloaded files inside the organization's file store. Its name
// is not a file digest, so it never collides with a stored file.
const partialDirectory = ".partial"

// partMarksSuffix names the file of per-part marks beside a partial.
const partMarksSuffix = ".parts"

// WorkerGrantRefresh is how old a worker's download grants may get before the next fetch re-signs
// them; grants live at most ten minutes (objectGrantTTL).
const WorkerGrantRefresh = 8 * time.Minute

var (
	// partAttempts bounds the fetches of one part within one download attempt.
	partAttempts = 4
	// partRetryBackoff is the first wait between fetches of a part; it doubles each time.
	partRetryBackoff = time.Second
)

var (
	// errGrantRefused is the object store refusing a signed request, usually an expired grant.
	errGrantRefused = errors.New("artifact download grant was refused")
	// errDownloadPermanent marks a fetch failure that another attempt cannot fix.
	errDownloadPermanent = errors.New("artifact download cannot be retried")
)

// partGrant returns the grant for one part and the signing generation it came from. A stale
// generation of 0 or more asks for a re-signing first unless a newer one already happened.
type partGrant func(ctx context.Context, part, stale int) (ObjectGrant, int, error)

// newGrantSet signs the first grant set for files from source.
func newGrantSet(ctx context.Context, files []appspec.ArtifactFile, source GrantSource, refreshAfter time.Duration) (*grantSet, error) {
	g := &grantSet{source: source, refreshAfter: refreshAfter, files: files}
	if err := g.sign(ctx); err != nil {
		return nil, err
	}
	return g, nil
}

// partAt is part with a forced re-signing when the caller's grant generation is the newest.
func (g *grantSet) partAt(ctx context.Context, file, part, stale int) (ObjectGrant, int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if (stale >= 0 && stale == g.generation) || (g.refreshAfter > 0 && time.Since(g.signedAt) >= g.refreshAfter) {
		if err := g.sign(ctx); err != nil {
			return ObjectGrant{}, 0, err
		}
	}
	grant := g.grants[file]
	if len(grant.Parts) == 0 {
		return grant, g.generation, nil
	}
	return grant.Parts[part], g.generation, nil
}

func fixedPartGrant(grant ObjectGrant) partGrant {
	return func(_ context.Context, part, _ int) (ObjectGrant, int, error) {
		if len(grant.Parts) == 0 {
			return grant, 0, nil
		}
		return grant.Parts[part], 0, nil
	}
}

// partSizes is the size of each fetch of a file: one per part, or the whole file.
func partSizes(file appspec.ArtifactFile, parted bool) []int64 {
	if !parted {
		return []int64{file.Size}
	}
	sizes := make([]int64, objectPartCount(file.Size))
	for i := range sizes {
		sizes[i] = objectPartSize(file.Size, i)
	}
	return sizes
}

// fetchParts downloads the parts not yet in have into output at their offsets, each holding one
// of streams while it downloads, hashes every part in order from disk (kept ones included), and
// checks the file's SHA-256. landed is called after each newly written part.
func fetchParts(ctx context.Context, client *http.Client, output *os.File, file appspec.ArtifactFile, sizes []int64,
	have []bool, grant partGrant, streams chan struct{}, landed func(int) error,
) error {
	hash, done, hashed := sha256.New(), make(chan int, len(sizes)), make(chan error, 1)
	go func() { hashed <- hashInOrder(ctx, hash, output, sizes, done) }()
	for i, ok := range have {
		if ok {
			done <- i
		}
	}
	// At most one goroutine per stream: a large file no longer starts one per part up front.
	err := runBounded(ctx, len(sizes), max(1, cap(streams)), func(ctx context.Context, i int) error {
		if have[i] {
			return nil
		}
		select {
		case streams <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
		defer func() { <-streams }()
		if err := fetchPart(ctx, client, output, i, sizes[i], grant); err != nil {
			return err
		}
		if landed != nil {
			if err := landed(i); err != nil {
				return err
			}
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
}

// fetchPart fetches one part, retrying transient failures with backoff and re-signing the grants
// once per refusal. A failure to sign is returned at once: retrying cannot fix it.
func fetchPart(ctx context.Context, client *http.Client, output *os.File, part int, size int64, grant partGrant) error {
	stale := -1
	var err error
	for attempt := range max(1, partAttempts) {
		if attempt > 0 {
			select {
			case <-time.After(partRetryBackoff << (attempt - 1)):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		g, generation, signErr := grant(ctx, part, stale)
		if signErr != nil {
			return signErr
		}
		w := progressWriter(ctx, io.NewOffsetWriter(output, int64(part)*ObjectChunkBytes))
		err = downloadObject(ctx, client, g, size, w)
		if err == nil || ctx.Err() != nil || errors.Is(err, errDownloadPermanent) {
			return err
		}
		stale = -1
		if errors.Is(err, errGrantRefused) {
			stale = generation
		}
	}
	return err
}

// download fetches one file into the organization's file store through a resumable partial and
// links the verified copy into the payload. It reports true when another preparer stored the
// same bytes first and they were reused instead.
func (b blobStore) download(ctx context.Context, client *http.Client, payload string, file appspec.ArtifactFile,
	parted bool, grant partGrant, streams chan struct{},
) (bool, error) {
	blob, err := b.path(file)
	if err != nil {
		return false, err
	}
	dir := filepath.Join(b.dir, partialDirectory)
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return false, fmt.Errorf("artifacts: create partial store: %w", err)
	}
	if err := checkDir(dir, true); err != nil {
		return false, err
	}
	name := filepath.Join(dir, filepath.Base(blob))
	output, err := openLockedPartial(ctx, name)
	if err != nil {
		return false, err
	}
	defer func() { _ = output.Close() }()
	if reused, err := b.reuse(ctx, payload, file); err != nil || reused {
		return reused, err
	}
	if info, err := output.Stat(); err != nil || !info.Mode().IsRegular() {
		return false, errors.New("artifacts: partial download is not a regular file")
	}
	if err := output.Truncate(file.Size); err != nil {
		return false, fmt.Errorf("artifacts: size partial download: %w", err)
	}
	sizes := partSizes(file, parted)
	marks, have, err := openPartMarks(name+partMarksSuffix, len(sizes))
	if err != nil {
		return false, err
	}
	defer func() { _ = marks.Close() }()
	reportResumed(ctx, have, sizes)
	err = fetchParts(ctx, client, output, file, sizes, have, grant, streams, func(i int) error {
		_, err := marks.WriteAt([]byte{1}, int64(i))
		return err
	})
	if errors.Is(err, errArtifactMismatch) {
		// The kept bytes are not the manifest's file: start over next time.
		return false, errors.Join(err, os.Remove(name), os.Remove(name+partMarksSuffix))
	}
	if err != nil {
		return false, err
	}
	if err := errors.Join(output.Chmod(0o444), output.Sync()); err != nil {
		return false, err
	}
	if err := os.Link(name, blob); err != nil && !errors.Is(err, fs.ErrExist) {
		return false, fmt.Errorf("artifacts: store downloaded file: %w", err)
	}
	if err := errors.Join(os.Remove(name+partMarksSuffix), os.Remove(name)); err != nil {
		return false, fmt.Errorf("artifacts: remove finished partial: %w", err)
	}
	target := filepath.Join(payload, filepath.FromSlash(file.Path))
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return false, err
	}
	if err := os.Link(blob, target); err != nil {
		return false, fmt.Errorf("artifacts: link downloaded file: %w", err)
	}
	return false, nil
}

// reportResumed counts kept parts as progress, so a resumed download reports its true position.
func reportResumed(ctx context.Context, have []bool, sizes []int64) {
	report, _ := ctx.Value(downloadProgressKey{}).(func(int64))
	if report == nil {
		return
	}
	for i, ok := range have {
		if ok && sizes[i] > 0 {
			report(sizes[i])
		}
	}
}

// openPartMarks opens the marks of a partial: one byte per part, 1 when the part landed. Marks
// of a different part count are reset.
func openPartMarks(name string, parts int) (*os.File, []bool, error) {
	marks, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, nil, fmt.Errorf("artifacts: open partial marks: %w", err)
	}
	raw, err := io.ReadAll(io.LimitReader(marks, int64(parts)+1))
	if err == nil && len(raw) != parts {
		raw = make([]byte, parts)
		if err = marks.Truncate(0); err == nil {
			_, err = marks.WriteAt(raw, 0)
		}
	}
	if err != nil {
		_ = marks.Close()
		return nil, nil, fmt.Errorf("artifacts: read partial marks: %w", err)
	}
	have := make([]bool, parts)
	for i, mark := range raw {
		have[i] = mark == 1
	}
	return marks, have, nil
}

// openLockedPartial opens and locks the partial at name. Another process preparing the same bytes
// may hold it; this waits for it, and reopens when that process removed the file meanwhile (it
// finished, and the caller then reuses its stored copy, or it discarded a corrupt partial).
func openLockedPartial(ctx context.Context, name string) (*os.File, error) {
	for {
		output, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			return nil, fmt.Errorf("artifacts: open partial download: %w", err)
		}
		if err := lockFile(ctx, output); err != nil {
			_ = output.Close()
			return nil, err
		}
		held, err := output.Stat()
		if err != nil {
			_ = output.Close()
			return nil, err
		}
		if current, err := os.Lstat(name); err == nil && os.SameFile(held, current) {
			return output, nil
		}
		_ = output.Close()
	}
}

// lockFile takes an exclusive lock on f, waiting while another process holds it. The lock is
// released when f is closed, including when its process dies.
func lockFile(ctx context.Context, f *os.File) error {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return fmt.Errorf("artifacts: lock partial download: %w", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// reapPartials removes partial downloads of files that keep does not name and that no other
// process holds, so abandoned downloads do not fill the worker's disk.
func (b blobStore) reapPartials(keep map[string]bool) error {
	dir := filepath.Join(b.dir, partialDirectory)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasSuffix(name, partMarksSuffix) || keep[name] || !entry.Type().IsRegular() {
			continue
		}
		path := filepath.Join(dir, name)
		f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOFOLLOW, 0)
		if err != nil {
			continue
		}
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			err = errors.Join(os.Remove(path+partMarksSuffix), os.Remove(path))
			if errors.Is(err, fs.ErrNotExist) {
				err = nil
			}
		}
		_ = f.Close()
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("artifacts: reap partial download: %w", err)
		}
	}
	// Marks whose partial is gone.
	for _, entry := range entries {
		name := entry.Name()
		base := strings.TrimSuffix(name, partMarksSuffix)
		if base == name || keep[base] {
			continue
		}
		if _, err := os.Lstat(filepath.Join(dir, base)); errors.Is(err, fs.ErrNotExist) {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
	return nil
}
