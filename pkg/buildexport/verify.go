// Package buildexport verifies untrusted OCI layout archives before publication.
package buildexport

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

const (
	MaxArchiveBytes int64 = 8 << 30
	MaxBlobBytes    int64 = 4 << 30
	MaxDescriptors        = 4096
	maxIndexBytes         = 4 << 20
)

type Receipt struct {
	ArchiveSHA256  string `json:"archive_sha256"`
	ArchiveBytes   int64  `json:"archive_bytes"`
	ManifestSHA256 string `json:"manifest_sha256"`
	ConfigSHA256   string `json:"config_sha256"`
	Platform       string `json:"platform"`
	Blobs          int    `json:"blobs"`
}

// Verified owns a private verified layout. Keep it open through publication.
type Verified struct {
	root    string
	receipt Receipt
}

func (v *Verified) Receipt() Receipt { return v.receipt }
func (v *Verified) Close() error     { return os.RemoveAll(v.root) }

func (v *Verified) Image() (v1.Image, error) {
	digest, err := v1.NewHash(v.receipt.ManifestSHA256)
	if err != nil {
		return nil, err
	}
	return layout.Path(v.root).Image(digest)
}

func validDigest(value string) bool {
	data, err := hex.DecodeString(strings.TrimPrefix(value, "sha256:"))
	return err == nil && len(data) == sha256.Size && value == "sha256:"+hex.EncodeToString(data)
}

func ValidArchiveIdentity(sha256 string, size int64) bool {
	return size > 0 && size <= MaxArchiveBytes && validDigest(sha256)
}

type countedReader struct {
	ctx context.Context
	io.Reader
	n int64
}

func (r *countedReader) Read(data []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.Reader.Read(data)
	r.n += int64(n)
	return n, err
}

