// Package appartifact publishes and verifies organization-scoped release bundles.
package appartifact

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

var (
	organizationID = regexp.MustCompile(`^org_[a-f0-9]{64}$`)
	bundleID       = regexp.MustCompile(`^[a-f0-9]{64}$`)
	// ErrArtifactIntegrity identifies verified corrupt input without exposing a path or URL.
	ErrArtifactIntegrity = errors.New("artifact size or SHA-256 differs from the manifest")
	errArtifactMismatch  = ErrArtifactIntegrity
)

// LocalStore is an operator-owned directory shared with the local Docker daemon.
// Published bundles are immutable for as long as a revision may use them.
type LocalStore struct{ root string }

func OpenLocal(name string) (*LocalStore, error) {
	if name == "" {
		return nil, errors.New("artifacts: store directory is required")
	}
	name, err := filepath.Abs(name)
	if err != nil {
		return nil, err
	}
	root, err := filepath.EvalSymlinks(name)
	if err != nil {
		return nil, err
	}
	if strings.ContainsAny(root, ",\"\r\n") {
		return nil, errors.New("artifacts: store directory contains Docker mount delimiters")
	}
	if err := checkDir(root, true); err != nil {
		return nil, err
	}
	return &LocalStore{root: root}, nil
}

func checkDir(name string, private bool) error {
	info, err := os.Lstat(name)
	if err != nil {
		return err
	}
	if !info.IsDir() || (private && info.Mode().Perm()&0o077 != 0) {
		return errors.New("artifacts: expected a real directory with private store permissions")
	}
	return nil
}

func (s *LocalStore) bundle(org string, spec appspec.Spec, create bool) (string, string, error) {
	if spec.Artifacts == nil {
		return "", "", errors.New("artifacts: an organization and manifest are required")
	}
	if err := spec.Validate(); err != nil {
		return "", "", err
	}
	digest, err := spec.Artifacts.Digest()
	if err != nil {
		return "", "", err
	}
	bundle, err := s.bundlePath(org, spec.Name, digest, create)
	return bundle, digest, err
}

func (s *LocalStore) bundlePath(org, app, digest string, create bool) (string, error) {
	if !organizationID.MatchString(org) || !appspec.ValidName(app) || !bundleID.MatchString(digest) {
		return "", errors.New("artifacts: invalid organization, app or bundle ID")
	}
	dir := s.root
	for _, part := range []string{org, app} {
		dir = filepath.Join(dir, part)
		if create {
			if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				return "", err
			}
		}
		if err := checkDir(dir, true); err != nil {
			return "", err
		}
	}
	return filepath.Join(dir, digest), nil
}

// Prepare copies declared files into the private store and publishes the completed bundle atomically.
func (s *LocalStore) Prepare(ctx context.Context, org string, spec appspec.Spec, source string) (string, error) {
	if source == "" {
		return "", errors.New("artifacts: source directory is required")
	}
	return s.prepare(ctx, org, spec, func(payload string, files []appspec.ArtifactFile) error {
		input, err := os.OpenRoot(source)
		if err != nil {
			return err
		}
		defer func() { _ = input.Close() }()
		for _, file := range files {
			if err := copyArtifact(ctx, input, payload, file); err != nil {
				return fmt.Errorf("artifacts: prepare %s: %w", file.Path, err)
			}
		}
		return nil
	})
}

func (s *LocalStore) prepare(ctx context.Context, org string, spec appspec.Spec, populate func(string, []appspec.ArtifactFile) error) (string, error) {
	final, digest, err := s.bundle(org, spec, true)
	if err != nil {
		return "", err
	}
	if _, err := os.Lstat(final); !errors.Is(err, fs.ErrNotExist) {
		_, err := s.Verify(ctx, org, spec)
		return digest, err
	}
	stage, err := os.MkdirTemp(filepath.Dir(final), ".preparing-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	if err := populate(filepath.Join(stage, "files"), spec.Artifacts.Files); err != nil {
		return "", err
	}
	if err := saveUploadManifest(stage, *spec.Artifacts); err != nil {
		return "", err
	}
	if err := publish(ctx, stage, final, digest); err != nil {
		// Another publisher can win the race. Reuse only its fully verified result.
		if _, verifyErr := s.Verify(ctx, org, spec); verifyErr != nil {
			return "", errors.Join(err, verifyErr)
		}
	}
	return digest, nil
}

