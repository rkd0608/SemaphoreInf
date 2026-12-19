package snapshot

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// manifestFile is the manifest's name inside a snapshot directory.
const manifestFile = "manifest.json"

// Store keeps snapshots on the host's local disk: <root>/<key>/manifest.json beside the CRIU
// image (criu/) and the container's writable-layer diff (rootfs-diff.tar). A snapshot is
// written into a staging directory and renamed into place only after its manifest is
// complete, so a crash never leaves a half snapshot under a key.
type Store struct {
	Root string
}

// ErrNotFound means no snapshot is stored under the key.
var ErrNotFound = errors.New("snapshot: not found")

// Stage creates an empty staging directory for one checkpoint.
func (s Store) Stage() (string, error) {
	if s.Root == "" {
		return "", errors.New("snapshot: store has no root")
	}
	if err := os.MkdirAll(s.Root, 0o700); err != nil {
		return "", fmt.Errorf("snapshot: create store root: %w", err)
	}
	dir, err := os.MkdirTemp(s.Root, ".staging-")
	if err != nil {
		return "", fmt.Errorf("snapshot: create staging directory: %w", err)
	}
	return dir, nil
}

// Dir is the directory a committed snapshot lives in.
func (s Store) Dir(key string) (string, error) {
	if !keyRE.MatchString(key) {
		return "", fmt.Errorf("snapshot: key %q is not 64 hex characters", key)
	}
	return filepath.Join(s.Root, key), nil
}

// Commit hashes every file in the staging directory into the manifest, writes the manifest
// and moves the directory under the manifest's key, replacing any older snapshot there.
func (s Store) Commit(staging string, m Manifest) (Manifest, error) {
	dir, err := s.Dir(m.Key)
	if err != nil {
		return Manifest{}, err
	}
	if filepath.Dir(filepath.Clean(staging)) != filepath.Clean(s.Root) {
		return Manifest{}, fmt.Errorf("snapshot: staging %q is not inside the store", staging)
	}
	files, total, err := hashTree(staging)
	if err != nil {
		return Manifest{}, err
	}
	m.Schema = ManifestSchema
	m.Files = sortedFiles(files)
	m.TotalBytes = total
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return Manifest{}, fmt.Errorf("snapshot: encode manifest: %w", err)
	}
	if err := os.WriteFile(filepath.Join(staging, manifestFile), data, 0o600); err != nil {
		return Manifest{}, fmt.Errorf("snapshot: write manifest: %w", err)
	}
	// Swap: move an older snapshot aside, rename the new one in, then drop the old one. A
	// failed rename puts the old snapshot back, so the key never points at nothing or at half.
	aside := ""
	if _, err := os.Lstat(dir); err == nil {
		aside = filepath.Join(s.Root, ".replaced-"+filepath.Base(staging))
		if err := os.Rename(dir, aside); err != nil {
			return Manifest{}, fmt.Errorf("snapshot: move older snapshot aside: %w", err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Manifest{}, fmt.Errorf("snapshot: stat older snapshot: %w", err)
	}
	if err := os.Rename(staging, dir); err != nil {
		if aside != "" {
			_ = os.Rename(aside, dir)
		}
		return Manifest{}, fmt.Errorf("snapshot: commit: %w", err)
	}
	if aside != "" {
		_ = os.RemoveAll(aside)
	}
	return m, nil
}

// Get reads a committed snapshot's manifest.
func (s Store) Get(key string) (Manifest, error) {
	dir, err := s.Dir(key)
	if err != nil {
		return Manifest{}, err
	}
	data, err := os.ReadFile(filepath.Join(dir, manifestFile))
	if errors.Is(err, fs.ErrNotExist) {
		return Manifest{}, ErrNotFound
	}
	if err != nil {
		return Manifest{}, fmt.Errorf("snapshot: read manifest: %w", err)
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return Manifest{}, fmt.Errorf("snapshot: decode manifest: %w", err)
	}
	if m.Key != key {
		return Manifest{}, fmt.Errorf("snapshot: manifest key %q differs from its directory %q", m.Key, key)
	}
	return m, nil
}

// Check confirms every listed file exists with its recorded size and, when hash is true, its
// recorded SHA-256. Hashing reads the whole snapshot, so a restore path checks sizes only and
// leaves hashing to the download path (ADR-153 artifacts).
func (s Store) Check(m Manifest, hash bool) error {
	dir, err := s.Dir(m.Key)
	if err != nil {
		return err
	}
	for _, f := range m.Files {
		p, err := within(dir, f.Path)
		if err != nil {
			return err
		}
		info, err := os.Lstat(p)
		if err != nil {
			return fmt.Errorf("snapshot: %s: %w", f.Path, err)
		}
		if !info.Mode().IsRegular() || info.Size() != f.Size {
			return fmt.Errorf("snapshot: %s is not the recorded %d-byte file", f.Path, f.Size)
		}
		if hash {
			sum, err := fileSHA256(p)
			if err != nil {
				return err
			}
			if sum != f.SHA256 {
				return fmt.Errorf("snapshot: %s hash differs from the manifest", f.Path)
			}
		}
	}
	return nil
}

// Delete removes a committed snapshot. A missing snapshot is not an error.
func (s Store) Delete(key string) error {
	dir, err := s.Dir(key)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("snapshot: delete %s: %w", key, err)
	}
	return nil
}

// within joins a manifest-relative path to dir and refuses one that escapes it.
func within(dir, rel string) (string, error) {
	if rel == "" || filepath.IsAbs(rel) || strings.HasPrefix(filepath.Clean(rel), "..") {
		return "", fmt.Errorf("snapshot: file path %q escapes the snapshot", rel)
	}
	return filepath.Join(dir, filepath.Clean(rel)), nil
}

// hashTree lists every regular file under root with its size and SHA-256. Anything other than
// a directory or regular file (a link, a device) is refused: CRIU images contain neither.
func hashTree(root string) ([]FileEntry, int64, error) {
	var files []FileEntry
	var total int64
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		if rel == manifestFile || rel == controlTokenFile {
			return nil // the control token is kept out of the manifest
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("snapshot: %s is not a regular file", rel)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		sum, err := fileSHA256(p)
		if err != nil {
			return err
		}
		files = append(files, FileEntry{Path: filepath.ToSlash(rel), Size: info.Size(), SHA256: sum})
		total += info.Size()
		return nil
	})
	if err != nil {
		return nil, 0, fmt.Errorf("snapshot: hash staging: %w", err)
	}
	return files, total, nil
}

func fileSHA256(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", fmt.Errorf("snapshot: open %s: %w", p, err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("snapshot: hash %s: %w", p, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
