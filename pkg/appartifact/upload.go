package appartifact

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

const ChunkBytes = 1 << 20

var (
	ErrUploadNotFound  = errors.New("artifact upload not found")
	ErrUploadConflict  = errors.New("artifact offset or completion state changed; check status")
	ErrUploadIntegrity = errors.New("artifact size or SHA-256 differs from the manifest; resume the upload")
	ErrUploadBusy      = errors.New("artifact upload is busy; retry or check status")
)

type UploadFile struct {
	appspec.ArtifactFile
	Offset int64 `json:"offset"`
}

type UploadStatus struct {
	ID         string       `json:"artifact_id"`
	Complete   bool         `json:"complete"`
	Files      []UploadFile `json:"files"`
	ChunkBytes int          `json:"object_chunk_bytes,omitempty"`
}

// StartUpload establishes the canonical file order. An identical manifest resumes the same upload.
func (s *LocalStore) StartUpload(ctx context.Context, org, app string, manifest appspec.ArtifactManifest) (UploadStatus, error) {
	id, err := manifest.Digest()
	if err != nil {
		return UploadStatus{}, err
	}
	manifest = manifest.Canonical()
	return s.withUpload(org, app, id, true, func(final, stage string) (UploadStatus, error) {
		if _, err := os.Lstat(final); !errors.Is(err, fs.ErrNotExist) {
			if _, err := verifyBundle(ctx, final, id, manifest); err != nil {
				return UploadStatus{}, err
			}
			// Earlier offline bundles did not persist the manifest alongside their marker.
			if err := saveUploadManifest(final, manifest); err != nil {
				return UploadStatus{}, err
			}
			return uploadProgress(final, id, manifest, true)
		}
		if _, err := os.Lstat(stage); errors.Is(err, fs.ErrNotExist) {
			tmp, err := os.MkdirTemp(filepath.Dir(final), ".starting-upload-")
			if err != nil {
				return UploadStatus{}, err
			}
			defer func() { _ = os.RemoveAll(tmp) }()
			if err := saveUploadManifest(tmp, manifest); err != nil {
				return UploadStatus{}, err
			}
			if err := os.Rename(tmp, stage); err != nil {
				return UploadStatus{}, err
			}
		} else if err != nil {
			return UploadStatus{}, err
		}
		return uploadProgress(stage, id, manifest, false)
	})
}

func saveUploadManifest(dir string, manifest appspec.ArtifactManifest) error {
	name := filepath.Join(dir, "manifest.json")
	if _, err := os.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	raw, err := json.Marshal(manifest.Canonical())
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".manifest-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(raw); err != nil {
		return errors.Join(err, tmp.Close())
	}
	if err := errors.Join(tmp.Chmod(0o400), tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), name)
}

func (s *LocalStore) UploadStatus(org, app, id string) (UploadStatus, error) {
	return s.withUpload(org, app, id, false, func(final, stage string) (UploadStatus, error) {
		bundle, manifest, complete, err := loadUpload(final, stage, id)
		if err != nil {
			return UploadStatus{}, err
		}
		return uploadProgress(bundle, id, manifest, complete)
	})
}

func (s *LocalStore) WriteChunk(org, app, id string, index int, offset int64, chunk []byte) error {
	_, err := s.withUpload(org, app, id, false, func(final, stage string) (UploadStatus, error) {
		bundle, manifest, complete, err := loadUpload(final, stage, id)
		if err != nil {
			return UploadStatus{}, err
		}
		if complete || index < 0 || index >= len(manifest.Files) || offset < 0 || len(chunk) > ChunkBytes {
			return UploadStatus{}, ErrUploadConflict
		}
		file := manifest.Files[index]
		if offset > file.Size || int64(len(chunk)) > file.Size-offset || (len(chunk) == 0 && file.Size != 0) {
			return UploadStatus{}, ErrUploadConflict
		}
		name := filepath.Join(bundle, "files", file.Path)
		if file.Size == 0 {
			if info, err := os.Lstat(name); err == nil && info.Mode().IsRegular() && info.Size() == 0 {
				return UploadStatus{}, nil
			}
		}
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			return UploadStatus{}, err
		}
		output, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_APPEND|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
		if err != nil {
			return UploadStatus{}, err
		}
		defer func() { _ = output.Close() }()
		info, err := output.Stat()
		if err != nil {
			return UploadStatus{}, err
		}
		if !info.Mode().IsRegular() || info.Size() != offset {
			return UploadStatus{}, ErrUploadConflict
		}
		if _, err := output.Write(chunk); err != nil {
			return UploadStatus{}, errors.Join(err, output.Truncate(offset))
		}
		if err := output.Sync(); err != nil {
			return UploadStatus{}, errors.Join(err, output.Truncate(offset))
		}
		return UploadStatus{}, nil
	})
	return err
}

