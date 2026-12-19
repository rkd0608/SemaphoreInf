package appapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// Startup cache transport (ADR-153 agent item 1). A prepared worker looks up, fetches, uploads
// and registers startup cache archives through its own epoch credential: the 20-minute
// artifact credential would expire before a capture that runs after readiness. The directory
// resolves the organization and app from the replica the epoch owns, so a worker never names
// either. An archive is stored as a one-file artifact bundle in that organization's object
// store, under the same upload, completion and signed versioned-grant path as weights.

const (
	startupCacheFile         = "startup-cache.tar.zst"
	startupCacheGrantTTL     = 15 * time.Minute
	maxStartupCacheArchive   = int64(65 << 30) // the 64 GiB content cap plus archive framing
	startupCacheOpLookup     = "startup_cache_lookup"
	startupCacheOpUpload     = "startup_cache_upload"
	startupCacheOpRegister   = "startup_cache_register"
	startupCacheOpOutcome    = "startup_cache_outcome"
	startupCacheUnconfigured = "startup cache object store is not configured"
)

var errStartupCacheUnavailable = errors.New(startupCacheUnconfigured)

// StartupCacheChunk asks for an upload grant for one chunk of the archive.
type StartupCacheChunk struct {
	Offset   int64  `json:"offset"`
	Checksum string `json:"checksum_sha256"`
}

// StartupCacheLookup is a lookup's answer: the record and a signed grant for its archive.
type StartupCacheLookup struct {
	Found  bool                      `json:"found"`
	Record appdir.StartupCacheRecord `json:"record"`
	Grant  *appartifact.ObjectGrant  `json:"grant,omitempty"`
}

// startupCacheObjects is the object store subset the transport uses.
type startupCacheObjects interface {
	StartUpload(ctx context.Context, org, app string, manifest appspec.ArtifactManifest) (appartifact.UploadStatus, error)
	SignUploadChunk(ctx context.Context, org, app, id string, index int, offset int64, checksum string) (appartifact.UploadGrant, error)
	CompleteUpload(ctx context.Context, org, app, id string) (appartifact.UploadStatus, error)
	DownloadGrantsUntil(ctx context.Context, org, app string, manifest appspec.ArtifactManifest, expires time.Time) ([]appartifact.ObjectGrant, error)
}

// startupCacheStore is the directory subset the transport uses.
type startupCacheStore interface {
	appdir.StartupCacheDirectory
	StartupCacheOwner(ctx context.Context, m appdir.Member, replica string) (appdir.StartupCacheOwner, error)
	StartupCacheSource(ctx context.Context, m appdir.Member, replica string, rec appdir.StartupCacheRecord) (appdir.StartupCacheOwner, error)
}

// startupCacheManifest is the one-file bundle an archive is stored as. Its digest names the
// object prefix, so two archives never share objects.
func startupCacheManifest(rec appdir.StartupCacheRecord) appspec.ArtifactManifest {
	return appspec.ArtifactManifest{MountPath: "/semaphore/artifacts", Files: []appspec.ArtifactFile{
		{Path: startupCacheFile, Size: rec.ArchiveBytes, SHA256: "sha256:" + rec.ArchiveSHA256},
	}}
}

func validCacheRecord(rec *appdir.StartupCacheRecord) error {
	if rec == nil {
		return fmt.Errorf("%w: startup cache record required", appdir.ErrInvalid)
	}
	if err := rec.Validate(); err != nil {
		return err
	}
	if rec.ArchiveBytes > maxStartupCacheArchive {
		return fmt.Errorf("%w: startup cache archive too large", appdir.ErrInvalid)
	}
	return nil
}

// startupCacheObjects returns the home object store, or nil when none is set.
func (s *Server) startupCacheObjects() startupCacheObjects {
	if s.objects == nil {
		return nil
	}
	return s.objects
}

// serveStartupCache runs one startup cache operation for a prepared worker epoch.
func serveStartupCache(ctx context.Context, objects startupCacheObjects, d startupCacheStore, m appdir.Member, op string, req agentRequest) (any, error) {
	if op == startupCacheOpOutcome {
		return nil, d.RecordStartupCacheOutcome(ctx, m, req.ReplicaID, req.Outcome)
	}
	if objects == nil {
		return nil, errStartupCacheUnavailable
	}
	switch op {
	case startupCacheOpLookup:
		return lookupStartupCache(ctx, objects, d, m, req)
	case startupCacheOpUpload:
		if err := validCacheRecord(req.StartupCache); err != nil {
			return nil, err
		}
		owner, err := d.StartupCacheOwner(ctx, m, req.ReplicaID)
		if err != nil {
			return nil, err
		}
		manifest := startupCacheManifest(*req.StartupCache)
		if req.CacheChunk == nil {
			return objects.StartUpload(ctx, owner.Org, owner.App, manifest)
		}
		id, err := manifest.Digest()
		if err != nil {
			return nil, err
		}
		return objects.SignUploadChunk(ctx, owner.Org, owner.App, id, 0, req.CacheChunk.Offset, req.CacheChunk.Checksum)
	case startupCacheOpRegister:
		if err := validCacheRecord(req.StartupCache); err != nil {
			return nil, err
		}
		owner, err := d.StartupCacheOwner(ctx, m, req.ReplicaID)
		if err != nil {
			return nil, err
		}
		id, err := startupCacheManifest(*req.StartupCache).Digest()
		if err != nil {
			return nil, err
		}
		// Completion re-hashes every chunk against the manifest's size and SHA-256 before
		// it publishes; only a completed archive is registered.
		status, err := objects.CompleteUpload(ctx, owner.Org, owner.App, id)
		if err != nil {
			return nil, err
		}
		if !status.Complete {
			return nil, appdir.ErrStateConflict
		}
		rec := *req.StartupCache
		rec.Catalog = false // the directory decides whether the owner is the catalog
		return nil, d.RegisterStartupCache(ctx, m, req.ReplicaID, rec)
	}
	return nil, fmt.Errorf("%w: unknown startup cache operation", appdir.ErrInvalid)
}

