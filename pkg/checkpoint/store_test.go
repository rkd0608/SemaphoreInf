package checkpoint

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"
)

type memoryObjects struct {
	data     map[string][]byte
	puts     int
	failAt   int
	afterPut func()
	getErr   error
}

func (m *memoryObjects) Put(_ context.Context, key string, b []byte) error {
	m.puts++
	if m.puts == m.failAt {
		return errors.New("interrupted upload")
	}
	if _, exists := m.data[key]; exists {
		return errors.New("immutable key exists")
	}
	m.data[key] = bytes.Clone(b)
	if m.afterPut != nil {
		m.afterPut()
	}
	return nil
}

func (m *memoryObjects) Get(_ context.Context, key string, limit int64) ([]byte, error) {
	if m.getErr != nil {
		return nil, m.getErr
	}
	b, ok := m.data[key]
	if !ok || int64(len(b)) > limit {
		return nil, ErrUnrecoverable
	}
	return bytes.Clone(b), nil
}

// Test-only wrapping vault: no usable master keys or local plaintext-key provider ship.
type testKeys struct {
	master      []byte
	err         error
	afterUnwrap func()
}

func (k *testKeys) Generate(_ context.Context, binding map[string]string) ([]byte, []byte, string, error) {
	if k.err != nil {
		return nil, nil, "", k.err
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	a, _ := aead(k.master)
	context, _ := json.Marshal(binding)
	return key, a.Seal(nil, nil, key, context), "test-key", nil
}

func (k *testKeys) Unwrap(_ context.Context, id string, wrapped []byte, binding map[string]string) ([]byte, error) {
	if k.err != nil {
		return nil, k.err
	}
	if id != "test-key" {
		return nil, ErrInvalid
	}
	a, _ := aead(k.master)
	context, _ := json.Marshal(binding)
	b, err := a.Open(nil, nil, wrapped, context)
	if k.afterUnwrap != nil {
		k.afterUnwrap()
	}
	return b, err
}

type testIndex struct {
	owner   Owner
	records []Record
	err     error
}

func (i *testIndex) CheckCheckpointOwner(_ context.Context, o Owner) error {
	if i.err != nil {
		return i.err
	}
	if o != i.owner {
		return ErrFenced
	}
	return nil
}

func (i *testIndex) PublishCheckpoint(ctx context.Context, o Owner, r Record) error {
	if err := i.CheckCheckpointOwner(ctx, o); err != nil {
		return err
	}
	if len(i.records) > 0 {
		last := i.records[len(i.records)-1].Scope
		if r.Scope.StateEpoch <= last.StateEpoch || r.Scope.SourceSeq < last.SourceSeq {
			return ErrStale
		}
	}
	i.records = append(i.records, r)
	return nil
}

func (i *testIndex) LatestCheckpoints(ctx context.Context, o Owner, n int) ([]Record, error) {
	if err := i.CheckCheckpointOwner(ctx, o); err != nil {
		return nil, err
	}
	var out []Record
	for j := len(i.records) - 1; j >= 0 && len(out) < n; j-- {
		out = append(out, i.records[j])
	}
	return out, nil
}

func fixture() (*Store, Owner, Scope) {
	o := Owner{TenantID: "tenant", SessionID: "session", AgentID: "agent", RunnerID: "runner", LeaseEpoch: 1}
	scope := Scope{TenantID: o.TenantID, SessionID: o.SessionID, Pins: Pins{"model@1", "engine@1", "profile@1", 1}, LeaseEpoch: 1, StateEpoch: 1, SourceSeq: 7}
	master := make([]byte, 32)
	_, _ = rand.Read(master)
	return &Store{Objects: &memoryObjects{data: map[string][]byte{}}, Keys: &testKeys{master: master}, Index: &testIndex{owner: o}, MaxBytes: 1024, Timeout: time.Second}, o, scope
}

func saved(t *testing.T, s *Store, o Owner, scope Scope, body []byte) Record {
	t.Helper()
	r, err := s.Save(context.Background(), o, scope, body)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestEncryptedRestoreAndManifestLast(t *testing.T) {
	s, o, scope := fixture()
	body := []byte("private fake engine + playback state")
	r := saved(t, s, o, scope, body)
	objects := s.Objects.(*memoryObjects)
	for _, b := range objects.data {
		if bytes.Contains(b, body) || bytes.Contains(b, []byte("PlainSHA256")) {
			t.Fatal("plaintext stored")
		}
	}
	if bytes.Contains(r.WrappedKey, body) {
		t.Fatal("state in index")
	}
	// A fresh service with only shared dependencies and a new owner can restore it.
	i := s.Index.(*testIndex)
	o.LeaseEpoch = 2
	o.RunnerID = "replacement"
	i.owner = o
	replacement := &Store{Objects: s.Objects, Keys: s.Keys, Index: i, MaxBytes: 1024, Timeout: time.Second}
	got, record, err := replacement.Restore(context.Background(), o, scope.Pins)
	if err != nil || !bytes.Equal(got, body) || record.ID != r.ID {
		t.Fatalf("restore: %s %+v %v", got, record, err)
	}
	for _, fail := range []int{1, 2} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			s, o, scope := fixture()
			first := saved(t, s, o, scope, []byte("previous"))
			objects := s.Objects.(*memoryObjects)
			objects.failAt = objects.puts + fail
			scope.StateEpoch++
			if _, err := s.Save(context.Background(), o, scope, []byte("partial")); err == nil {
				t.Fatal("upload succeeded")
			}
			got, r, err := s.Restore(context.Background(), o, scope.Pins)
			if err != nil || string(got) != "previous" || r.ID != first.ID || len(s.Index.(*testIndex).records) != 1 {
				t.Fatal("partial checkpoint visible", err)
			}
		})
	}
}

