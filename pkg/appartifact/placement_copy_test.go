package appartifact

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// versionedS3 is a minimal in-process, path-style, versioned S3 endpoint. It records every
// access key that signed a request, so tests can prove which credentials reached which store.
type versionedS3 struct {
	mu       sync.Mutex
	objects  map[string][]objectVersion // bucket/key -> versions, newest last
	keys     map[string]bool
	puts     int
	deletes  int
	sequence int
}

func (f *versionedS3) listVersions(w http.ResponseWriter, bucket, prefix string) {
	var b strings.Builder
	b.WriteString(`<ListVersionsResult><Name>` + bucket + `</Name><IsTruncated>false</IsTruncated>`)
	for name, versions := range f.objects {
		key, found := strings.CutPrefix(name, bucket+"/")
		if !found || !strings.HasPrefix(key, prefix) {
			continue
		}
		for _, v := range versions {
			b.WriteString(`<Version><Key>` + key + `</Key><VersionId>` + v.id + `</VersionId><Size>` + strconv.Itoa(len(v.data)) + `</Size></Version>`)
		}
	}
	b.WriteString(`</ListVersionsResult>`)
	w.Header().Set("Content-Type", "application/xml")
	_, _ = io.WriteString(w, b.String())
}

func (f *versionedS3) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for name, versions := range f.objects {
		if strings.HasPrefix(name, prefix) {
			n += len(versions)
		}
	}
	return n
}

type objectVersion struct {
	id       string
	data     []byte
	metadata map[string]string
}

var accessKeyPattern = regexp.MustCompile(`Credential=([^/]+)/`)

func newVersionedS3(t *testing.T) (*versionedS3, string) {
	t.Helper()
	fake := &versionedS3{objects: map[string][]objectVersion{}, keys: map[string]bool{}}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	return fake, server.URL
}