func publish(ctx context.Context, stage, final, digest string) error {
	payload := filepath.Join(stage, "files")
	// Make the mounted tree readable by the image's UID even under a private host umask.
	if err := fs.WalkDir(os.DirFS(payload), ".", func(name string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			return os.Chmod(filepath.Join(payload, name), 0o755)
		}
		return err
	}); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	marker := filepath.Join(stage, "complete")
	// A stopped publish may already have written the marker inside the private stage.
	if err := os.Remove(marker); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.WriteFile(marker, []byte(digest+"\n"), 0o400); err != nil {
		return err
	}
	return os.Rename(stage, final)
}

func copyArtifact(ctx context.Context, source *os.Root, dest string, file appspec.ArtifactFile) error {
	for dir := filepath.Dir(file.Path); dir != "."; dir = filepath.Dir(dir) {
		if info, err := source.Lstat(dir); err != nil || !info.IsDir() {
			return errors.New("artifact parent must be a real directory")
		}
	}
	return writePreparedFile(dest, file, func(output io.Writer) error {
		return checkArtifact(ctx, source, file, output)
	})
}

func writePreparedFile(dest string, file appspec.ArtifactFile, write func(io.Writer) error) error {
	name := filepath.Join(dest, filepath.FromSlash(file.Path))
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return err
	}
	output, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o444)
	if err != nil {
		return err
	}
	if err := write(output); err != nil {
		return errors.Join(err, output.Close())
	}
	return errors.Join(output.Chmod(0o444), output.Sync(), output.Close())
}

// Verify returns the absolute mount source only after checking the marker, tree, and contents.
func (s *LocalStore) Verify(ctx context.Context, org string, spec appspec.Spec) (string, error) {
	bundle, digest, err := s.bundle(org, spec, false)
	if err != nil {
		return "", err
	}
	return verifyBundle(ctx, bundle, digest, *spec.Artifacts)
}

func verifyBundle(ctx context.Context, bundle, digest string, manifest appspec.ArtifactManifest) (string, error) {
	if err := checkDir(bundle, true); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(bundle)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	if err := verifyMarker(root, digest); err != nil {
		return "", err
	}
	source := filepath.Join(bundle, "files")
	if err := checkDir(source, false); err != nil {
		return "", err
	}
	files, err := root.OpenRoot("files")
	if err != nil {
		return "", err
	}
	defer func() { _ = files.Close() }()
	expected := make(map[string]appspec.ArtifactFile, len(manifest.Files))
	dirs := map[string]bool{".": true}
	for _, file := range manifest.Files {
		expected[file.Path] = file
		for dir := filepath.Dir(file.Path); !dirs[dir]; dir = filepath.Dir(dir) {
			dirs[dir] = true
		}
	}
	err = fs.WalkDir(files.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && dirs[name] {
			return ctx.Err()
		}
		file, ok := expected[name]
		if !ok || !entry.Type().IsRegular() {
			return errors.New("artifacts: bundle contains an unexpected entry")
		}
		if err := checkArtifact(ctx, files, file, io.Discard); err != nil {
			return fmt.Errorf("artifacts: verify %s: %w", name, err)
		}
		delete(expected, name)
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(expected) != 0 {
		return "", errors.New("artifacts: bundle is missing manifest files")
	}
	return source, nil
}

func verifyMarker(root *os.Root, digest string) error {
	if info, err := root.Lstat("complete"); err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(digest)+1) {
		return errors.New("artifacts: missing or invalid completion marker")
	}
	markerFile, err := root.OpenFile("complete", os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer func() { _ = markerFile.Close() }()
	marker, err := io.ReadAll(io.LimitReader(markerFile, int64(len(digest)+2)))
	if err != nil || string(marker) != digest+"\n" {
		return errors.New("artifacts: completion marker does not match the manifest")
	}
	return nil
}

func checkArtifact(ctx context.Context, source *os.Root, file appspec.ArtifactFile, output io.Writer) error {
	info, err := source.Lstat(file.Path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != file.Size {
		return errors.New("artifact must be a regular file with the declared size")
	}
	input, err := source.OpenFile(file.Path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer func() { _ = input.Close() }()
	opened, err := input.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return errors.New("artifact changed before reading")
	}
	return verifyFileBytes(ctx, file, input, output)
}

func verifyFileBytes(ctx context.Context, file appspec.ArtifactFile, input io.Reader, output io.Writer) error {
	hash := sha256.New()
	count, err := io.Copy(io.MultiWriter(output, hash), io.LimitReader(contextReader{ctx, input}, file.Size+1))
	if err != nil {
		return err
	}
	if count != file.Size || fmt.Sprintf("sha256:%x", hash.Sum(nil)) != file.SHA256 {
		return errArtifactMismatch
	}
	return nil
}

type contextReader struct {
	ctx context.Context
	io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}
