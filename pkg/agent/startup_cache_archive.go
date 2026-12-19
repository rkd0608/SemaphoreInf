package agent

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// A startup cache archive is a zstd-compressed tar. Its first entry is a manifest of every
// file with its size and SHA-256; the files follow in the manifest's order. The capture reads
// a directory the app could write, so it follows no link out of it (os.Root), reads only
// regular files and directories, and never reads more than it recorded. The extract writes
// only regular files and directories under its root, checks every file against the manifest,
// and makes the tree writable inside the container (the app's user is not known, and Docker
// may remap user namespaces), so FlashInfer and Triton can add entries and take locks.

const (
	// startupCacheManifestName is the reserved first entry. A file of that name at the top of
	// the cache is not captured.
	startupCacheManifestName = ".semaphore-startup-cache.json"
	// MaxStartupCacheFiles bounds one cache.
	MaxStartupCacheFiles = 500_000
	maxManifestBytes     = 128 << 20
)

var (
	// ErrStartupCacheTooLarge means the cache exceeds the spec's max_bytes; nothing is captured.
	ErrStartupCacheTooLarge = errors.New("startup cache: larger than max_bytes")
	// ErrStartupCacheCorrupt means an archive does not match its manifest.
	ErrStartupCacheCorrupt = errors.New("startup cache: archive does not match its manifest")
)

// StartupCacheFile is one file of a cache.
type StartupCacheFile struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Exec   bool   `json:"exec,omitempty"`
}

// StartupCacheManifest lists a cache's directories and files.
type StartupCacheManifest struct {
	Format       int                `json:"format_version"`
	Dirs         []string           `json:"dirs,omitempty"`
	Files        []StartupCacheFile `json:"files"`
	ContentBytes int64              `json:"content_bytes"`
}

// Digest is the SHA-256 of the manifest's JSON, as registered with the cache.
func (m StartupCacheManifest) Digest() (string, error) {
	data, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

// scanStartupCache lists dir without following links. Sizes are summed first, so an
// oversized cache is refused before any byte is read.
func scanStartupCache(ctx context.Context, root *os.Root, limit int64) (StartupCacheManifest, error) {
	m := StartupCacheManifest{Format: StartupCacheFormat, Files: []StartupCacheFile{}}
	err := fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if name == "." || name == startupCacheManifestName {
			return nil
		}
		if !validCacheEntry(name) {
			// A name extraction would refuse (a backslash, a NUL) is never archived: one such
			// file would make every later restore of the cache fail.
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		switch {
		case d.IsDir():
			m.Dirs = append(m.Dirs, name)
		case d.Type().IsRegular():
			info, err := d.Info()
			if err != nil {
				return err
			}
			m.ContentBytes += info.Size()
			if m.ContentBytes > limit {
				return ErrStartupCacheTooLarge
			}
			m.Files = append(m.Files, StartupCacheFile{Path: name, Size: info.Size(), Exec: info.Mode().Perm()&0o111 != 0})
		default:
			// Links, devices, sockets and pipes are not cache content.
		}
		if len(m.Files)+len(m.Dirs) > MaxStartupCacheFiles {
			return fmt.Errorf("startup cache: more than %d entries", MaxStartupCacheFiles)
		}
		return nil
	})
	return m, err
}

// hashStartupCacheFile reads exactly the recorded size of one file through root.
func hashStartupCacheFile(root *os.Root, f *StartupCacheFile, out io.Writer) error {
	file, err := root.Open(f.Path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != f.Size {
		return fmt.Errorf("startup cache: %s changed during capture", f.Path)
	}
	h := sha256.New()
	if _, err := io.CopyN(io.MultiWriter(h, out), file, f.Size); err != nil {
		return fmt.Errorf("startup cache: read %s: %w", f.Path, err)
	}
	f.SHA256 = hex.EncodeToString(h.Sum(nil))
	return nil
}

// CaptureStartupCache writes the cache under dir to out as a zstd tar and returns its
// manifest. It refuses a cache larger than limit before reading any file.
func CaptureStartupCache(ctx context.Context, dir string, out io.Writer, limit int64) (StartupCacheManifest, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return StartupCacheManifest{}, fmt.Errorf("startup cache: open %w", err)
	}
	defer func() { _ = root.Close() }()
	m, err := scanStartupCache(ctx, root, limit)
	if err != nil {
		return StartupCacheManifest{}, err
	}
	// The manifest needs every hash, and it comes first: hash in one pass, then write.
	for i := range m.Files {
		if err := ctx.Err(); err != nil {
			return StartupCacheManifest{}, err
		}
		if err := hashStartupCacheFile(root, &m.Files[i], io.Discard); err != nil {
			return StartupCacheManifest{}, err
		}
	}
	manifest, err := json.Marshal(m)
	if err != nil {
		return StartupCacheManifest{}, err
	}
	zw, err := zstd.NewWriter(out, zstd.WithEncoderLevel(zstd.SpeedDefault))
	if err != nil {
		return StartupCacheManifest{}, err
	}
	tw := tar.NewWriter(zw)
	if err := writeTarFile(tw, startupCacheManifestName, int64(len(manifest)), 0o644, strings.NewReader(string(manifest))); err != nil {
		return StartupCacheManifest{}, err
	}
	for _, d := range m.Dirs {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: d + "/", Mode: 0o755, Format: tar.FormatPAX}); err != nil {
			return StartupCacheManifest{}, err
		}
	}
	for _, f := range m.Files {
		if err := ctx.Err(); err != nil {
			return StartupCacheManifest{}, err
		}
		if err := writeCapturedFile(tw, root, f); err != nil {
			return StartupCacheManifest{}, err
		}
	}
	if err := tw.Close(); err != nil {
		return StartupCacheManifest{}, err
	}
	if err := zw.Close(); err != nil {
		return StartupCacheManifest{}, err
	}
	return m, nil
}

