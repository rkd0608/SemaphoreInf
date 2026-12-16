package main

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/semaphoreinf/platform/cmd/sema-app/term"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

var (
	buildSecretName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	imageSHA256     = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
	repositoryPart  = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|[-]+)[a-z0-9]+)*$`)
	registryPart    = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*(?::[0-9]{1,5})?$`)
)

func runImage(action string, args []string, out io.Writer) error {
	switch action {
	case "snapshot":
		return runImageSnapshot(args, out)
	case "build":
		return runImageBuild(args, out)
	case "publish":
		return runImagePublish(args, out)
	default:
		return usageError("usage: sema-app image snapshot|build|publish")
	}
}

func runImageBuild(args []string, out io.Writer) error {
	return runImageBuildLog(args, out, os.Stderr)
}

// runImageBuildLog is image build with BuildKit's plain log sent to buildLog. A secret-backed
// build still suppresses the log entirely.
func runImageBuildLog(args []string, out, buildLog io.Writer) error {
	flags := flag.NewFlagSet("sema-app image build", flag.ContinueOnError)
	jsonOutputFlag(flags)
	tagText := flags.String("tag", "", "local image tag, including a registry host and explicit tag")
	directory := flags.String("context", ".", "local project directory")
	dockerfile := flags.String("file", "Dockerfile", "Dockerfile path relative to the project directory")
	var secretArgs []string
	seenSecrets := map[string]bool{}
	flags.Func("secret", "BuildKit secret ID=ENV_VAR (repeatable)", func(raw string) error {
		id, env, ok := strings.Cut(raw, "=")
		if !ok || !buildSecretName.MatchString(id) || !buildSecretName.MatchString(env) || seenSecrets[id] {
			return usageError("build secrets require unique ID=ENV_VAR mappings using letters, digits and underscores")
		}
		seenSecrets[id] = true
		secretArgs = append(secretArgs, "--secret", "type=env,id="+id+",env="+env)
		return nil
	})
	if err := parseAutomationFlags(flags, args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return usageError("image build accepts options only")
	}
	for _, value := range secretArgs {
		if _, env, ok := strings.Cut(value, ",env="); ok && os.Getenv(env) == "" {
			return errors.New("a configured build secret environment variable is empty or unset")
		}
	}
	tag, err := parseImageTag(*tagText)
	if err != nil {
		return err
	}
	root, err := filepath.Abs(*directory)
	if err != nil {
		return err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return fmt.Errorf("resolve local build context: %w", err)
	}
	if filepath.IsAbs(*dockerfile) {
		return usageError("Dockerfile must be relative to the local build context")
	}
	file, err := filepath.EvalSymlinks(filepath.Join(root, *dockerfile))
	if err != nil {
		return fmt.Errorf("resolve Dockerfile: %w", err)
	}
	if rel, err := filepath.Rel(root, file); err != nil || !filepath.IsLocal(rel) {
		return usageError("Dockerfile must be inside the local build context")
	}
	if info, err := os.Stat(file); err != nil || !info.Mode().IsRegular() {
		return usageError("Dockerfile must be a regular file")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, time.Hour)
	defer cancel()
	command := []string{
		"buildx", "build", "--load", "--platform", appspec.ExactImagePlatform,
		"--progress=plain", "--tag", tag.Name(), "--file", file,
	}
	command = append(command, secretArgs...)
	command = append(command, "--", root)
	cmd := exec.CommandContext(ctx, "docker", command...)
	cmd.WaitDelay = time.Second
	if len(secretArgs) == 0 {
		cmd.Stdout, cmd.Stderr = buildLog, buildLog
	}
	if err := cmd.Run(); err != nil {
		if len(secretArgs) != 0 {
			return imageCommandError(ctx, err, "BuildKit failed during a secret-backed build. Build output was suppressed")
		}
		return imageCommandError(ctx, err, "BuildKit failed to build the local image")
	}
	id, err := inspectImageForPublish(ctx, tag)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(map[string]string{"tag": tag.Name(), "image_id": id, "platform": appspec.ExactImagePlatform})
}