func (s *LocalStore) CompleteUpload(ctx context.Context, org, app, id string) (UploadStatus, error) {
	return s.withUpload(org, app, id, false, func(final, stage string) (UploadStatus, error) {
		bundle, manifest, complete, err := loadUpload(final, stage, id)
		if err != nil {
			return UploadStatus{}, err
		}
		if complete {
			return uploadProgress(bundle, id, manifest, true)
		}
		root, err := os.OpenRoot(filepath.Join(stage, "files"))
		if errors.Is(err, fs.ErrNotExist) {
			return UploadStatus{}, ErrUploadConflict
		}
		if err != nil {
			return UploadStatus{}, err
		}
		defer func() { _ = root.Close() }()
		for _, file := range manifest.Files {
			info, err := root.Lstat(file.Path)
			if errors.Is(err, fs.ErrNotExist) || (err == nil && info.Size() < file.Size) {
				return UploadStatus{}, ErrUploadConflict
			}
			if err != nil {
				return UploadStatus{}, err
			}
			if err := checkArtifact(ctx, root, file, io.Discard); err != nil {
				if errors.Is(err, errArtifactMismatch) {
					return UploadStatus{}, errors.Join(ErrUploadIntegrity, root.Remove(file.Path))
				}
				return UploadStatus{}, err
			}
		}
		for _, file := range manifest.Files {
			if err := root.Chmod(file.Path, 0o444); err != nil {
				return UploadStatus{}, err
			}
		}
		if err := publish(ctx, stage, final, id); err != nil {
			if _, verifyErr := verifyBundle(ctx, final, id, manifest); verifyErr != nil {
				return UploadStatus{}, errors.Join(err, verifyErr)
			}
			// An offline prepare may have published an identical bundle first.
			if err := os.RemoveAll(stage); err != nil {
				return UploadStatus{}, err
			}
		}
		return uploadProgress(final, id, manifest, true)
	})
}

func (s *LocalStore) withUpload(org, app, id string, create bool, run func(final, stage string) (UploadStatus, error)) (UploadStatus, error) {
	final, err := s.bundlePath(org, app, id, create)
	if errors.Is(err, fs.ErrNotExist) {
		return UploadStatus{}, ErrUploadNotFound
	}
	if err != nil {
		return UploadStatus{}, err
	}
	stage := filepath.Join(filepath.Dir(final), ".upload-"+id)
	if !create {
		if _, err := os.Lstat(final); errors.Is(err, fs.ErrNotExist) {
			if _, err := os.Lstat(stage); errors.Is(err, fs.ErrNotExist) {
				// Start or publication may race a read. A later request can observe the bundle.
				return UploadStatus{}, ErrUploadNotFound
			}
		}
	}
	lock, err := os.OpenFile(stage+".lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return UploadStatus{}, err
	}
	defer func() { _ = lock.Close() }()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return UploadStatus{}, ErrUploadBusy
		}
		return UploadStatus{}, err
	}
	return run(final, stage)
}

func loadUpload(final, stage, id string) (string, appspec.ArtifactManifest, bool, error) {
	var manifest appspec.ArtifactManifest
	bundle, complete := final, true
	if _, err := os.Lstat(final); errors.Is(err, fs.ErrNotExist) {
		bundle, complete = stage, false
	} else if err != nil {
		return "", manifest, false, err
	}
	if err := checkDir(bundle, true); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", manifest, false, ErrUploadNotFound
		}
		return "", manifest, false, err
	}
	raw, err := os.ReadFile(filepath.Join(bundle, "manifest.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", manifest, false, ErrUploadNotFound
	}
	if err != nil {
		return "", manifest, false, err
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return "", manifest, false, err
	}
	if digest, err := manifest.Digest(); err != nil || digest != id {
		return "", manifest, false, errors.New("artifact upload manifest does not match its ID")
	}
	if complete {
		root, err := os.OpenRoot(bundle)
		if err != nil {
			return "", manifest, false, err
		}
		defer func() { _ = root.Close() }()
		if err := verifyMarker(root, id); err != nil {
			return "", manifest, false, err
		}
	}
	return bundle, manifest, complete, nil
}

func uploadProgress(bundle, id string, manifest appspec.ArtifactManifest, complete bool) (UploadStatus, error) {
	status := UploadStatus{ID: id, Complete: complete, Files: make([]UploadFile, 0, len(manifest.Files))}
	for _, file := range manifest.Files {
		entry := UploadFile{ArtifactFile: file}
		info, err := os.Lstat(filepath.Join(bundle, "files", file.Path))
		if err == nil && info.Mode().IsRegular() && info.Size() <= file.Size && (!complete || info.Size() == file.Size) {
			entry.Offset = info.Size()
		} else if complete || !errors.Is(err, fs.ErrNotExist) {
			return UploadStatus{}, errors.New("invalid artifact upload file")
		}
		status.Files = append(status.Files, entry)
	}
	return status, nil
}