func (f *versionedS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if m := accessKeyPattern.FindStringSubmatch(r.Header.Get("Authorization")); m != nil {
		f.keys[m[1]] = true
	} else if m := accessKeyPattern.FindStringSubmatch("Credential=" + r.URL.Query().Get("X-Amz-Credential")); m != nil {
		f.keys[m[1]] = true
	}
	name := strings.TrimPrefix(r.URL.Path, "/")
	if r.Method == http.MethodGet && r.URL.Query().Has("versioning") {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, `<VersioningConfiguration><Status>Enabled</Status></VersioningConfiguration>`)
		return
	}
	if r.Method == http.MethodGet && r.URL.Query().Has("versions") {
		f.listVersions(w, name, r.URL.Query().Get("prefix"))
		return
	}
	if r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2" {
		prefix := r.URL.Query().Get("prefix")
		keys := []string{}
		for key, versions := range f.objects {
			file, ok := strings.CutPrefix(key, name+"/")
			if ok && strings.HasPrefix(file, prefix) && len(versions) > 0 && file > r.URL.Query().Get("continuation-token") {
				keys = append(keys, file)
			}
		}
		sort.Strings(keys)
		limit, err := strconv.Atoi(r.URL.Query().Get("max-keys"))
		if err != nil || limit < 1 {
			limit = 1000
		}
		truncated := len(keys) > limit
		if truncated {
			keys = keys[:limit]
		}
		var b strings.Builder
		fmt.Fprintf(&b, `<ListBucketResult><IsTruncated>%t</IsTruncated>`, truncated)
		for _, file := range keys {
			versions := f.objects[name+"/"+file]
			fmt.Fprintf(&b, "<Contents><Key>%s</Key><Size>%d</Size></Contents>", file, len(versions[len(versions)-1].data))
		}
		if truncated {
			fmt.Fprintf(&b, "<NextContinuationToken>%s</NextContinuationToken>", keys[len(keys)-1])
		}
		b.WriteString(`</ListBucketResult>`)
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, b.String())
		return
	}
	switch r.Method {
	case http.MethodDelete:
		want := r.URL.Query().Get("versionId")
		kept := f.objects[name][:0]
		for _, v := range f.objects[name] {
			if v.id != want {
				kept = append(kept, v)
			}
		}
		f.objects[name] = kept
		f.deletes++
		w.WriteHeader(http.StatusNoContent)
	case http.MethodGet, http.MethodHead:
		versions := f.objects[name]
		want := r.URL.Query().Get("versionId")
		for i := len(versions) - 1; i >= 0; i-- {
			if want == "" || versions[i].id == want {
				w.Header().Set("ETag", `"`+versions[i].id+`"`)
				for key, value := range versions[i].metadata {
					w.Header().Set("X-Amz-Meta-"+key, value)
				}
				w.Header().Set("X-Amz-Version-Id", versions[i].id)
				w.Header().Set("Content-Length", strconv.Itoa(len(versions[i].data)))
				if r.Method == http.MethodGet {
					_, _ = w.Write(versions[i].data)
				}
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `<Error><Code>NoSuchKey</Code></Error>`)
	case http.MethodPut:
		body, err := readS3Body(r)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if match := r.Header.Get("If-Match"); match != "" && (len(f.objects[name]) == 0 || match != `"`+f.objects[name][len(f.objects[name])-1].id+`"`) {
			w.WriteHeader(http.StatusPreconditionFailed)
			_, _ = io.WriteString(w, `<Error><Code>PreconditionFailed</Code></Error>`)
			return
		}
		if r.Header.Get("If-None-Match") == "*" && len(f.objects[name]) > 0 {
			w.WriteHeader(http.StatusPreconditionFailed)
			_, _ = io.WriteString(w, `<Error><Code>PreconditionFailed</Code></Error>`)
			return
		}
		if want := r.Header.Get("X-Amz-Checksum-Sha256"); want != "" {
			got := sha256.Sum256(body)
			if base64.StdEncoding.EncodeToString(got[:]) != want {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `<Error><Code>BadDigest</Code></Error>`)
				return
			}
		}
		f.sequence++
		f.puts++
		id := fmt.Sprintf("v%06d", f.sequence)
		metadata := map[string]string{}
		for key, values := range r.Header {
			if strings.HasPrefix(strings.ToLower(key), "x-amz-meta-") {
				metadata[strings.TrimPrefix(strings.ToLower(key), "x-amz-meta-")] = values[0]
			}
		}
		f.objects[name] = append(f.objects[name], objectVersion{id: id, data: body, metadata: metadata})
		w.Header().Set("X-Amz-Version-Id", id)
		w.Header().Set("ETag", `"`+id+`"`)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// readS3Body accepts plain bodies and the SDK's aws-chunked encoding.
func readS3Body(r *http.Request) ([]byte, error) {
	if !strings.Contains(r.Header.Get("Content-Encoding"), "aws-chunked") &&
		!strings.HasPrefix(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING-") {
		return io.ReadAll(r.Body)
	}
	reader := bufio.NewReader(r.Body)
	var out bytes.Buffer
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return nil, err
		}
		size, err := strconv.ParseInt(strings.TrimSpace(strings.SplitN(line, ";", 2)[0]), 16, 64)
		if err != nil {
			return nil, err
		}
		if size == 0 {
			return out.Bytes(), nil
		}
		if _, err := io.CopyN(&out, reader, size); err != nil {
			return nil, err
		}
		if _, err := reader.Discard(2); err != nil {
			return nil, err
		}
	}
}

func (f *versionedS3) corruptLatest(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	versions := f.objects[name]
	versions[len(versions)-1].data[0] ^= 1
}

func (f *versionedS3) stats() (map[string]bool, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	keys := map[string]bool{}
	for k := range f.keys {
		keys[k] = true
	}
	return keys, f.puts
}

func fakeObjectStore(t *testing.T, endpoint, bucket, key string) (*ObjectStore, *s3.Client) {
	t.Helper()
	client := s3.New(s3.Options{
		Region: "us-east-1", BaseEndpoint: aws.String(endpoint), UsePathStyle: true, RetryMaxAttempts: 1,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: key, SecretAccessKey: key + "-secret"}, nil
		}),
	})
	store, err := NewObjectStore(client, bucket)
	if err != nil {
		t.Fatal(err)
	}
	return store, client
}

func placementFixture(t *testing.T) (appspec.Spec, appspec.ArtifactManifest, map[string][]byte) {
	t.Helper()
	spec, err := appspec.Load("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	large := bytes.Repeat([]byte("weights!"), int(ObjectChunkBytes/8)+3) // spans two parts
	files := map[string][]byte{"weights/large": large, "config.json": []byte(`{"layers":2}`), "empty": nil}
	digest := func(data []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(data)) }
	manifest := appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot}
	for path, data := range files {
		manifest.Files = append(manifest.Files, appspec.ArtifactFile{Path: path, Size: int64(len(data)), SHA256: digest(data)})
	}
	manifest = manifest.Canonical()
	spec.Artifacts = &manifest
	return spec, manifest, files
}