func writeCapturedFile(tw *tar.Writer, root *os.Root, f StartupCacheFile) error {
	mode := int64(0o644)
	if f.Exec {
		mode = 0o755
	}
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: f.Path, Size: f.Size, Mode: mode, Format: tar.FormatPAX}); err != nil {
		return err
	}
	again := f
	if err := hashStartupCacheFile(root, &again, tw); err != nil {
		return err
	}
	if again.SHA256 != f.SHA256 {
		return fmt.Errorf("startup cache: %s changed during capture", f.Path)
	}
	return nil
}

func writeTarFile(tw *tar.Writer, name string, size, mode int64, r io.Reader) error {
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Size: size, Mode: mode, Format: tar.FormatPAX}); err != nil {
		return err
	}
	_, err := io.CopyN(tw, r, size)
	return err
}

// ExtractStartupCache restores an archive into the empty directory dir. Every entry must be
// in the manifest, in order, with its exact size and SHA-256, and the content may not pass
// limit bytes. dir and its tree are made writable for any container user.
func ExtractStartupCache(ctx context.Context, in io.Reader, dir string, limit int64) (StartupCacheManifest, error) {
	zr, err := zstd.NewReader(in, zstd.WithDecoderConcurrency(0), zstd.WithDecoderMaxMemory(1<<30))
	if err != nil {
		return StartupCacheManifest{}, err
	}
	defer zr.Close()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return StartupCacheManifest{}, fmt.Errorf("startup cache: open %w", err)
	}
	defer func() { _ = root.Close() }()
	tr := tar.NewReader(zr)
	m, err := readStartupManifest(tr, limit)
	if err != nil {
		return StartupCacheManifest{}, err
	}
	dirs := map[string]bool{}
	for _, d := range m.Dirs {
		dirs[d] = true
	}
	next := 0
	for {
		if err := ctx.Err(); err != nil {
			return StartupCacheManifest{}, err
		}
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return StartupCacheManifest{}, ErrStartupCacheCorrupt
		}
		switch h.Typeflag {
		case tar.TypeDir:
			name := strings.TrimSuffix(h.Name, "/")
			if !dirs[name] || !validCacheEntry(name) {
				return StartupCacheManifest{}, ErrStartupCacheCorrupt
			}
			if err := root.MkdirAll(name, 0o777); err != nil {
				return StartupCacheManifest{}, err
			}
			if err := root.Chmod(name, 0o777); err != nil {
				return StartupCacheManifest{}, err
			}
		case tar.TypeReg:
			if next >= len(m.Files) || m.Files[next].Path != h.Name || m.Files[next].Size != h.Size {
				return StartupCacheManifest{}, ErrStartupCacheCorrupt
			}
			if err := extractCacheFile(root, m.Files[next], tr); err != nil {
				return StartupCacheManifest{}, err
			}
			next++
		default:
			return StartupCacheManifest{}, ErrStartupCacheCorrupt
		}
	}
	if next != len(m.Files) {
		return StartupCacheManifest{}, ErrStartupCacheCorrupt
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		return StartupCacheManifest{}, err
	}
	return m, nil
}

func readStartupManifest(tr *tar.Reader, limit int64) (StartupCacheManifest, error) {
	h, err := tr.Next()
	if err != nil || h.Typeflag != tar.TypeReg || h.Name != startupCacheManifestName || h.Size <= 0 || h.Size > maxManifestBytes {
		return StartupCacheManifest{}, ErrStartupCacheCorrupt
	}
	var m StartupCacheManifest
	decoder := json.NewDecoder(io.LimitReader(tr, h.Size))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&m); err != nil || m.Format != StartupCacheFormat {
		return StartupCacheManifest{}, ErrStartupCacheCorrupt
	}
	if len(m.Files)+len(m.Dirs) > MaxStartupCacheFiles {
		return StartupCacheManifest{}, ErrStartupCacheCorrupt
	}
	var total int64
	for _, f := range m.Files {
		if !validCacheEntry(f.Path) || f.Size < 0 || !hex64.MatchString(f.SHA256) {
			return StartupCacheManifest{}, ErrStartupCacheCorrupt
		}
		total += f.Size
	}
	if total != m.ContentBytes || total > limit {
		return StartupCacheManifest{}, ErrStartupCacheTooLarge
	}
	return m, nil
}

func validCacheEntry(name string) bool {
	return name != "" && name != startupCacheManifestName && fs.ValidPath(name) && path.Clean(name) == name &&
		!strings.ContainsAny(name, "\\\x00")
}

func extractCacheFile(root *os.Root, f StartupCacheFile, r io.Reader) error {
	if dir := path.Dir(f.Path); dir != "." {
		if err := root.MkdirAll(dir, 0o777); err != nil {
			return err
		}
	}
	mode := os.FileMode(0o666)
	if f.Exec {
		mode = 0o777
	}
	out, err := root.OpenFile(f.Path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return fmt.Errorf("startup cache: create %s: %w", f.Path, err)
	}
	h := sha256.New()
	_, copyErr := io.CopyN(io.MultiWriter(out, h), r, f.Size)
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil || hex.EncodeToString(h.Sum(nil)) != f.SHA256 {
		return ErrStartupCacheCorrupt
	}
	// The umask may have narrowed the create mode; the container user needs write access.
	return root.Chmod(f.Path, mode)
}