func TestCorruptionFallbackAndIsolation(t *testing.T) {
	for _, fault := range []string{"missing-state", "missing-manifest", "ciphertext", "ciphertext-with-new-hash", "manifest", "scope", "key", "pins", "all"} {
		t.Run(fault, func(t *testing.T) {
			s, o, scope := fixture()
			first := saved(t, s, o, scope, []byte("previous"))
			scope.StateEpoch++
			r := saved(t, s, o, scope, []byte("newest"))
			m := s.Objects.(*memoryObjects)
			i := s.Index.(*testIndex)
			want := error(nil)
			wantID := first.ID
			switch fault {
			case "missing-state":
				delete(m.data, r.BlobKey)
			case "missing-manifest":
				delete(m.data, r.ManifestKey)
			case "ciphertext":
				m.data[r.BlobKey][0] ^= 1
			case "ciphertext-with-new-hash":
				m.data[r.BlobKey][0] ^= 1
				i.records[1].BlobSHA256 = sum(m.data[r.BlobKey])
			case "manifest":
				m.data[r.ManifestKey][0] ^= 1
				i.records[1].ManifestSHA256 = sum(m.data[r.ManifestKey])
			case "scope":
				i.records[1].Scope.TenantID = "other"
				want = ErrInvalid
			case "key":
				i.records[1].WrappedKey = bytes.Clone(first.WrappedKey)
				want = errors.New("any key failure")
			case "pins":
				scope.Pins.SchemaVersion++
				want = ErrIncompatible
			case "all":
				clear(m.data)
				want = ErrUnrecoverable
			}
			got, record, err := s.Restore(context.Background(), o, scope.Pins)
			if want != nil {
				if err == nil {
					t.Fatal("fault accepted")
				}
				return
			}
			if err != nil || string(got) != "previous" || record.ID != wantID {
				t.Fatalf("fallback %s %+v %v", got, record, err)
			}
		})
	}
}

func TestAuthorityChangesAndDependencyFailures(t *testing.T) {
	s, o, scope := fixture()
	m := s.Objects.(*memoryObjects)
	i := s.Index.(*testIndex)
	m.afterPut = func() { i.owner.LeaseEpoch++ }
	if _, err := s.Save(context.Background(), o, scope, []byte("old owner")); !errors.Is(err, ErrFenced) || len(i.records) != 0 {
		t.Fatal("stale publish", err)
	}
	s, o, scope = fixture()
	saved(t, s, o, scope, []byte("state"))
	i = s.Index.(*testIndex)
	s.Keys.(*testKeys).afterUnwrap = func() { i.owner.LeaseEpoch++ }
	if b, _, err := s.Restore(context.Background(), o, scope.Pins); !errors.Is(err, ErrFenced) || b != nil {
		t.Fatal("returned state after owner changed", err)
	}
	for _, where := range []string{"authority", "keys", "objects"} {
		s, o, scope = fixture()
		saved(t, s, o, scope, []byte("state"))
		injected := errors.New("dependency unavailable")
		switch where {
		case "authority":
			s.Index.(*testIndex).err = injected
		case "keys":
			s.Keys.(*testKeys).err = injected
		case "objects":
			s.Objects.(*memoryObjects).getErr = injected
		}
		if _, _, err := s.Restore(context.Background(), o, scope.Pins); !errors.Is(err, injected) {
			t.Fatalf("%s: %v", where, err)
		}
		if where != "objects" {
			if _, err := s.Save(context.Background(), o, scope, []byte("state")); !errors.Is(err, injected) {
				t.Fatal(err)
			}
		}
	}
}

func TestValidationAndMonotonePublication(t *testing.T) {
	s, o, scope := fixture()
	if _, _, err := s.Restore(context.Background(), o, scope.Pins); !errors.Is(err, ErrUnrecoverable) {
		t.Fatal(err)
	}
	saved(t, s, o, scope, []byte("x"))
	if _, err := s.Save(context.Background(), o, scope, []byte("duplicate")); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	for _, mutate := range []func(*Store, *Owner, *Scope){
		func(s *Store, _ *Owner, _ *Scope) { s.MaxBytes = 0 }, func(s *Store, _ *Owner, _ *Scope) { s.Timeout = 0 },
		func(_ *Store, o *Owner, _ *Scope) { o.TenantID = "other" }, func(_ *Store, o *Owner, _ *Scope) { o.LeaseEpoch = 0 },
		func(_ *Store, _ *Owner, c *Scope) { c.StateEpoch = 0 }, func(_ *Store, _ *Owner, c *Scope) { c.Pins.SchemaVersion = 0 },
		func(_ *Store, _ *Owner, c *Scope) { c.Pins.EngineRevision = string([]byte{0xff}) },
	} {
		s, o, scope = fixture()
		mutate(s, &o, &scope)
		if _, err := s.Save(context.Background(), o, scope, []byte("x")); !errors.Is(err, ErrInvalid) {
			t.Fatal(err)
		}
	}
	if _, err := aead(make([]byte, 16)); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	s, o, scope = fixture()
	for _, b := range [][]byte{nil, make([]byte, 1025)} {
		if _, err := s.Save(context.Background(), o, scope, b); !errors.Is(err, ErrInvalid) {
			t.Fatal(err)
		}
	}
	r := saved(t, s, o, scope, []byte("x"))
	r.BlobKey = "../foreign"
	if r.Validate() == nil {
		t.Fatal("escaped object ref")
	}
	if reflect.DeepEqual(keyContext(r), keyContext(Record{ID: r.ID, Scope: Scope{TenantID: "other"}})) {
		t.Fatal("unbound KMS context")
	}
}