func TestCopyBundleToPlacementStoreUsesOnlyPlacementCredentials(t *testing.T) {
	ctx := t.Context()
	spec, manifest, files := placementFixture(t)
	org := "org_" + strings.Repeat("3", 64)
	platformS3, platformURL := newVersionedS3(t)
	placementS3, placementURL := newVersionedS3(t)
	platform, platformClient := fakeObjectStore(t, platformURL, "platform-artifacts", "PLATFORMKEY")
	placement, _ := fakeObjectStore(t, placementURL, "nebius-artifacts", "PLACEMENTKEY")
	prefix, err := ObjectPrefix(org, spec.Name, manifest)
	if err != nil {
		t.Fatal(err)
	}
	for path, data := range files {
		if _, err := platformClient.PutObject(ctx, &s3.PutObjectInput{
			Bucket: aws.String("platform-artifacts"), Key: aws.String(prefix + "files/" + path), Body: bytes.NewReader(data),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := platform.CopyBundle(ctx, placement, org, spec.Name, manifest); !errors.Is(err, ErrUploadNotFound) {
		t.Fatalf("copied an incomplete bundle: %v", err)
	}
	if err := platform.Complete(ctx, org, spec.Name, manifest); err != nil {
		t.Fatal(err)
	}
	// A later overwrite of the source cannot change what is copied: the receipt pins versions.
	if _, err := platformClient.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String("platform-artifacts"), Key: aws.String(prefix + "files/config.json"), Body: strings.NewReader(`{"layers":9}`),
	}); err != nil {
		t.Fatal(err)
	}
	got, err := platform.CopyBundle(ctx, placement, org, spec.Name, manifest)
	if err != nil || got != prefix {
		t.Fatalf("copy: %q %v", got, err)
	}
	placementKeys, puts := placementS3.stats()
	platformKeys, _ := platformS3.stats()
	if len(placementKeys) != 1 || !placementKeys["PLACEMENTKEY"] {
		t.Fatalf("placement store saw keys %v", placementKeys)
	}
	if platformKeys["PLACEMENTKEY"] {
		t.Fatal("placement credentials reached the platform store")
	}
	// Two parts for the large file, one each for the others, a blob receipt per file and the
	// bundle receipt.
	if puts != 8 {
		t.Fatalf("placement puts = %d", puts)
	}
	// A repeated copy verifies the existing receipt and writes nothing.
	if _, err := platform.CopyBundle(ctx, placement, org, spec.Name, manifest); err != nil {
		t.Fatal(err)
	}
	if _, again := placementS3.stats(); again != puts {
		t.Fatalf("repeat copy wrote %d objects", again-puts)
	}
	// Grants come from the placement store only, and a worker materializes the exact bytes.
	grants, err := placement.DownloadGrants(ctx, org, spec.Name, manifest)
	if err != nil {
		t.Fatal(err)
	}
	placementHost := mustHost(t, placementURL)
	for _, grant := range grants {
		for _, part := range grant.Parts {
			if mustHost(t, part.URL) != placementHost || strings.Contains(part.URL, "PLATFORMKEY") {
				t.Fatalf("grant %s is not scoped to the placement", part.URL)
			}
		}
	}
	root := filepath.Join(t.TempDir(), "store")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	local, err := OpenLocal(root)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := manifest.Digest()
	if id, err := local.PrepareFromObjects(ctx, org, spec, grants); err != nil || id != want {
		t.Fatalf("prepare from placement copy: %q %v", id, err)
	}
	mount, err := local.Verify(ctx, org, spec)
	if err != nil {
		t.Fatal(err)
	}
	if content, err := os.ReadFile(filepath.Join(mount, "config.json")); err != nil || string(content) != `{"layers":2}` {
		t.Fatalf("worker read %q %v", content, err)
	}
	// A chunked copy can itself be copied onward (parts are read by exact version).
	_, onwardURL := newVersionedS3(t)
	second, _ := fakeObjectStore(t, onwardURL, "second-placement", "SECONDKEY")
	if _, err := placement.CopyBundle(ctx, second, org, spec.Name, manifest); err != nil {
		t.Fatalf("copy from a chunked receipt: %v", err)
	}
}

func TestCopyBundleRefusesAlteredSourceBytes(t *testing.T) {
	ctx := t.Context()
	spec, manifest, files := placementFixture(t)
	org := "org_" + strings.Repeat("4", 64)
	platformS3, platformURL := newVersionedS3(t)
	_, placementURL := newVersionedS3(t)
	platform, platformClient := fakeObjectStore(t, platformURL, "platform-artifacts", "PLATFORMKEY")
	placement, _ := fakeObjectStore(t, placementURL, "nebius-artifacts", "PLACEMENTKEY")
	prefix, _ := ObjectPrefix(org, spec.Name, manifest)
	for path, data := range files {
		if _, err := platformClient.PutObject(ctx, &s3.PutObjectInput{
			Bucket: aws.String("platform-artifacts"), Key: aws.String(prefix + "files/" + path), Body: bytes.NewReader(data),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := platform.Complete(ctx, org, spec.Name, manifest); err != nil {
		t.Fatal(err)
	}
	// Bytes behind a pinned version change after verification (storage corruption).
	platformS3.corruptLatest("platform-artifacts/" + prefix + "files/weights/large")
	if _, err := platform.CopyBundle(ctx, placement, org, spec.Name, manifest); !errors.Is(err, errArtifactMismatch) {
		t.Fatalf("copied altered bytes: %v", err)
	}
	if _, err := placement.DownloadGrants(ctx, org, spec.Name, manifest); !errors.Is(err, ErrUploadNotFound) {
		t.Fatalf("a failed copy left a usable receipt: %v", err)
	}
	if _, err := platform.CopyBundle(ctx, platform, org, spec.Name, manifest); err == nil {
		t.Fatal("copied a bundle onto its own store")
	}
}

func mustHost(t *testing.T, raw string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u.Host
}

func TestDeleteBundleRemovesEveryVersionReceiptFirst(t *testing.T) {
	ctx := t.Context()
	spec, manifest, files := placementFixture(t)
	org := "org_" + strings.Repeat("6", 64)
	_, platformURL := newVersionedS3(t)
	placementS3, placementURL := newVersionedS3(t)
	platform, platformClient := fakeObjectStore(t, platformURL, "platform-artifacts", "PLATFORMKEY")
	placement, _ := fakeObjectStore(t, placementURL, "nebius-artifacts", "PLACEMENTKEY")
	prefix, _ := ObjectPrefix(org, spec.Name, manifest)
	for path, data := range files {
		if _, err := platformClient.PutObject(ctx, &s3.PutObjectInput{
			Bucket: aws.String("platform-artifacts"), Key: aws.String(prefix + "files/" + path), Body: bytes.NewReader(data),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := platform.Complete(ctx, org, spec.Name, manifest); err != nil {
		t.Fatal(err)
	}
	if _, err := platform.CopyBundle(ctx, placement, org, spec.Name, manifest); err != nil {
		t.Fatal(err)
	}
	// Another bundle in the same bucket must survive.
	if _, err := placementS3Put(ctx, placement, "release-artifacts/other/keep", []byte("other")); err != nil {
		t.Fatal(err)
	}
	if placementS3.count("nebius-artifacts/"+prefix) == 0 {
		t.Fatal("fixture copy is empty")
	}
	if err := placement.DeleteBundle(ctx, prefix); err != nil {
		t.Fatal(err)
	}
	if n := placementS3.count("nebius-artifacts/" + prefix); n != 0 {
		t.Fatalf("%d object versions survived", n)
	}
	if placementS3.count("nebius-artifacts/release-artifacts/other/") != 1 {
		t.Fatal("another bundle was deleted")
	}
	if _, err := placement.DownloadGrants(ctx, org, spec.Name, manifest); !errors.Is(err, ErrUploadNotFound) {
		t.Fatalf("deleted copy still grants: %v", err)
	}
	// Deleting again is a no-op; a prefix outside release artifacts is refused.
	if err := placement.DeleteBundle(ctx, prefix); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "release-artifacts/", "other/prefix/", "release-artifacts/../x/"} {
		if err := placement.DeleteBundle(ctx, bad); err == nil {
			t.Fatalf("prefix %q accepted", bad)
		}
	}
}

func placementS3Put(ctx context.Context, store *ObjectStore, key string, data []byte) (string, error) {
	out, err := store.client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(store.bucket), Key: aws.String(key), Body: bytes.NewReader(data)})
	if err != nil {
		return "", err
	}
	return aws.ToString(out.VersionId), nil
}

// A new revision copies only the files the placement does not hold for that organization.
func TestCopyBundleReusesUnchangedFilesWithinOneOrganization(t *testing.T) {
	ctx := t.Context()
	spec, manifest, files := placementFixture(t)
	org := "org_" + strings.Repeat("7", 64)
	_, platformURL := newVersionedS3(t)
	placementS3, placementURL := newVersionedS3(t)
	platform, platformClient := fakeObjectStore(t, platformURL, "platform-artifacts", "PLATFORMKEY")
	placement, _ := fakeObjectStore(t, placementURL, "nebius-artifacts", "PLACEMENTKEY")
	publish := func(org string, m appspec.ArtifactManifest, contents map[string][]byte) {
		t.Helper()
		prefix, err := ObjectPrefix(org, spec.Name, m)
		if err != nil {
			t.Fatal(err)
		}
		for path, data := range contents {
			if _, err := platformClient.PutObject(ctx, &s3.PutObjectInput{
				Bucket: aws.String("platform-artifacts"), Key: aws.String(prefix + "files/" + path), Body: bytes.NewReader(data),
			}); err != nil {
				t.Fatal(err)
			}
		}
		if err := platform.Complete(ctx, org, spec.Name, m); err != nil {
			t.Fatal(err)
		}
		if _, err := platform.CopyBundle(ctx, placement, org, spec.Name, m); err != nil {
			t.Fatal(err)
		}
	}
	publish(org, manifest, files)
	_, first := placementS3.stats()

	// Revision two changes only the small config file.
	changed := map[string][]byte{}
	for path, data := range files {
		changed[path] = data
	}
	changed["config.json"] = []byte(`{"layers":3}`)
	next := appspec.ArtifactManifest{MountPath: manifest.MountPath}
	for _, f := range manifest.Files {
		data := changed[f.Path]
		next.Files = append(next.Files, appspec.ArtifactFile{Path: f.Path, Size: int64(len(data)), SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(data))})
	}
	next = next.Canonical()
	publish(org, next, changed)
	_, second := placementS3.stats()
	// One part and one blob receipt for the changed file, and the new bundle receipt. The large
	// two-part file and the empty file are reused.
	if got := second - first; got != 3 {
		t.Fatalf("second revision wrote %d objects, want 3", got)
	}
	// A worker of each revision materializes its own exact bytes.
	for _, c := range []struct {
		m    appspec.ArtifactManifest
		want string
	}{{manifest, `{"layers":2}`}, {next, `{"layers":3}`}} {
		grants, err := placement.DownloadGrants(ctx, org, spec.Name, c.m)
		if err != nil {
			t.Fatal(err)
		}
		root := filepath.Join(t.TempDir(), "store")
		if err := os.Mkdir(root, 0o700); err != nil {
			t.Fatal(err)
		}
		local, err := OpenLocal(root)
		if err != nil {
			t.Fatal(err)
		}
		s := spec
		m := c.m
		s.Artifacts = &m
		if _, err := local.PrepareFromObjects(ctx, org, s, grants); err != nil {
			t.Fatal(err)
		}
		mount, err := local.Verify(ctx, org, s)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(filepath.Join(mount, "config.json")); err != nil || string(got) != c.want {
			t.Fatalf("worker read %q, want %q (%v)", got, c.want, err)
		}
	}
	// Another organization with identical files reuses nothing.
	other := "org_" + strings.Repeat("8", 64)
	publish(other, manifest, files)
	_, third := placementS3.stats()
	if got := third - second; got != 8 {
		t.Fatalf("another organization wrote %d objects, want a full copy of 8", got)
	}
	// Deleting a bundle leaves blobs another bundle uses; deleting a blob removes it entirely.
	firstPrefix, _ := ObjectPrefix(org, spec.Name, manifest)
	if err := placement.DeleteBundle(ctx, firstPrefix); err != nil {
		t.Fatal(err)
	}
	if _, err := placement.DownloadGrants(ctx, org, spec.Name, next); err != nil {
		t.Fatalf("revision two lost its files: %v", err)
	}
	if err := placement.DeleteBlob(ctx, org, manifest.Files[0].SHA256); err != nil {
		t.Fatal(err)
	}
	blob, _ := blobPrefix(org, manifest.Files[0].SHA256)
	if n := placementS3.count("nebius-artifacts/" + blob); n != 0 {
		t.Fatalf("%d blob versions survived", n)
	}
	for _, bad := range [][2]string{{"org_x", manifest.Files[0].SHA256}, {org, "sha256:zz"}} {
		if err := placement.DeleteBlob(ctx, bad[0], bad[1]); err == nil {
			t.Fatalf("invalid blob %v accepted", bad)
		}
	}
}
