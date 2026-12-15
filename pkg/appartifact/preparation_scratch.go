package appartifact

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// WithPreparationScratch serializes operator verification on one disk. Unlike a worker's
// immutable artifact store, this scratch has no serving readers or retained cache. The lock
// survives a process crash until its last holder exits; only then may a successor reap its
// abandoned scratch. Keep the lock inode in place between jobs.
func WithPreparationScratch(ctx context.Context, directory string, prepare func(*LocalStore) error) (err error) {
	if err := checkDir(directory, true); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(directory, ".preparation.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	entries, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), "verification-") {
			if err := os.RemoveAll(filepath.Join(directory, entry.Name())); err != nil {
				return fmt.Errorf("artifacts: abandoned preparation cleanup: %w", err)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	scratch, err := os.MkdirTemp(directory, "verification-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()
	store, err := OpenLocal(scratch)
	if err != nil {
		return err
	}
	return prepare(store)
}

// CheckPreparationSpace refuses before downloading an empty scratch store's manifest.
// It is a preflight, not a reservation against unrelated disk users. ENOSPC during a write
// still fails verification and the caller must remove its scratch on every outcome.
func (s *LocalStore) CheckPreparationSpace(manifest appspec.ArtifactManifest) error {
	if err := manifest.Validate(); err != nil {
		return err
	}
	var disk syscall.Statfs_t
	if err := syscall.Statfs(s.root, &disk); err != nil {
		return err
	}
	available := uint64(disk.Bavail) * uint64(disk.Bsize)
	return checkPreparationCapacity(manifest, available)
}

func checkPreparationCapacity(manifest appspec.ArtifactManifest, available uint64) error {
	var needed uint64 = 256 << 20
	for _, file := range manifest.Files {
		needed += uint64(file.Size)
	}
	if available < needed {
		return fmt.Errorf("artifacts: insufficient preparation disk space: need %d bytes including headroom, have %d", needed, available)
	}
	return nil
}