// Verify copies permitted entries to private scratch while checking every blob's
// digest. Layer contents stay opaque; no layer filesystem is unpacked or executed.
func Verify(ctx context.Context, archive io.Reader, parent, archiveDigest string) (verified *Verified, err error) {
	if !validDigest(archiveDigest) {
		return nil, errors.New("OCI export requires an exact archive SHA-256")
	}
	root, err := os.MkdirTemp(parent, "sema-oci-export-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(root)
		}
	}()
	if err := os.MkdirAll(filepath.Join(root, "blobs", "sha256"), 0o700); err != nil {
		return nil, err
	}
	hash := sha256.New()
	counter := &countedReader{ctx: ctx, Reader: io.LimitReader(archive, MaxArchiveBytes+1)}
	stream := io.TeeReader(counter, hash)
	reader := tar.NewReader(stream)
	entries := make(map[string]int64)
	directories := make(map[string]bool)
	for {
		header, nextErr := reader.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			return nil, nextErr
		}
		name := strings.TrimPrefix(header.Name, "./")
		if header.Linkname != "" || header.Size < 0 || len(header.Xattrs) != 0 {
			return nil, errors.New("OCI archive does not permit links or xattrs")
		}
		for key := range header.PAXRecords {
			if key != "path" && key != "mtime" && key != "atime" && key != "ctime" {
				return nil, errors.New("unsupported OCI archive extension")
			}
		}
		if header.Typeflag == tar.TypeDir {
			dir := strings.TrimSuffix(name, "/")
			if dir == "." || header.Name == "./" {
				dir = "."
			}
			if header.Size != 0 || directories[dir] {
				return nil, errors.New("OCI archive duplicate or nonempty directory entry")
			}
			switch dir {
			case ".", "blobs", "blobs/sha256":
				directories[dir] = true
				continue
			default:
				return nil, errors.New("unexpected OCI archive directory")
			}
		}
		if header.Typeflag != tar.TypeReg {
			return nil, errors.New("OCI archive requires regular files")
		}
		bound := int64(maxIndexBytes)
		switch name {
		case "oci-layout":
			bound = 1024
		case "index.json":
		default:
			rawDigest, ok := strings.CutPrefix(name, "blobs/sha256/")
			if !ok || !validDigest("sha256:"+rawDigest) {
				return nil, errors.New("unexpected OCI archive path")
			}
			bound = MaxBlobBytes
		}
		if _, duplicate := entries[name]; duplicate || len(entries) >= MaxDescriptors+2 || header.Size > bound {
			return nil, errors.New("OCI archive duplicate or entry size/count limit exceeded")
		}
		output, err := os.OpenFile(filepath.Join(root, filepath.FromSlash(name)), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, err
		}
		blobHash := sha256.New()
		n, copyErr := io.Copy(io.MultiWriter(output, blobHash), reader)
		if err := errors.Join(copyErr, output.Close()); err != nil {
			return nil, err
		}
		if n != header.Size {
			return nil, errors.New("OCI entry size differs")
		}
		if strings.HasPrefix(name, "blobs/") && name != fmt.Sprintf("blobs/sha256/%x", blobHash.Sum(nil)) {
			return nil, errors.New("OCI blob digest differs from its path")
		}
		entries[name] = n
	}
	// Do not accept a second archive or arbitrary trailing bytes after tar EOF.
	padding := make([]byte, 4096)
	for {
		n, readErr := stream.Read(padding)
		for _, value := range padding[:n] {
			if value != 0 {
				return nil, errors.New("OCI archive has trailing content")
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return nil, readErr
		}
	}
	if counter.n > MaxArchiveBytes || fmt.Sprintf("sha256:%x", hash.Sum(nil)) != archiveDigest {
		return nil, errors.New("OCI archive size or SHA-256 differs")
	}
	var version struct {
		Version string `json:"imageLayoutVersion"`
	}
	layoutBytes, err := os.ReadFile(filepath.Join(root, "oci-layout"))
	if err != nil || json.Unmarshal(layoutBytes, &version) != nil || version.Version != "1.0.0" {
		return nil, errors.New("OCI image layout version 1.0.0 required")
	}
	index, err := os.ReadFile(filepath.Join(root, "index.json"))
	if err != nil {
		return nil, err
	}
	graph := exportGraph{root: root, entries: entries, used: make(map[string]bool)}
	image, descriptor, err := graph.selectImage(index, 0)
	if err != nil {
		return nil, err
	}
	config, err := graph.read(image.Config, appspec.MaxImageDocument)
	if err != nil {
		return nil, err
	}
	if len(graph.used) != len(entries)-2 {
		return nil, errors.New("OCI export contains unreferenced blobs")
	}
	manifestBytes, err := os.ReadFile(filepath.Join(root, "blobs", "sha256", descriptor.Digest.Hex))
	if err != nil {
		return nil, err
	}
	manifestDigest := descriptor.Digest.String()
	_, err = (appspec.ImageProof{Root: manifestBytes, Config: config}).Resolve("build-export@" + manifestDigest)
	if err != nil {
		return nil, err
	}
	var imageConfig v1.ConfigFile
	if json.Unmarshal(config, &imageConfig) != nil || imageConfig.RootFS.Type != "layers" || len(imageConfig.RootFS.DiffIDs) != len(image.Layers) {
		return nil, errors.New("OCI image config must identify each layer")
	}
	for _, id := range imageConfig.RootFS.DiffIDs {
		if !validDigest(id.String()) {
			return nil, errors.New("unsupported OCI layer diff ID")
		}
	}
	// The layout reader resolves direct children only. Point private scratch at the
	// selected manifest without changing any content-addressed documents.
	selected, err := json.Marshal(v1.IndexManifest{SchemaVersion: 2, MediaType: types.OCIImageIndex, Manifests: []v1.Descriptor{descriptor}})
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(root, "index.json"), selected, 0o600); err != nil {
		return nil, err
	}
	verified = &Verified{root: root, receipt: Receipt{
		ArchiveSHA256: archiveDigest, ArchiveBytes: counter.n, ManifestSHA256: manifestDigest,
		ConfigSHA256: image.Config.Digest.String(), Platform: appspec.ExactImagePlatform, Blobs: len(graph.used),
	}}
	return verified, nil
}

type exportGraph struct {
	root        string
	entries     map[string]int64
	used        map[string]bool
	descriptors int
}