func lookupStartupCache(ctx context.Context, objects startupCacheObjects, d startupCacheStore, m appdir.Member, req agentRequest) (StartupCacheLookup, error) {
	rec, found, err := d.LookupStartupCache(ctx, m, req.ReplicaID, req.CacheKey)
	if err != nil || !found {
		return StartupCacheLookup{}, err
	}
	owner, err := d.StartupCacheSource(ctx, m, req.ReplicaID, rec)
	if errors.Is(err, appdir.ErrNotFound) {
		return StartupCacheLookup{}, nil // registered and removed between the two reads
	}
	if err != nil {
		return StartupCacheLookup{}, err
	}
	grants, err := objects.DownloadGrantsUntil(ctx, owner.Org, owner.App, startupCacheManifest(rec), time.Now().Add(startupCacheGrantTTL))
	if err != nil {
		return StartupCacheLookup{}, err
	}
	if len(grants) != 1 {
		return StartupCacheLookup{}, errors.New("startup cache: archive grant missing")
	}
	return StartupCacheLookup{Found: true, Record: rec, Grant: &grants[0]}, nil
}

// LookupStartupCache asks the directory for the cache registered under key for a replica
// this epoch owns.
func (c *PreparedWorkerClient) LookupStartupCache(ctx context.Context, m appdir.Member, replica, key string) (StartupCacheLookup, error) {
	a, err := c.current()
	if err != nil {
		return StartupCacheLookup{}, err
	}
	var out StartupCacheLookup
	err = a.do(ctx, startupCacheOpLookup, agentRequest{Member: m, ReplicaID: replica, CacheKey: key}, &out)
	if err == nil && out.Found && (out.Grant == nil || out.Record.Key != key) {
		err = errors.New("startup cache: invalid lookup answer")
	}
	return out, err
}

// FetchStartupCache downloads a looked-up archive to path, verified at the record's size and
// SHA-256.
func FetchStartupCache(ctx context.Context, found StartupCacheLookup, path string) error {
	if !found.Found || found.Grant == nil {
		return errors.New("startup cache: nothing to fetch")
	}
	return appartifact.FetchObjectFile(ctx, *found.Grant, found.Record.ArchiveBytes, found.Record.ArchiveSHA256, path)
}

// StoreStartupCache uploads the archive at path in chunks and registers it under rec.Key.
// Chunks the store already holds (an interrupted earlier attempt) are skipped.
func (c *PreparedWorkerClient) StoreStartupCache(ctx context.Context, m appdir.Member, replica string, rec appdir.StartupCacheRecord, path string) error {
	a, err := c.current()
	if err != nil {
		return err
	}
	if err := validCacheRecord(&rec); err != nil {
		return err
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	if info, err := file.Stat(); err != nil || info.Size() != rec.ArchiveBytes {
		return errors.New("startup cache: archive size does not match its record")
	}
	var status appartifact.UploadStatus
	if err := a.do(ctx, startupCacheOpUpload, agentRequest{Member: m, ReplicaID: replica, StartupCache: &rec}, &status); err != nil {
		return err
	}
	if !status.Complete {
		if len(status.Files) != 1 {
			return errors.New("startup cache: unexpected upload status")
		}
		buffer := make([]byte, appartifact.ObjectChunkBytes)
		for offset := status.Files[0].Offset - status.Files[0].Offset%appartifact.ObjectChunkBytes; offset < rec.ArchiveBytes; offset += appartifact.ObjectChunkBytes {
			n, err := file.ReadAt(buffer, offset)
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			chunk := buffer[:n]
			var grant appartifact.UploadGrant
			req := agentRequest{Member: m, ReplicaID: replica, StartupCache: &rec,
				CacheChunk: &StartupCacheChunk{Offset: offset, Checksum: appartifact.ChunkChecksum(chunk)}}
			if err := a.do(ctx, startupCacheOpUpload, req, &grant); err != nil {
				return err
			}
			if err := appartifact.PutObjectChunk(ctx, grant, chunk); err != nil {
				return err
			}
		}
	}
	return a.do(ctx, startupCacheOpRegister, agentRequest{Member: m, ReplicaID: replica, StartupCache: &rec}, nil)
}

// RecordStartupCacheOutcome appends hit, miss or captured to the replica's start timeline.
func (c *PreparedWorkerClient) RecordStartupCacheOutcome(ctx context.Context, m appdir.Member, replica, outcome string) error {
	return c.call(ctx, startupCacheOpOutcome, agentRequest{Member: m, ReplicaID: replica, Outcome: outcome})
}