func runImagePublish(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("sema-app image publish", flag.ContinueOnError)
	asJSON := jsonOutputFlag(flags)
	tagText := flags.String("tag", "", "explicit local registry tag to push using Docker credentials")
	existing := flags.String("image", "", "existing OCI digest to verify without pushing")
	proofPath := flags.String("proof-out", "image-proof.json", "path for the verified image proof (must not exist)")
	caPath := flags.String("ca-cert", "", "PEM certificate for the registry's private CA")
	if err := parseAutomationFlags(flags, args); err != nil {
		return err
	}
	if flags.NArg() != 0 || (*tagText == "") == (*existing == "") || *proofPath == "" {
		return usageError("image publish requires exactly one of --tag or --image and a proof output path")
	}
	if err := checkImageProofOutput(*proofPath); err != nil {
		return err
	}
	base, err := newRegistryHTTPTransport(*caPath)
	if err != nil {
		return err
	}
	defer base.CloseIdleConnections()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, time.Hour)
	defer cancel()
	m := writerMode(out)
	if *asJSON {
		m = term.Plain
	}
	started := time.Now()
	var ref name.Digest
	var configDigest string
	if *existing != "" {
		var err error
		ref, err = name.NewDigest(*existing, name.StrictValidation)
		if err != nil || !validImageRepository(ref.Context()) || !imageSHA256.MatchString(ref.DigestStr()) {
			return errors.New("--image must be a registry reference pinned by a SHA-256 manifest digest")
		}
		if m.Interactive {
			_ = term.Println(out, m.Header("image publish", ref.Context().Name())+"\n")
		}
	} else {
		tag, err := parseImageTag(*tagText)
		if err != nil {
			return err
		}
		configDigest, err = inspectImageForPublish(ctx, tag)
		if err != nil {
			return err
		}
		var spin *term.Spinner
		if m.Interactive {
			_ = term.Println(out, m.Header("image publish", tag.Name())+"\n")
			spin = m.Spin(out, "Pushing "+tag.Name())
		}
		ref, configDigest, err = pushLocalImage(ctx, tag, configDigest, base, nil)
		if spin != nil {
			glyph := term.GlyphDone
			if err != nil {
				glyph = term.GlyphFail
			}
			spin.Stop(m.Render(term.Step{Glyph: glyph, Label: "Push", Detail: tag.Context().RegistryStr(), Elapsed: time.Since(started)}))
		}
		if err != nil {
			return err
		}
	}
	probe, finishProbe := context.WithTimeout(ctx, 2*time.Minute)
	defer finishProbe()
	proof, image, err := collectRegistryImage(probe, ref, base)
	if err != nil {
		return fmt.Errorf("verify %s: %w", ref.Name(), err)
	}
	if configDigest != "" && image.ConfigDigest != configDigest {
		return fmt.Errorf("pushed manifest %s does not describe the inspected local image. Check whether the tag changed during publish", ref.Name())
	}
	if err := writeImageProof(*proofPath, proof); err != nil {
		return fmt.Errorf("save proof for %s: %w", ref.Name(), err)
	}
	if m.Interactive {
		verified := "registry manifest is " + image.Platform
		if configDigest != "" {
			verified += " · matches the local image"
		}
		_, err := fmt.Fprintln(out, strings.Join([]string{
			m.Render(term.Step{Glyph: term.GlyphDone, Label: "Verify", Detail: verified}),
			m.Render(term.Step{Glyph: term.GlyphDone, Label: "Proof", Detail: *proofPath}),
			"  " + m.Glyph(term.GlyphDone) + " " + m.Paint(term.ToneText, "Pinned   ") + m.Bold(inert(m, ref.Name())), "",
			m.Next("sema-app deployment stage --spec app.json --image-proof "+*proofPath, ""),
		}, "\n"))
		return err
	}
	return json.NewEncoder(out).Encode(struct {
		Image         string                `json:"image"`
		ResolvedImage appspec.ResolvedImage `json:"resolved_image"`
		ProofPath     string                `json:"proof_path"`
	}{ref.Name(), image, *proofPath})
}

func parseImageTag(raw string) (name.Tag, error) {
	tag, err := name.NewTag(raw, name.StrictValidation)
	if err != nil || !validImageRepository(tag.Context()) {
		return name.Tag{}, errors.New("provide an explicit image tag such as registry.example/team/app:v1")
	}
	return tag, nil
}

func validImageRepository(repository name.Repository) bool {
	if !registryPart.MatchString(repository.RegistryStr()) {
		return false
	}
	for part := range strings.SplitSeq(repository.RepositoryStr(), "/") {
		if !repositoryPart.MatchString(part) {
			return false
		}
	}
	return true
}

func inspectImageForPublish(ctx context.Context, tag name.Tag) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", "image", "inspect", "--platform", appspec.ExactImagePlatform,
		"--format", "{{.Os}}/{{.Architecture}} {{.Id}}", tag.Name())
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return "", imageCommandError(ctx, err, "could not inspect the local linux/amd64 image. Check Docker and the image tag")
	}
	fields := strings.Fields(string(out))
	if len(fields) != 2 || fields[0] != appspec.ExactImagePlatform || !imageSHA256.MatchString(fields[1]) {
		return "", errors.New("local image did not report a linux/amd64 image ID")
	}
	return fields[1], nil
}

