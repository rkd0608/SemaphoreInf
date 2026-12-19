package appartifact

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// PreparePublic imports directly into the existing versioned artifact namespace.
// Each verified file becomes an organization blob; the ordinary completion receipt
// makes the bundle eligible for existing preparation, grants and placement copies.
// The caller must bound concurrent jobs and authorize their organization/app scope.
func (s *ObjectStore) PreparePublic(ctx context.Context, org string, spec appspec.Spec, sources map[string]string, p *PublicImporter) (string, PrepareReport, error) {
	if spec.Validate() != nil || spec.Artifacts == nil {
		return "", PrepareReport{}, ErrPublicImport
	}
	return s.ImportPublic(ctx, org, spec.Name, *spec.Artifacts, sources, p)
}

// ImportPublic accepts the pre-deployment artifact contract without requiring an app spec.
func (s *ObjectStore) ImportPublic(ctx context.Context, org, app string, input appspec.ArtifactManifest, sources map[string]string, p *PublicImporter) (string, PrepareReport, error) {
	var report PrepareReport
	if p == nil || p.validateSources(input, sources) != nil {
		return "", report, ErrPublicImport
	}
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	manifest := input.Canonical()
	prefix, err := ObjectPrefix(org, app, manifest)
	if err != nil {
		return "", report, err
	}
	id, err := manifest.Digest()
	if err != nil {
		return "", report, err
	}
	if _, err := s.readReceipt(ctx, prefix, manifest); err == nil {
		for _, file := range manifest.Files {
			report.Reused++
			report.ReusedBytes += file.Size
		}
		return id, report, nil
	} else if !errors.Is(err, ErrUploadNotFound) {
		return "", report, err
	}
	if _, err := s.writeUploadManifest(ctx, org, app, manifest); err != nil {
		return "", report, err
	}
	// Only one file is staged at a time, bounded by appspec.MaxArtifactBytes.
	// Job-level admission must reserve this scratch capacity before invoking us.
	scratch, err := os.MkdirTemp("", "sema-public-import-")
	if err != nil {
		return "", report, err
	}
	defer os.RemoveAll(scratch)
	receipt := objectReceipt{Prefix: prefix, Layout: blobLayout, Parts: make([][]string, len(manifest.Files))}
	for i, file := range manifest.Files {
		versions, err := s.reuseBlob(ctx, org, file)
		if err == nil {
			report.Reused++
			report.ReusedBytes += file.Size
		} else {
			if !errors.Is(err, ErrUploadNotFound) {
				return "", report, err
			}
			payload, err := os.MkdirTemp(scratch, "file-")
			if err != nil {
				return "", report, err
			}
			if err = p.fetch(ctx, payload, file, sources[file.Path]); err != nil {
				return "", report, err
			}
			versions, err = s.publishPublicFile(ctx, org, payload, file)
			if err != nil {
				return "", report, err
			}
			if err = os.RemoveAll(payload); err != nil {
				return "", report, err
			}
			report.Downloaded++
			report.DownloadedBytes += file.Size
		}
		receipt.Parts[i] = versions
	}
	if err := s.publishReceipt(ctx, receipt, manifest); err != nil {
		return "", report, err
	}
	return id, report, nil
}

func (s *ObjectStore) publishPublicFile(ctx context.Context, org, payload string, file appspec.ArtifactFile) ([]string, error) {
	input, err := os.Open(filepath.Join(payload, filepath.FromSlash(file.Path)))
	if err != nil {
		return nil, err
	}
	defer input.Close()
	reader := contextReader{ctx, input}
	sum := sha256.New()
	// Read scratch sequentially and overlap independent object writes. copyParts
	// preserves hash and version order even when the last part finishes first.
	fetch := func(ctx context.Context, part int) ([]byte, error) {
		data := make([]byte, objectPartSize(file.Size, part))
		_, err := io.ReadFull(contextReader{ctx, input}, data)
		return data, err
	}
	upload := func(ctx context.Context, part int, data []byte) (string, error) {
		return s.uploadPart(ctx, blobPartKey(org, file.SHA256, part), data)
	}
	versions, err := copyParts(ctx, objectPartCount(file.Size), copyParallelism, true, fetch, upload, sum)
	if err != nil {
		return nil, err
	}
	if err := expectEOF(reader); err != nil {
		return nil, err
	}
	if fmt.Sprintf("sha256:%x", sum.Sum(nil)) != file.SHA256 {
		return nil, ErrImportChecksum
	}
	return s.publishBlob(ctx, org, file, versions)
}
