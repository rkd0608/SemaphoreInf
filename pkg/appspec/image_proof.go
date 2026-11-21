package appspec

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

const (
	ExactImagePlatform = "linux/amd64"
	ociIndex           = "application/vnd.oci.image.index.v1+json"
	dockerIndex        = "application/vnd.docker.distribution.manifest.list.v2+json"
	ociManifest        = "application/vnd.oci.image.manifest.v1+json"
	dockerManifest     = "application/vnd.docker.distribution.manifest.v2+json"
	ociConfig          = "application/vnd.oci.image.config.v1+json"
	dockerConfig       = "application/vnd.docker.container.image.v1+json"
	MaxImageDocument   = 128 << 10
)

var imageDigest = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

// ImageProof contains exact registry document bytes, represented as base64 strings in JSON.
// Manifest is supplied only when Root is an image index or manifest list.
type ImageProof struct {
	Root     []byte `json:"root"`
	Manifest []byte `json:"manifest,omitempty"`
	Config   []byte `json:"config"`
}

// ResolvedImage pins the platform-specific manifest and its expected Docker image ID.
type ResolvedImage struct {
	Reference    string `json:"reference"`
	ConfigDigest string `json:"config_digest"`
	Platform     string `json:"platform"`
	// PullReference is where a worker pulls the same manifest from, such as its placement's
	// registry mirror (ADR-112). It is set per claim, never stored on the revision, and must
	// carry Reference's digest.
	PullReference string `json:"pull_reference,omitempty"`
}

func (r ResolvedImage) ValidateFor(source string) error {
	sourceRepo, _, _ := strings.Cut(source, "@")
	childRepo, manifest, _ := strings.Cut(r.Reference, "@")
	if !imageRef.MatchString(source) || !imageRef.MatchString(r.Reference) || childRepo != sourceRepo ||
		!imageDigest.MatchString(r.ConfigDigest) || r.Platform != ExactImagePlatform {
		return errors.New("image proof: invalid resolved image identity")
	}
	if r.PullReference != "" {
		if _, pulled, _ := strings.Cut(r.PullReference, "@"); !imageRef.MatchString(r.PullReference) || pulled != manifest {
			return errors.New("image proof: pull reference does not carry the verified manifest digest")
		}
	}
	return nil
}

// Pull is the reference a worker pulls: the placement mirror when set, else Reference. Callers
// validate first (ValidateFor), which binds the mirror to the verified digest.
func (r ResolvedImage) Pull() string {
	if r.PullReference != "" {
		return r.PullReference
	}
	return r.Reference
}

type imagePlatform struct {
	OS           string `json:"os"`
	Architecture string `json:"architecture"`
	Variant      string `json:"variant"`
}

func (p imagePlatform) matches() bool {
	return p.OS == "linux" && p.Architecture == "amd64" && (p.Variant == "" || p.Variant == "v1")
}

type imageDescriptor struct {
	MediaType string        `json:"mediaType"`
	Digest    string        `json:"digest"`
	Size      int64         `json:"size"`
	Platform  imagePlatform `json:"platform"`
}

type imageDocument struct {
	SchemaVersion int               `json:"schemaVersion"`
	MediaType     string            `json:"mediaType"`
	Config        imageDescriptor   `json:"config"`
	Manifests     []imageDescriptor `json:"manifests"`
}

func verifyImageBytes(raw []byte, digest string) bool {
	return len(raw) > 0 && len(raw) <= MaxImageDocument && fmt.Sprintf("sha256:%x", sha256.Sum256(raw)) == digest
}

func (d imageDescriptor) verifies(raw []byte) bool {
	return d.Size == int64(len(raw)) && verifyImageBytes(raw, d.Digest)
}

func manifestType(mediaType string) bool {
	return mediaType == ociManifest || mediaType == dockerManifest
}

