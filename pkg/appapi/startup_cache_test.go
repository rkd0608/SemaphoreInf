package appapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// cacheObjects is an object store in memory: uploads land as chunks, completion re-hashes them.
type cacheObjects struct {
	mu       sync.Mutex
	base     string
	uploads  map[string]appspec.ArtifactManifest // by "org/app/id"
	chunks   map[string]map[int64][]byte
	complete map[string][]byte
	signed   int
}

func newCacheObjects() *cacheObjects {
	return &cacheObjects{uploads: map[string]appspec.ArtifactManifest{}, chunks: map[string]map[int64][]byte{}, complete: map[string][]byte{}}
}

func objKey(org, app, id string) string { return org + "/" + app + "/" + id }

func (o *cacheObjects) StartUpload(_ context.Context, org, app string, manifest appspec.ArtifactManifest) (appartifact.UploadStatus, error) {
	id, err := manifest.Digest()
	if err != nil {
		return appartifact.UploadStatus{}, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	k := objKey(org, app, id)
	o.uploads[k] = manifest
	_, done := o.complete[k]
	return appartifact.UploadStatus{ID: id, Complete: done, Files: []appartifact.UploadFile{{ArtifactFile: manifest.Files[0]}}}, nil
}

func (o *cacheObjects) SignUploadChunk(_ context.Context, org, app, id string, index int, offset int64, checksum string) (appartifact.UploadGrant, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if _, ok := o.uploads[objKey(org, app, id)]; !ok || index != 0 || offset%appartifact.ObjectChunkBytes != 0 {
		return appartifact.UploadGrant{}, appartifact.ErrUploadConflict
	}
	o.signed++
	return appartifact.UploadGrant{
		URL:     o.base + "/put/" + org + "/" + app + "/" + id + "/" + strconv.FormatInt(offset, 10) + "?X-Amz-Signature=s",
		Headers: http.Header{"If-None-Match": {"*"}, "X-Amz-Checksum-Sha256": {checksum}},
	}, nil
}

func (o *cacheObjects) put(k string, offset int64, data []byte) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.chunks[k] == nil {
		o.chunks[k] = map[int64][]byte{}
	}
	o.chunks[k][offset] = data
}

func (o *cacheObjects) CompleteUpload(_ context.Context, org, app, id string) (appartifact.UploadStatus, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	k := objKey(org, app, id)
	manifest, ok := o.uploads[k]
	if !ok {
		return appartifact.UploadStatus{}, appartifact.ErrUploadNotFound
	}
	var all []byte
	for off := int64(0); off < manifest.Files[0].Size; off += appartifact.ObjectChunkBytes {
		all = append(all, o.chunks[k][off]...)
	}
	sum := sha256.Sum256(all)
	if int64(len(all)) != manifest.Files[0].Size || "sha256:"+hex.EncodeToString(sum[:]) != manifest.Files[0].SHA256 {
		return appartifact.UploadStatus{ID: id}, nil
	}
	o.complete[k] = all
	return appartifact.UploadStatus{ID: id, Complete: true}, nil
}

