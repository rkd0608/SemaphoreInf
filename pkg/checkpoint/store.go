package checkpoint

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const manifestLimit = 32 << 10

// Store has an explicit per-operation I/O deadline and plaintext byte cap. Callers
// must additionally bound concurrent operations and authorize access before invoking it.
type Store struct {
	Objects  Objects
	Keys     Keys
	Index    Index
	MaxBytes int64
	Timeout  time.Duration
}

type manifest struct {
	Version     int
	ID          string
	Scope       Scope
	PlainSHA256 string
	PlainSize   int64
}

func (s *Store) configured() bool {
	return s.Objects != nil && s.Keys != nil && s.Index != nil && s.MaxBytes > 0 && s.MaxBytes <= 1<<30 && s.Timeout > 0 && s.Timeout <= 5*time.Minute
}

// Save encrypts state and then the manifest; publication is the final authoritative
// transaction. A failed/uncertain write is not retried and may leave invisible objects.
func (s *Store) Save(ctx context.Context, owner Owner, scope Scope, blob []byte) (Record, error) {
	if !s.configured() || owner.Validate() != nil || scope.Validate() != nil ||
		owner.TenantID != scope.TenantID || owner.SessionID != scope.SessionID || owner.LeaseEpoch != scope.LeaseEpoch ||
		len(blob) == 0 || int64(len(blob)) > s.MaxBytes {
		return Record{}, ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	if err := s.Index.CheckCheckpointOwner(ctx, owner); err != nil {
		return Record{}, err
	}
	id := hex.EncodeToString(randomID())
	r := Record{ID: id, Scope: scope, BlobKey: "checkpoints/" + id + "/state", ManifestKey: "checkpoints/" + id + "/manifest"}
	key, wrapped, keyID, err := s.Keys.Generate(ctx, keyContext(r))
	defer clear(key)
	if err != nil {
		return Record{}, err
	}
	gcm, err := aead(key)
	if err != nil {
		return Record{}, err
	}
	r.KeyID, r.WrappedKey = keyID, wrapped
	state := gcm.Seal(nil, nil, blob, associated(r, "state"))
	m, err := json.Marshal(manifest{Version: 1, ID: id, Scope: scope, PlainSHA256: sum(blob), PlainSize: int64(len(blob))})
	if err != nil {
		return Record{}, err
	}
	sealedManifest := gcm.Seal(nil, nil, m, associated(r, "manifest"))
	clear(m)
	r.BlobSize, r.ManifestSize = int64(len(state)), int64(len(sealedManifest))
	r.BlobSHA256, r.ManifestSHA256 = sum(state), sum(sealedManifest)
	if err := r.Validate(); err != nil {
		return Record{}, err
	}
	if err := s.Objects.Put(ctx, r.BlobKey, state); err != nil {
		return Record{}, err
	}
	if err := s.Objects.Put(ctx, r.ManifestKey, sealedManifest); err != nil {
		return Record{}, err
	}
	if err := s.Index.PublishCheckpoint(ctx, owner, r); err != nil {
		return Record{}, err
	}
	return r, nil
}

// Restore verifies the newest committed object pair, falling back only to the previous
// committed record on corruption/missing objects. Authority, KMS and I/O failures stop;
// incompatible pins never silently fall back across a schema/model change.
// The returned bytes are not permission to execute: recheck ownership at engine apply.
func (s *Store) Restore(ctx context.Context, owner Owner, pins Pins) ([]byte, Record, error) {
	if !s.configured() || owner.Validate() != nil {
		return nil, Record{}, ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	records, err := s.Index.LatestCheckpoints(ctx, owner, 2)
	if err != nil {
		return nil, Record{}, err
	}
	for _, r := range records {
		if r.Validate() != nil || r.Scope.TenantID != owner.TenantID || r.Scope.SessionID != owner.SessionID || r.Scope.LeaseEpoch > owner.LeaseEpoch {
			return nil, Record{}, ErrInvalid
		}
		if r.Scope.Pins != pins {
			return nil, Record{}, ErrIncompatible
		}
		blob, err := s.restoreOne(ctx, r)
		if errors.Is(err, ErrUnrecoverable) {
			continue
		}
		if err != nil {
			return nil, Record{}, err
		}
		if err := s.Index.CheckCheckpointOwner(ctx, owner); err != nil {
			clear(blob)
			return nil, Record{}, err
		}
		return blob, r, nil
	}
	return nil, Record{}, ErrUnrecoverable
}

func (s *Store) restoreOne(ctx context.Context, r Record) ([]byte, error) {
	if r.BlobSize > s.MaxBytes+28 || r.ManifestSize > manifestLimit {
		return nil, ErrUnrecoverable
	}
	key, err := s.Keys.Unwrap(ctx, r.KeyID, r.WrappedKey, keyContext(r))
	defer clear(key)
	if err != nil {
		return nil, err
	}
	gcm, err := aead(key)
	if err != nil {
		return nil, err
	}
	m, err := s.read(ctx, r.ManifestKey, r.ManifestSize, r.ManifestSHA256)
	if err != nil {
		return nil, err
	}
	plainManifest, err := gcm.Open(nil, nil, m, associated(r, "manifest"))
	if err != nil {
		return nil, ErrUnrecoverable
	}
	defer clear(plainManifest)
	var decoded manifest
	if json.Unmarshal(plainManifest, &decoded) != nil || decoded.Version != 1 || decoded.ID != r.ID || decoded.Scope != r.Scope || decoded.PlainSize < 1 || decoded.PlainSize > s.MaxBytes {
		return nil, ErrUnrecoverable
	}
	state, err := s.read(ctx, r.BlobKey, r.BlobSize, r.BlobSHA256)
	if err != nil {
		return nil, err
	}
	blob, err := gcm.Open(nil, nil, state, associated(r, "state"))
	if err != nil {
		return nil, ErrUnrecoverable
	}
	if int64(len(blob)) != decoded.PlainSize || sum(blob) != decoded.PlainSHA256 {
		clear(blob)
		return nil, ErrUnrecoverable
	}
	return blob, nil
}

func (s *Store) read(ctx context.Context, key string, size int64, digest string) ([]byte, error) {
	data, err := s.Objects.Get(ctx, key, size)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != size || sum(data) != digest {
		return nil, ErrUnrecoverable
	}
	return data, nil
}

func aead(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("%w: expected AES-256 data key", ErrInvalid)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func randomID() []byte { b := make([]byte, 16); _, _ = rand.Read(b); return b }

func associated(r Record, kind string) []byte {
	b, _ := json.Marshal(struct {
		Version int
		ID      string
		Scope   Scope
		Kind    string
	}{1, r.ID, r.Scope, kind})
	return b
}

func keyContext(r Record) map[string]string {
	// Context is logged by KMS. Only opaque digests/IDs, never state or customer names.
	return map[string]string{"purpose": "semaphore-checkpoint-v1", "tenant": sum([]byte(r.Scope.TenantID)), "checkpoint": r.ID, "scope": sum(associated(r, "key"))}
}