// pushLocalImage pushes the exported local image. auth nil uses the Docker credential
// configuration; a platform-registry push passes its in-memory credential (ADR-118).
func pushLocalImage(ctx context.Context, tag name.Tag, imageID string, base http.RoundTripper, auth authn.Authenticator) (ref name.Digest, configDigest string, result error) {
	dir, err := os.MkdirTemp("", "sema-image-export-")
	if err != nil {
		return ref, "", err
	}
	defer func() { result = errors.Join(result, os.RemoveAll(dir)) }()
	archive := filepath.Join(dir, "image.tar")
	cmd := exec.CommandContext(ctx, "docker", "image", "save", "--platform", appspec.ExactImagePlatform, "--output", archive, tag.Name())
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return ref, "", imageCommandError(ctx, err, "Docker could not export the local linux/amd64 image")
	}
	// Docker exports the selected platform as one image. The OCI client uploads
	// from the private archive, then the CLI verifies the registry bytes by digest.
	image, err := tarball.ImageFromPath(archive, nil)
	if err != nil {
		return ref, "", errors.New("docker export did not contain one readable image")
	}
	config, err := image.ConfigName()
	if err != nil {
		return ref, "", errors.New("could not compute the exported image config digest")
	}
	if config.String() != imageID {
		if err := verifyArchiveImageID(ctx, archive, imageID, config.String()); err != nil {
			return ref, "", err
		}
	}
	digest, err := image.Digest()
	if err != nil {
		return ref, "", errors.New("could not compute the exported image manifest digest")
	}
	ref = tag.Context().Digest(digest.String())
	// Verify the artifact before making any registry mutation.
	if err := verifyExportedImage(image, ref); err != nil {
		return ref, "", err
	}
	authOption := remote.WithAuthFromKeychain(authn.DefaultKeychain)
	if auth != nil {
		authOption = remote.WithAuth(auth)
	}
	if err := remote.Write(tag, image, remote.WithContext(ctx), authOption,
		remote.WithTransport(registryTransport{base: base, host: tag.RegistryStr()}),
		remote.WithRetryPredicate(func(error) bool { return false }), remote.WithRetryStatusCodes()); err != nil {
		return ref, "", fmt.Errorf("push of %s was unconfirmed: %w", ref.Name(), safeRegistryError(ctx, err))
	}
	return ref, config.String(), nil
}

func verifyExportedImage(image v1.Image, ref name.Digest) error {
	manifest, err := image.RawManifest()
	if err != nil {
		return errors.New("could not read the exported image manifest")
	}
	config, err := image.RawConfigFile()
	if err != nil {
		return errors.New("could not read the exported image config")
	}
	_, err = (appspec.ImageProof{Root: manifest, Config: config}).Resolve(ref.Name())
	return err
}

// Docker's containerd image store can report a manifest or index ID. Resolve that
// exact digest through the exported OCI documents to bind it to the selected config.
func verifyArchiveImageID(ctx context.Context, archive, imageID, configDigest string) error {
	root, err := readArchiveImageDocument(archive, imageID)
	if err != nil {
		return err
	}
	_, image, err := appspec.CollectImageProof(ctx, "docker.local/export@"+imageID, root,
		func(_ context.Context, digest string, _ bool) ([]byte, error) {
			return readArchiveImageDocument(archive, digest)
		})
	if err != nil || image.ConfigDigest != configDigest {
		return errors.New("docker export did not match the inspected linux/amd64 image")
	}
	return nil
}

func readArchiveImageDocument(archive, digest string) ([]byte, error) {
	if !imageSHA256.MatchString(digest) {
		return nil, errors.New("docker export contains an invalid digest")
	}
	file, err := os.Open(archive)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	wanted := "blobs/sha256/" + strings.TrimPrefix(digest, "sha256:")
	entries := tar.NewReader(file)
	for {
		entry, err := entries.Next()
		if err != nil {
			return nil, errors.New("docker export did not contain the inspected image document")
		}
		if strings.TrimPrefix(entry.Name, "./") == wanted && entry.Typeflag == tar.TypeReg && entry.Size <= appspec.MaxImageDocument {
			return io.ReadAll(entries)
		}
	}
}

func imageCommandError(ctx context.Context, err error, message string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, exec.ErrNotFound) {
		return errors.New("docker CLI is missing from PATH")
	}
	return errors.New(message)
}

func checkImageProofOutput(path string) error {
	if _, err := os.Lstat(path); err == nil || !errors.Is(err, os.ErrNotExist) {
		return errors.New("image proof output must be a new file")
	}
	if dir, err := os.Stat(filepath.Dir(path)); err != nil || !dir.IsDir() {
		return errors.New("image proof output parent must be an existing directory")
	}
	return nil
}

func writeImageProof(path string, proof appspec.ImageProof) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".sema-image-proof-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	writeErr := json.NewEncoder(file).Encode(proof)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	if err := os.Link(file.Name(), path); err != nil {
		return fmt.Errorf("publish image proof without replacing an existing file: %w", err)
	}
	return nil
}