func (o *cacheObjects) DownloadGrantsUntil(_ context.Context, org, app string, manifest appspec.ArtifactManifest, _ time.Time) ([]appartifact.ObjectGrant, error) {
	id, err := manifest.Digest()
	if err != nil {
		return nil, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if _, ok := o.complete[objKey(org, app, id)]; !ok {
		return nil, appartifact.ErrUploadNotFound
	}
	return []appartifact.ObjectGrant{{
		URL:     o.base + "/get/" + org + "/" + app + "/" + id + "?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Expires=60&X-Amz-Signature=t&versionId=v1",
		Version: "v1",
	}}, nil
}

// cacheDirectory is the registry: one replica owned by the epoch, in org_a/app.
type cacheDirectory struct {
	mu       sync.Mutex
	records  map[string]appdir.StartupCacheRecord // by key
	owners   map[string]appdir.StartupCacheOwner  // by key
	outcomes []string
}

var ownerA = appdir.StartupCacheOwner{Org: "org_a", App: "echo", Revision: "rev_1"}

func (d *cacheDirectory) owned(m appdir.Member, replica string) error {
	if m.ID != "w1" || m.Epoch != 1 || replica != "r1" {
		return appdir.ErrStateConflict
	}
	return nil
}

func (d *cacheDirectory) StartupCacheOwner(_ context.Context, m appdir.Member, replica string) (appdir.StartupCacheOwner, error) {
	return ownerA, d.owned(m, replica)
}

func (d *cacheDirectory) StartupCacheSource(_ context.Context, m appdir.Member, replica string, rec appdir.StartupCacheRecord) (appdir.StartupCacheOwner, error) {
	if err := d.owned(m, replica); err != nil {
		return appdir.StartupCacheOwner{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	o, ok := d.owners[rec.Key]
	if !ok {
		return o, appdir.ErrNotFound
	}
	return o, nil
}

func (d *cacheDirectory) LookupStartupCache(_ context.Context, m appdir.Member, replica, key string) (appdir.StartupCacheRecord, bool, error) {
	if err := d.owned(m, replica); err != nil {
		return appdir.StartupCacheRecord{}, false, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	rec, ok := d.records[key]
	return rec, ok, nil
}

func (d *cacheDirectory) StartupCacheTaken(_ context.Context, m appdir.Member, replica, key, replaces string) (bool, error) {
	if err := d.owned(m, replica); err != nil {
		return false, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	old, ok := d.records[key]
	return ok && (replaces == "" || old.ArchiveSHA256 != replaces), nil
}

func (d *cacheDirectory) RegisterStartupCache(_ context.Context, m appdir.Member, replica string, rec appdir.StartupCacheRecord, replaces string) (bool, error) {
	if err := d.owned(m, replica); err != nil {
		return false, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if rec.Catalog {
		return false, errors.New("a worker set the catalog flag")
	}
	if old, ok := d.records[rec.Key]; ok && (replaces == "" || old.ArchiveSHA256 != replaces) {
		return false, nil
	}
	d.records[rec.Key], d.owners[rec.Key] = rec, ownerA
	return true, nil
}

func (d *cacheDirectory) RecordStartupCacheOutcome(_ context.Context, m appdir.Member, replica, outcome string) error {
	if err := d.owned(m, replica); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.outcomes = append(d.outcomes, outcome)
	return nil
}

// cacheAPI serves the agent API's startup cache operations and the object URLs they sign.
func cacheAPI(t *testing.T, objects *cacheObjects, dir startupCacheStore, available bool) *PreparedWorkerClient {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/agent/"):
			var req agentRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				reply(w, http.StatusBadRequest, nil, "invalid agent request")
				return
			}
			var store startupCacheObjects
			if available {
				store = objects
			}
			data, err := serveStartupCache(r.Context(), store, dir, req.Member, strings.TrimPrefix(r.URL.Path, "/v1/agent/"), req)
			switch {
			case errors.Is(err, errStartupCacheUnavailable):
				reply(w, http.StatusServiceUnavailable, nil, startupCacheUnconfigured)
			case errors.Is(err, appdir.ErrStateConflict):
				reply(w, http.StatusConflict, nil, codeStateConflict)
			case err != nil:
				reply(w, http.StatusBadRequest, nil, err.Error())
			default:
				reply(w, http.StatusOK, data, "")
			}
		case strings.HasPrefix(r.URL.Path, "/put/"):
			parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/put/"), "/")
			offset, _ := strconv.ParseInt(parts[3], 10, 64)
			data, _ := io.ReadAll(r.Body)
			if appartifact.ChunkChecksum(data) != r.Header.Get("X-Amz-Checksum-Sha256") {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			objects.put(objKey(parts[0], parts[1], parts[2]), offset, data)
		case strings.HasPrefix(r.URL.Path, "/get/"):
			objects.mu.Lock()
			data := objects.complete[strings.TrimPrefix(r.URL.Path, "/get/")]
			objects.mu.Unlock()
			w.Header().Set("X-Amz-Version-Id", "v1")
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			_, _ = w.Write(data)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	objects.base = server.URL
	a, err := NewAgentClient(server.URL, "ae_0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	return &PreparedWorkerClient{agent: a}
}

func cacheArchive(t *testing.T, size int) (string, appdir.StartupCacheRecord) {
	t.Helper()
	data := bytes.Repeat([]byte("cache!"), size/6+1)[:size]
	path := filepath.Join(t.TempDir(), "capture.tar.zst")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return path, appdir.StartupCacheRecord{Key: strings.Repeat("a", 64), ArchiveSHA256: hex.EncodeToString(sum[:]),
		ArchiveBytes: int64(size), ContentBytes: int64(size) * 3, Files: 4, ManifestSHA256: strings.Repeat("c", 64)}
}

func TestStartupCacheTransportRoundTrip(t *testing.T) {
	objects, dir := newCacheObjects(), &cacheDirectory{records: map[string]appdir.StartupCacheRecord{}, owners: map[string]appdir.StartupCacheOwner{}}
	client := cacheAPI(t, objects, dir, true)
	ctx := t.Context()
	m := appdir.Member{ID: "w1", Kind: appdir.KindAgent, Epoch: 1}
	// Two chunks: the archive spans a chunk boundary.
	path, rec := cacheArchive(t, int(appartifact.ObjectChunkBytes)+4096)

	if res, err := client.LookupStartupCache(ctx, m, "r1", rec.Key); err != nil || res.Found {
		t.Fatalf("empty registry: %+v %v", res, err)
	}
	if err := client.RecordStartupCacheOutcome(ctx, m, "r1", "miss"); err != nil {
		t.Fatal(err)
	}
	withCatalog := rec
	withCatalog.Catalog = true // a worker cannot make its cache a catalog cache
	if ok, err := client.StoreStartupCache(ctx, m, "r1", withCatalog, "", path); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if objects.signed != 2 {
		t.Fatalf("signed %d chunks, want 2", objects.signed)
	}
	res, err := client.LookupStartupCache(ctx, m, "r1", rec.Key)
	if err != nil || !res.Found || res.Record.ArchiveSHA256 != rec.ArchiveSHA256 {
		t.Fatalf("lookup after store: %+v %v", res, err)
	}
	out := filepath.Join(t.TempDir(), "fetched")
	if err := FetchStartupCache(ctx, res, out); err != nil {
		t.Fatal(err)
	}
	want, _ := os.ReadFile(path)
	if got, _ := os.ReadFile(out); !bytes.Equal(got, want) {
		t.Fatal("fetched archive differs from the stored one")
	}
	// A second capture of the key uploads nothing and is told it did not register.
	if ok, err := client.StoreStartupCache(ctx, m, "r1", rec, "", path); err != nil || ok || objects.signed != 2 {
		t.Fatalf("repeat store: %v %v, signed %d", ok, err, objects.signed)
	}
	// A recapture naming the registered archive replaces it.
	newPath, fresh := cacheArchive(t, 2048)
	if ok, err := client.StoreStartupCache(ctx, m, "r1", fresh, rec.ArchiveSHA256, newPath); err != nil || !ok {
		t.Fatalf("recapture: %v %v", ok, err)
	}
	if got, _ := client.LookupStartupCache(ctx, m, "r1", rec.Key); got.Record.ArchiveSHA256 != fresh.ArchiveSHA256 {
		t.Fatalf("recapture did not replace the archive: %+v", got.Record)
	}
	if strings.Join(dir.outcomes, ",") != "miss" {
		t.Fatalf("outcomes %v", dir.outcomes)
	}
}

func TestStartupCacheTransportRefusals(t *testing.T) {
	objects, dir := newCacheObjects(), &cacheDirectory{records: map[string]appdir.StartupCacheRecord{}, owners: map[string]appdir.StartupCacheOwner{}}
	client := cacheAPI(t, objects, dir, true)
	ctx := t.Context()
	m := appdir.Member{ID: "w1", Kind: appdir.KindAgent, Epoch: 1}
	path, rec := cacheArchive(t, 1024)

	// A replica the epoch does not own.
	if _, err := client.LookupStartupCache(ctx, m, "r2", rec.Key); !errors.Is(err, appdir.ErrStateConflict) {
		t.Fatalf("foreign replica: %v", err)
	}
	stale := m
	stale.Epoch = 2
	if _, err := client.StoreStartupCache(ctx, stale, "r1", rec, "", path); !errors.Is(err, appdir.ErrStateConflict) {
		t.Fatalf("other epoch: %v", err)
	}
	// A record whose size does not match the file is never uploaded.
	wrong := rec
	wrong.ArchiveBytes++
	if _, err := client.StoreStartupCache(ctx, m, "r1", wrong, "", path); err == nil {
		t.Fatal("a mismatched archive was uploaded")
	}
	// Bytes that do not hash to the record never complete, so nothing is registered.
	other := rec
	other.ArchiveSHA256 = strings.Repeat("e", 64)
	if _, err := client.StoreStartupCache(ctx, m, "r1", other, "", path); err == nil || len(dir.records) != 0 {
		t.Fatalf("an unverified archive registered: %v %d", err, len(dir.records))
	}
	invalid := rec
	invalid.Key = "not-hex"
	if _, err := serveStartupCache(ctx, objects, dir, m, startupCacheOpRegister, agentRequest{ReplicaID: "r1", StartupCache: &invalid}); !errors.Is(err, appdir.ErrInvalid) {
		t.Fatalf("invalid record: %v", err)
	}
	huge := rec
	huge.ArchiveBytes = maxStartupCacheArchive + 1
	if _, err := serveStartupCache(ctx, objects, dir, m, startupCacheOpUpload, agentRequest{ReplicaID: "r1", StartupCache: &huge}); !errors.Is(err, appdir.ErrInvalid) {
		t.Fatalf("oversized archive: %v", err)
	}
	if _, err := serveStartupCache(ctx, objects, dir, m, startupCacheOpUpload, agentRequest{ReplicaID: "r1"}); !errors.Is(err, appdir.ErrInvalid) {
		t.Fatalf("missing record: %v", err)
	}
}

func TestStartupCacheTransportWithoutObjectStore(t *testing.T) {
	dir := &cacheDirectory{records: map[string]appdir.StartupCacheRecord{}, owners: map[string]appdir.StartupCacheOwner{}}
	client := cacheAPI(t, newCacheObjects(), dir, false)
	m := appdir.Member{ID: "w1", Kind: appdir.KindAgent, Epoch: 1}
	if _, err := client.LookupStartupCache(t.Context(), m, "r1", strings.Repeat("a", 64)); err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("lookup without an object store: %v", err)
	}
	// Outcomes need no object store.
	if err := client.RecordStartupCacheOutcome(t.Context(), m, "r1", "miss"); err != nil {
		t.Fatal(err)
	}
}

func TestStartupCacheLookupSignsTheOwnersArchive(t *testing.T) {
	objects, dir := newCacheObjects(), &cacheDirectory{records: map[string]appdir.StartupCacheRecord{}, owners: map[string]appdir.StartupCacheOwner{}}
	client := cacheAPI(t, objects, dir, true)
	ctx := t.Context()
	m := appdir.Member{ID: "w1", Kind: appdir.KindAgent, Epoch: 1}
	_, rec := cacheArchive(t, 64)
	// A catalog cache: registered by the catalog org, stored under its app.
	catalog := appdir.StartupCacheOwner{Org: "org_catalog", App: "qwen", Revision: "rev_c"}
	manifest := startupCacheManifest(rec)
	id, _ := manifest.Digest()
	objects.complete[objKey(catalog.Org, catalog.App, id)] = []byte("x")
	rec.Catalog = true
	dir.records[rec.Key], dir.owners[rec.Key] = rec, catalog
	res, err := client.LookupStartupCache(ctx, m, "r1", rec.Key)
	if err != nil || !res.Found || !res.Record.Catalog || !strings.Contains(res.Grant.URL, "/get/org_catalog/qwen/"+id) {
		t.Fatalf("catalog lookup: %+v %v", res, err)
	}
	// A record removed between lookup and source read is a miss, not an error.
	delete(dir.owners, rec.Key)
	if res, err := client.LookupStartupCache(ctx, m, "r1", rec.Key); err != nil || res.Found {
		t.Fatalf("vanished record: %+v %v", res, err)
	}
}
