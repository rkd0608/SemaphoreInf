package buildsource

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/moby/patternmatcher"
	"github.com/moby/patternmatcher/ignorefile"
)

// Snapshot owns private captured bytes. Close releases them. WriteArchive never
// reopens the project, so edits after capture cannot change the submitted bytes.
type Snapshot struct {
	manifest Manifest
	scratch  string
}

func (s *Snapshot) Manifest() Manifest {
	m := s.manifest
	m.Files = slices.Clone(m.Files)
	return m
}

func (s *Snapshot) Close() error { return os.RemoveAll(s.scratch) }

func Capture(ctx context.Context, directory, dockerfile string) (*Snapshot, error) {
	if !validPath(dockerfile) || excluded(dockerfile) {
		return nil, errors.New("Dockerfile must be an allowed relative source path")
	}
	project, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return nil, err
	}
	project, err = filepath.Abs(project)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(project)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	ignorePath := dockerfile + ".dockerignore"
	if _, err := root.Lstat(ignorePath); errors.Is(err, os.ErrNotExist) {
		ignorePath = ".dockerignore"
	}
	ignoreBytes, err := readIgnore(root, ignorePath)
	if err != nil {
		return nil, err
	}
	patterns, err := ignorefile.ReadAll(bytes.NewReader(ignoreBytes))
	if err != nil {
		return nil, err
	}
	matcher, err := patternmatcher.New(patterns)
	if err != nil {
		return nil, err
	}
	scratch, err := os.MkdirTemp("", "sema-source-")
	if err != nil {
		return nil, err
	}
	snapshot := &Snapshot{manifest: Manifest{PolicyVersion: PolicyVersion, Dockerfile: dockerfile}, scratch: scratch}
	success := false
	defer func() {
		if !success {
			_ = snapshot.Close()
		}
	}()
	realScratch, err := filepath.EvalSymlinks(scratch)
	if err != nil {
		return nil, err
	}
	if rel, err := filepath.Rel(project, realScratch); err != nil || filepath.IsLocal(rel) {
		return nil, errors.New("project directory contains private snapshot scratch")
	}
	var total int64
	visited := 0
	var walk func(*os.Root, string) error
	walk = func(current *os.Root, prefix string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		dir, err := current.Open(".")
		if err != nil {
			return err
		}
		defer func() { _ = dir.Close() }()
		for {
			entries, readErr := dir.ReadDir(128)
			for _, entry := range entries {
				visited++
				if visited > 100000 {
					return errors.New("source directory entry limit exceeded")
				}
				name := entry.Name()
				rel := name
				if prefix != "" {
					rel = prefix + "/" + name
				}
				if excluded(rel) {
					continue
				}
				if !validPath(rel) {
					return fmt.Errorf("invalid source path %q", rel)
				}
				ignored, err := matcher.MatchesOrParentMatches(rel)
				if err != nil {
					return err
				}
				info, err := current.Lstat(name)
				if err != nil {
					return err
				}
				if info.IsDir() {
					// Continue through ignored directories to honor later negations.
					child, err := current.OpenRoot(name)
					if err != nil {
						return err
					}
					actual, statErr := child.Stat(".")
					if statErr == nil && !os.SameFile(info, actual) {
						statErr = errors.New("source directory changed during capture")
					}
					if statErr == nil {
						statErr = walk(child, rel)
					}
					err = errors.Join(statErr, child.Close())
					if err != nil {
						return err
					}
					continue
				}
				if ignored && rel != dockerfile && rel != ignorePath {
					continue
				}
				if !info.Mode().IsRegular() || len(snapshot.manifest.Files) >= MaxFiles {
					return errors.New("source requires regular files within the file-count limit")
				}
				if info.Size() > MaxFileBytes || total > MaxTotalBytes-info.Size() {
					return errors.New("source file or total byte limit exceeded")
				}
				file, err := captureFile(ctx, current, name, rel, scratch, info)
				if err != nil {
					return err
				}
				if total > MaxTotalBytes-file.Size {
					return errors.New("source total byte limit exceeded")
				}
				total += file.Size
				if rel == ignorePath && file.SHA256 != digest(ignoreBytes) {
					return errors.New("source ignore file changed during capture")
				}
				snapshot.manifest.Files = append(snapshot.manifest.Files, file)
			}
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			if readErr != nil {
				return readErr
			}
		}
	}
	if err := walk(root, ""); err != nil {
		return nil, err
	}
	slices.SortFunc(snapshot.manifest.Files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	if err := snapshot.manifest.Validate(); err != nil {
		return nil, err
	}
	success = true
	return snapshot, nil
}