// CollectImageProof reads only the immutable registry documents needed for exact staging.
// The root is already pinned by source. readDocument receives a digest and a flag that
// distinguishes a manifest from a config blob.
func CollectImageProof(ctx context.Context, source string, root []byte, readDocument func(context.Context, string, bool) ([]byte, error)) (ImageProof, ResolvedImage, error) {
	proof := ImageProof{Root: root}
	if !imageRef.MatchString(source) {
		return ImageProof{}, ResolvedImage{}, errors.New("image proof: source must be digest-pinned")
	}
	_, digest, _ := strings.Cut(source, "@")
	manifest, err := parseRootImage(root, digest)
	if err != nil {
		return ImageProof{}, ResolvedImage{}, err
	}
	child, err := selectImageChild(manifest)
	if err != nil {
		return ImageProof{}, ResolvedImage{}, err
	}
	if child.Digest != "" {
		proof.Manifest, err = readDocument(ctx, child.Digest, true)
		if err != nil {
			return ImageProof{}, ResolvedImage{}, err
		}
		manifest, err = parseImageChild(child, proof.Manifest)
		if err != nil {
			return ImageProof{}, ResolvedImage{}, err
		}
	}
	if !validImageConfig(manifest) {
		return ImageProof{}, ResolvedImage{}, errors.New("image proof: invalid config descriptor")
	}
	proof.Config, err = readDocument(ctx, manifest.Config.Digest, false)
	if err != nil {
		return ImageProof{}, ResolvedImage{}, err
	}
	image, err := proof.Resolve(source)
	return proof, image, err
}

func parseRootImage(raw []byte, digest string) (imageDocument, error) {
	var root imageDocument
	if !verifyImageBytes(raw, digest) || json.Unmarshal(raw, &root) != nil || root.SchemaVersion != 2 {
		return imageDocument{}, errors.New("image proof: root bytes do not match the pinned image document")
	}
	return root, nil
}

func selectImageChild(root imageDocument) (imageDescriptor, error) {
	isIndex := root.MediaType == ociIndex || root.MediaType == dockerIndex ||
		(root.MediaType == "" && root.Manifests != nil && root.Config.Digest == "")
	if !isIndex {
		if root.MediaType != "" && !manifestType(root.MediaType) {
			return imageDescriptor{}, errors.New("image proof: unsupported root manifest")
		}
		return imageDescriptor{}, nil
	}
	if root.Config.Digest != "" {
		return imageDescriptor{}, errors.New("image proof: index contains an image config descriptor")
	}
	var child imageDescriptor
	for _, candidate := range root.Manifests {
		if !manifestType(candidate.MediaType) || !candidate.Platform.matches() {
			continue
		}
		if child.MediaType != "" {
			return imageDescriptor{}, errors.New("image proof: multiple linux/amd64 manifests")
		}
		child = candidate
	}
	if !imageDigest.MatchString(child.Digest) || child.Size <= 0 || child.Size > MaxImageDocument {
		return imageDescriptor{}, errors.New("image proof: missing or invalid linux/amd64 manifest descriptor")
	}
	return child, nil
}

func parseImageChild(child imageDescriptor, raw []byte) (imageDocument, error) {
	var manifest imageDocument
	if !child.verifies(raw) || json.Unmarshal(raw, &manifest) != nil || manifest.SchemaVersion != 2 ||
		(manifest.MediaType != "" && manifest.MediaType != child.MediaType) {
		return imageDocument{}, errors.New("image proof: missing or mismatched linux/amd64 manifest")
	}
	return manifest, nil
}

func validImageConfig(manifest imageDocument) bool {
	cfg := manifest.Config
	return manifest.Manifests == nil && (cfg.MediaType == ociConfig || cfg.MediaType == dockerConfig) &&
		imageDigest.MatchString(cfg.Digest) && cfg.Size > 0 && cfg.Size <= MaxImageDocument
}

// Resolve verifies the registry bytes against the source pin and follows at most one
// unambiguous platform descriptor. The runtime verifies image layers when pulling the child.
func (p ImageProof) Resolve(source string) (ResolvedImage, error) {
	if !imageRef.MatchString(source) {
		return ResolvedImage{}, errors.New("image proof: source must be digest-pinned")
	}
	repo, digest, _ := strings.Cut(source, "@")
	manifest, err := parseRootImage(p.Root, digest)
	if err != nil {
		return ResolvedImage{}, err
	}
	child, err := selectImageChild(manifest)
	if err != nil {
		return ResolvedImage{}, err
	}
	if child.Digest != "" {
		manifest, err = parseImageChild(child, p.Manifest)
		if err != nil {
			return ResolvedImage{}, err
		}
		digest = child.Digest
	} else if len(p.Manifest) != 0 {
		return ResolvedImage{}, errors.New("image proof: unexpected child manifest")
	}
	config := manifest.Config
	var platform imagePlatform
	if !validImageConfig(manifest) || !config.verifies(p.Config) ||
		json.Unmarshal(p.Config, &platform) != nil || !platform.matches() {
		return ResolvedImage{}, errors.New("image proof: config bytes do not describe the pinned linux/amd64 image")
	}
	return ResolvedImage{Reference: repo + "@" + digest, ConfigDigest: config.Digest, Platform: ExactImagePlatform}, nil
}