func (g *exportGraph) check(descriptor v1.Descriptor, maximum int64) error {
	g.descriptors++
	if g.descriptors > MaxDescriptors || !validDigest(descriptor.Digest.String()) ||
		descriptor.Size < 0 || descriptor.Size > maximum || len(descriptor.URLs) != 0 ||
		len(descriptor.Data) != 0 || (descriptor.ArtifactType != "" && !descriptor.MediaType.IsImage()) {
		return errors.New("OCI descriptor limit or unsupported external/embedded content")
	}
	name := "blobs/sha256/" + descriptor.Digest.Hex
	if size, found := g.entries[name]; !found || size != descriptor.Size {
		return errors.New("OCI descriptor bytes are missing or differ in size")
	}
	g.used[name] = true
	return nil
}

func (g *exportGraph) read(descriptor v1.Descriptor, maximum int64) ([]byte, error) {
	if err := g.check(descriptor, maximum); err != nil {
		return nil, err
	}
	return os.ReadFile(filepath.Join(g.root, "blobs", "sha256", descriptor.Digest.Hex))
}

func (g *exportGraph) selectImage(raw []byte, depth int) (v1.Manifest, v1.Descriptor, error) {
	var index struct {
		SchemaVersion int64           `json:"schemaVersion"`
		MediaType     types.MediaType `json:"mediaType"`
		Manifests     json.RawMessage `json:"manifests"`
		Subject       *struct{}       `json:"subject"`
		ArtifactType  string          `json:"artifactType"`
	}
	if depth >= 4 || len(raw) > maxIndexBytes || json.Unmarshal(raw, &index) != nil ||
		index.SchemaVersion != 2 || (index.MediaType != "" && index.MediaType != types.OCIImageIndex) ||
		index.Subject != nil || index.ArtifactType != "" {
		return v1.Manifest{}, v1.Descriptor{}, errors.New("OCI export requires one image and bounded index depth")
	}
	decoder := json.NewDecoder(bytes.NewReader(index.Manifests))
	start, err := decoder.Token()
	var child json.RawMessage
	if err != nil || start != json.Delim('[') || decoder.Decode(&child) != nil || decoder.More() || len(child) > appspec.MaxImageDocument {
		return v1.Manifest{}, v1.Descriptor{}, errors.New("OCI index requires one bounded image descriptor")
	}
	var descriptor v1.Descriptor
	if err := json.Unmarshal(child, &descriptor); err != nil {
		return v1.Manifest{}, v1.Descriptor{}, err
	}
	if p := descriptor.Platform; p != nil && (p.OS != "linux" || p.Architecture != "amd64" || (p.Variant != "" && p.Variant != "v1")) {
		return v1.Manifest{}, v1.Descriptor{}, errors.New("OCI export platform must be linux/amd64")
	}
	switch descriptor.MediaType {
	case types.OCIImageIndex:
		child, err := g.read(descriptor, maxIndexBytes)
		if err != nil {
			return v1.Manifest{}, v1.Descriptor{}, err
		}
		return g.selectImage(child, depth+1)
	case types.OCIManifestSchema1, types.DockerManifestSchema2:
	default:
		return v1.Manifest{}, v1.Descriptor{}, errors.New("unsupported OCI image descriptor type")
	}
	body, err := g.read(descriptor, appspec.MaxImageDocument)
	if err != nil {
		return v1.Manifest{}, v1.Descriptor{}, err
	}
	var manifest v1.Manifest
	if json.Unmarshal(body, &manifest) != nil || manifest.SchemaVersion != 2 ||
		manifest.MediaType != descriptor.MediaType || manifest.Subject != nil || manifest.ArtifactType != "" ||
		(descriptor.ArtifactType != "" && descriptor.ArtifactType != string(manifest.Config.MediaType)) ||
		(manifest.Config.MediaType != types.OCIConfigJSON && manifest.Config.MediaType != types.DockerConfigJSON) {
		return manifest, v1.Descriptor{}, errors.New("unsupported OCI manifest or config")
	}
	for _, layer := range manifest.Layers {
		switch layer.MediaType {
		case types.OCILayer, types.OCILayerZStd, types.OCIUncompressedLayer, types.DockerLayer:
		default:
			return manifest, v1.Descriptor{}, errors.New("unsupported or foreign OCI layer")
		}
		if err := g.check(layer, MaxBlobBytes); err != nil {
			return manifest, v1.Descriptor{}, err
		}
	}
	return manifest, descriptor, nil
}
