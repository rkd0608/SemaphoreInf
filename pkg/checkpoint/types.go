// Package checkpoint stores opaque engine snapshots encrypted, with publication fenced by
// the directory. It never grants ownership, interprets engine state or starts execution.
package checkpoint

import (
	"context"
	"errors"
	"math"
	"strings"
	"unicode/utf8"
)

var (
	ErrInvalid       = errors.New("invalid checkpoint metadata")
	ErrFenced        = errors.New("checkpoint owner fenced")
	ErrStale         = errors.New("checkpoint cursor not monotone")
	ErrIncompatible  = errors.New("checkpoint revision or schema incompatible")
	ErrUnrecoverable = errors.New("no verified checkpoint")
)

// Owner is supplied by a trusted service identity, never directly by a tenant request.
type Owner struct {
	TenantID, SessionID, AgentID, RunnerID string
	LeaseEpoch                             uint64
}

type Pins struct {
	ModelRevision, EngineRevision, ProfileRevision string
	SchemaVersion                                  uint64
}

type Scope struct {
	TenantID, SessionID               string
	Pins                              Pins
	LeaseEpoch, StateEpoch, SourceSeq uint64
}

// Record is authority metadata only. State, playback history and the plaintext digest
// belong inside encrypted objects. WrappedKey contains no plaintext data key.
type Record struct {
	ID                         string
	Scope                      Scope
	BlobKey, ManifestKey       string
	BlobSHA256, ManifestSHA256 string
	BlobSize, ManifestSize     int64
	KeyID                      string
	WrappedKey                 []byte
}

func (o Owner) Validate() error {
	if !fields(o.TenantID, o.SessionID, o.AgentID, o.RunnerID) || o.LeaseEpoch == 0 || o.LeaseEpoch > math.MaxInt64 {
		return ErrInvalid
	}
	return nil
}

func (s Scope) Validate() error {
	if !fields(s.TenantID, s.SessionID, s.Pins.ModelRevision, s.Pins.EngineRevision, s.Pins.ProfileRevision) ||
		s.Pins.SchemaVersion == 0 || s.LeaseEpoch == 0 || s.StateEpoch == 0 ||
		s.LeaseEpoch > math.MaxInt64 || s.StateEpoch > math.MaxInt64 || s.SourceSeq > math.MaxInt64 {
		return ErrInvalid
	}
	return nil
}

func (r Record) Validate() error {
	if r.Scope.Validate() != nil || len(r.ID) != 32 || strings.Trim(r.ID, "0123456789abcdef") != "" ||
		r.BlobKey != "checkpoints/"+r.ID+"/state" || r.ManifestKey != "checkpoints/"+r.ID+"/manifest" ||
		!digest(r.BlobSHA256) || !digest(r.ManifestSHA256) || r.BlobSize < 29 || r.ManifestSize < 29 ||
		!fields(r.KeyID) || len(r.WrappedKey) == 0 || len(r.WrappedKey) > 8192 {
		return ErrInvalid
	}
	return nil
}

func digest(s string) bool { return len(s) == 64 && strings.Trim(s, "0123456789abcdef") == "" }

func fields(values ...string) bool {
	for _, v := range values {
		if !utf8.ValidString(v) || strings.TrimSpace(v) == "" || len(v) > 1024 || strings.ContainsRune(v, 0) {
			return false
		}
	}
	return true
}

// Index commits only after both encrypted objects exist. Publish must serialize with
// ownership changes, check the live exact owner and reject regressing state/source cursors.
type Index interface {
	CheckCheckpointOwner(context.Context, Owner) error
	PublishCheckpoint(context.Context, Owner, Record) error
	LatestCheckpoints(context.Context, Owner, int) ([]Record, error)
}

// Objects must use immutable creation; Get must reject objects larger than limit.
type Objects interface {
	Put(context.Context, string, []byte) error
	Get(context.Context, string, int64) ([]byte, error)
}

// Keys generates one AES-256 data key per checkpoint. The wrapping service must bind
// the supplied context cryptographically and enforce tenant-scoped access policy.
type Keys interface {
	Generate(context.Context, map[string]string) (plain, wrapped []byte, keyID string, err error)
	Unwrap(context.Context, string, []byte, map[string]string) ([]byte, error)
}
