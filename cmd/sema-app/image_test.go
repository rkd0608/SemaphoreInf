package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

func TestImagePublishReadsExactRegistryDocuments(t *testing.T) {
	const user, password = "fixture-user", "private-fixture-registry-value"
	const manifestType = "application/vnd.oci.image.manifest.v1+json"
	digest := func(data []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(data)) }
	config := []byte(`{"os":"linux","architecture":"amd64"}`)
	manifest := []byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":%q,"size":%d}}`, manifestType, digest(config), len(config)))
	child := fmt.Sprintf(`{"mediaType":%q,"digest":%q,"size":%d,"platform":{"os":"linux","architecture":"amd64"}}`, manifestType, digest(manifest), len(manifest))
	index := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[` + child + `]}`)
	ambiguous := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[` + child + `,` + child + `]}`)
	wrongConfig := []byte(`{"os":"linux","architecture":"arm64"}`)
	wrongManifest := []byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":%q,"size":%d}}`, manifestType, digest(wrongConfig), len(wrongConfig)))
	tooLarge := bytes.Repeat([]byte{' '}, appspec.MaxImageDocument+1)
	registry := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/" {
			w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if gotUser, gotPassword, ok := r.BasicAuth(); !ok || gotUser != user || gotPassword != password {
			http.Error(w, "fixture requires scoped credentials", http.StatusUnauthorized)
			return
		}
		const prefix = "/v2/team/app/"
		switch r.URL.Path {
		case prefix + "manifests/" + digest(index):
			_, _ = w.Write(index)
		case prefix + "manifests/" + digest(ambiguous):
			_, _ = w.Write(ambiguous)
		case prefix + "manifests/" + digest(manifest):
			_, _ = w.Write(manifest)
		case prefix + "manifests/" + digest(wrongManifest):
			_, _ = w.Write(wrongManifest)
		case prefix + "manifests/" + digest(tooLarge):
			_, _ = w.Write(tooLarge)
		case prefix + "blobs/" + digest(config):
			_, _ = w.Write(config)
		case prefix + "blobs/" + digest(wrongConfig):
			_, _ = w.Write(wrongConfig)
		default:
			http.Error(w, "unexpected registry path", http.StatusNotFound)
		}
	}))
	defer registry.Close()
	collect := func(doc []byte, auth authn.Authenticator) (appspec.ImageProof, appspec.ResolvedImage, error) {
		t.Helper()
		ref, err := name.NewDigest(strings.TrimPrefix(registry.URL, "https://")+"/team/app@"+digest(doc), name.StrictValidation)
		if err != nil {
			t.Fatal(err)
		}
		return collectImageDocuments(t.Context(), ref, auth, registry.Client().Transport)
	}
	auth := &authn.Basic{Username: user, Password: password}
	proof, image, err := collect(index, auth)
	if err != nil || !bytes.Equal(proof.Root, index) || !bytes.Equal(proof.Manifest, manifest) || !bytes.Equal(proof.Config, config) ||
		!strings.HasSuffix(image.Reference, "@"+digest(manifest)) || image.ConfigDigest != digest(config) || image.Platform != appspec.ExactImagePlatform {
		t.Fatalf("incorrect index proof: %+v, %v", image, err)
	}
	file := filepath.Join(t.TempDir(), "proof.json")
	if err := writeImageProof(file, proof); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeImageProof(file, appspec.ImageProof{}); err == nil {
		t.Fatal("proof output was overwritten")
	}
	after, err := os.ReadFile(file)
	if err != nil || !bytes.Equal(before, after) || bytes.Contains(after, []byte(password)) {
		t.Fatal("failed publication modified the existing proof or disclosed credentials")
	}
	var saved appspec.ImageProof
	if err := json.Unmarshal(after, &saved); err != nil || !bytes.Equal(saved.Manifest, manifest) {
		t.Fatal("saved proof did not preserve exact manifest bytes")
	}
	for _, doc := range [][]byte{ambiguous, wrongManifest, tooLarge} {
		if _, _, err := collect(doc, auth); err == nil || strings.Contains(err.Error(), password) {
			t.Fatal("invalid registry document accepted or credentials disclosed")
		}
	}
	if _, _, err := collect(index, authn.Anonymous); err == nil {
		t.Fatal("private registry proof succeeded without a credential")
	}
}

func TestImageBuildUsesSecretMount(t *testing.T) {
	dir := t.TempDir()
	contextDir := filepath.Join(dir, "build-context")
	if err := os.Mkdir(contextDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(contextDir, "Dockerfile"), []byte("FROM scratch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const secret = "private-build-fixture-value"
	t.Setenv("BUILD_TEST_CREDENTIAL", secret)
	t.Setenv("SEMA_TEST_IMAGE_ARGS", filepath.Join(dir, "args"))
	t.Setenv("PATH", dir)
	const imageID = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	script := `#!/bin/sh
if [ "$1" = buildx ]; then
    printf '%s\n' "$@" > "$SEMA_TEST_IMAGE_ARGS"
    printf '%s\n' "$BUILD_TEST_CREDENTIAL" >&2
    exit 0
fi
printf '%s\n' 'linux/amd64 ` + imageID + `'
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runImageBuild([]string{
		"--tag", "registry.example/team/app:v1", "--context", contextDir,
		"--secret", "dependency=BUILD_TEST_CREDENTIAL",
	}, &out); err != nil {
		t.Fatal(err)
	}
	args, err := os.ReadFile(os.Getenv("SEMA_TEST_IMAGE_ARGS"))
	if err != nil || !bytes.Contains(args, []byte("--secret\ntype=env,id=dependency,env=BUILD_TEST_CREDENTIAL\n")) ||
		!bytes.Contains(args, []byte("--platform\nlinux/amd64\n")) || bytes.Contains(args, []byte(secret)) ||
		bytes.Contains(out.Bytes(), []byte(secret)) || !strings.Contains(out.String(), imageID) {
		t.Fatal("unexpected BuildKit invocation or receipt")
	}
	if err := runImagePublish([]string{"--image", "registry.example/team/app:latest", "--proof-out", filepath.Join(dir, "proof")}, io.Discard); err == nil {
		t.Fatal("digest import accepted a moving tag")
	}
}