func readIgnore(root *os.Root, name string) ([]byte, error) {
	parent, err := openSourceParent(root, name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = parent.Close() }()
	file, err := openRegular(parent, path.Base(name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, 1<<20+1))
	if len(data) > 1<<20 {
		return nil, errors.New("source ignore file exceeds one MiB")
	}
	return data, err
}

func openSourceParent(root *os.Root, name string) (*os.Root, error) {
	current, err := root.OpenRoot(".")
	if err != nil {
		return nil, err
	}
	parts := strings.Split(name, "/")
	for _, part := range parts[:len(parts)-1] {
		info, err := current.Lstat(part)
		if err != nil || !info.IsDir() {
			_ = current.Close()
			return nil, errors.New("source parent must be a real directory")
		}
		child, err := current.OpenRoot(part)
		_ = current.Close()
		if err != nil {
			return nil, err
		}
		actual, err := child.Stat(".")
		if err != nil || !os.SameFile(info, actual) {
			_ = child.Close()
			return nil, errors.New("source directory changed")
		}
		current = child
	}
	return current, nil
}

func captureFile(ctx context.Context, root *os.Root, name, relative, scratch string, expected os.FileInfo) (File, error) {
	input, err := openRegular(root, name)
	if err != nil {
		return File{}, err
	}
	defer func() { _ = input.Close() }()
	before, err := input.Stat()
	if err != nil || !os.SameFile(expected, before) || before.Size() > MaxFileBytes {
		return File{}, errors.New("source file changed or exceeds its byte limit")
	}
	output, err := os.OpenFile(filepath.Join(scratch, fmt.Sprintf("%x", sha256.Sum256([]byte(relative)))),
		os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return File{}, err
	}
	hash := sha256.New()
	count, copyErr := io.Copy(io.MultiWriter(output, hash), io.LimitReader(contextReader{ctx, input}, MaxFileBytes+1))
	after, statErr := input.Stat()
	current, pathErr := root.Lstat(name)
	closeErr := output.Close()
	if err := errors.Join(copyErr, statErr, pathErr, closeErr); err != nil {
		return File{}, err
	}
	if count != before.Size() || count > MaxFileBytes || after.Size() != before.Size() ||
		after.Mode() != before.Mode() || !after.ModTime().Equal(before.ModTime()) ||
		!os.SameFile(before, current) || !current.Mode().IsRegular() {
		return File{}, errors.New("source file changed during capture")
	}
	return File{Path: relative, Size: count, SHA256: fmt.Sprintf("sha256:%x", hash.Sum(nil)), Executable: before.Mode()&0o111 != 0}, nil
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

func (s *Snapshot) WriteArchive(ctx context.Context, output io.Writer) (string, error) {
	return writeArchive(ctx, output, s.manifest, func(file File) (io.ReadCloser, error) {
		return os.Open(filepath.Join(s.scratch, fmt.Sprintf("%x", sha256.Sum256([]byte(file.Path)))))
	})
}

// PackRetained exports only an already verified source tree. It checks the full
// retained tree without running ignore rules, then verifies each streamed file.
func PackRetained(ctx context.Context, output io.Writer, directory string, manifest Manifest) (string, error) {
	if err := VerifyRetained(ctx, directory, manifest); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	return writeArchive(ctx, output, manifest, func(file File) (io.ReadCloser, error) {
		parent, err := openSourceParent(root, file.Path)
		if err != nil {
			return nil, err
		}
		defer func() { _ = parent.Close() }()
		return openRegular(parent, path.Base(file.Path))
	})
}

func writeArchive(ctx context.Context, output io.Writer, manifest Manifest, open func(File) (io.ReadCloser, error)) (string, error) {
	if err := manifest.Validate(); err != nil {
		return "", err
	}
	hash := sha256.New()
	writer := tar.NewWriter(&archiveWriter{output: io.MultiWriter(output, hash)})
	for _, file := range manifest.Files {
		mode := int64(0o644)
		if file.Executable {
			mode = 0o755
		}
		if err := writer.WriteHeader(&tar.Header{Name: file.Path, Mode: mode, Size: file.Size, Typeflag: tar.TypeReg, Format: tar.FormatPAX}); err != nil {
			return "", err
		}
		input, err := open(file)
		if err != nil {
			return "", err
		}
		actual := sha256.New()
		n, copyErr := io.Copy(io.MultiWriter(writer, actual), io.LimitReader(contextReader{ctx, input}, file.Size+1))
		err = errors.Join(copyErr, input.Close())
		if err != nil {
			return "", err
		}
		if n != file.Size || fmt.Sprintf("sha256:%x", actual.Sum(nil)) != file.SHA256 {
			return "", errors.New("private captured source failed verification")
		}
	}
	if err := writer.Close(); err != nil {
		return "", err
	}
	return fmt.Sprintf("sha256:%x", hash.Sum(nil)), nil
}

type archiveWriter struct {
	output io.Writer
	count  int64
}

func (w *archiveWriter) Write(data []byte) (int, error) {
	if int64(len(data)) > MaxArchiveBytes-w.count {
		return 0, errors.New("source archive byte limit exceeded")
	}
	n, err := w.output.Write(data)
	w.count += int64(n)
	return n, err
}

// Extract accepts only the canonical stream produced by WriteArchive. It creates a
// new private directory and removes the entire partial result on every failure.
func Extract(ctx context.Context, parent string, manifest Manifest, archive io.Reader, archiveDigest string) (directory string, err error) {
	if err := manifest.Validate(); err != nil {
		return "", err
	}
	directory, err = os.MkdirTemp(parent, "sema-source-extract-")
	if err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(directory)
			directory = ""
		}
	}()
	hash := sha256.New()
	limited := &io.LimitedReader{R: contextReader{ctx, archive}, N: MaxArchiveBytes + 1}
	stream := io.TeeReader(limited, hash)
	reader := tar.NewReader(stream)
	for _, file := range manifest.Files {
		header, nextErr := reader.Next()
		if nextErr != nil {
			return directory, nextErr
		}
		mode := int64(0o644)
		if file.Executable {
			mode = 0o755
		}
		if header.Name != file.Path || header.Typeflag != tar.TypeReg || header.Size != file.Size ||
			header.Mode != mode || header.Linkname != "" || header.Uid != 0 || header.Gid != 0 ||
			header.Uname != "" || header.Gname != "" || len(header.Xattrs) != 0 ||
			header.ModTime.Unix() != 0 {
			return directory, errors.New("source archive differs from its manifest")
		}
		for key := range header.PAXRecords {
			if key != "path" {
				return directory, errors.New("unsupported source archive extension")
			}
		}
		dest := filepath.Join(directory, filepath.FromSlash(file.Path))
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return directory, err
		}
		output, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, os.FileMode(mode))
		if err != nil {
			return directory, err
		}
		actual := sha256.New()
		n, copyErr := io.Copy(io.MultiWriter(output, actual), reader)
		if err := errors.Join(copyErr, output.Close()); err != nil {
			return directory, err
		}
		if n != file.Size || fmt.Sprintf("sha256:%x", actual.Sum(nil)) != file.SHA256 {
			return directory, errors.New("source archive content failed verification")
		}
	}
	if _, err := reader.Next(); !errors.Is(err, io.EOF) {
		return directory, errors.New("source archive has extra entries or malformed framing")
	}
	// Hash all padding, and reject a second archive or nonzero trailing content.
	padding := make([]byte, 4096)
	for {
		n, readErr := stream.Read(padding)
		for _, value := range padding[:n] {
			if value != 0 {
				return directory, errors.New("source archive has trailing content")
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return directory, readErr
		}
	}
	if limited.N <= 0 || archiveDigest != fmt.Sprintf("sha256:%x", hash.Sum(nil)) {
		return directory, errors.New("source archive exceeds its limit or digest differs")
	}
	return directory, nil
}
