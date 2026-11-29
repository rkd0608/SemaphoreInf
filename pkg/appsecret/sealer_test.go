package appsecret

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"sort"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kms"
)

const testKeyARN = "arn:aws:kms:eu-north-1:111122223333:key/0b7e1f3c-0000-4000-8000-000000000001"

// fakeKMS wraps data keys with its own master key and, like KMS, refuses a Decrypt whose
// encryption context differs from the one used at GenerateDataKey.
type fakeKMS struct {
	master    []byte
	keyID     string
	generated int
	decrypts  int
	failNext  error
}

func newFakeKMS(t *testing.T) *fakeKMS {
	t.Helper()
	master := make([]byte, 32)
	if _, err := rand.Read(master); err != nil {
		t.Fatal(err)
	}
	return &fakeKMS{master: master, keyID: testKeyARN}
}

func contextAAD(ec map[string]string) []byte {
	keys := make([]string, 0, len(ec))
	for k := range ec {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	pairs := make([][2]string, 0, len(keys))
	for _, k := range keys {
		pairs = append(pairs, [2]string{k, ec[k]})
	}
	raw, _ := json.Marshal(pairs)
	return raw
}

func (f *fakeKMS) GenerateDataKey(_ context.Context, in *kms.GenerateDataKeyInput, _ ...func(*kms.Options)) (*kms.GenerateDataKeyOutput, error) {
	if f.failNext != nil {
		err := f.failNext
		f.failNext = nil
		return nil, err
	}
	f.generated++
	plain := make([]byte, 32)
	if _, err := rand.Read(plain); err != nil {
		return nil, err
	}
	aead, _ := gcm(f.master)
	nonce := make([]byte, aead.NonceSize())
	_, _ = rand.Read(nonce)
	wrapped := aead.Seal(nonce, nonce, plain, contextAAD(in.EncryptionContext))
	return &kms.GenerateDataKeyOutput{Plaintext: bytes.Clone(plain), CiphertextBlob: wrapped, KeyId: aws.String(f.keyID)}, nil
}

func (f *fakeKMS) Decrypt(_ context.Context, in *kms.DecryptInput, _ ...func(*kms.Options)) (*kms.DecryptOutput, error) {
	f.decrypts++
	if aws.ToString(in.KeyId) != f.keyID {
		return nil, errors.New("IncorrectKeyException")
	}
	aead, _ := gcm(f.master)
	blob := in.CiphertextBlob
	if len(blob) < aead.NonceSize() {
		return nil, errors.New("InvalidCiphertextException")
	}
	plain, err := aead.Open(nil, blob[:aead.NonceSize()], blob[aead.NonceSize():], contextAAD(in.EncryptionContext))
	if err != nil {
		return nil, errors.New("InvalidCiphertextException")
	}
	return &kms.DecryptOutput{Plaintext: plain, KeyId: aws.String(f.keyID)}, nil
}

var testID = VersionID{Organization: "org_a", App: "echo", Name: "API_TOKEN", Version: "sv_1"}

func TestKMSSealerRoundTripAndEnvelope(t *testing.T) {
	f := newFakeKMS(t)
	s := KMSSealer{Client: f, KeyARN: testKeyARN}
	sealed, err := s.Seal(context.Background(), testID, []byte("hunter2"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(sealed, kmsMagic) || bytes.Contains(sealed, []byte("hunter2")) {
		t.Fatal("envelope is not a KMS envelope or holds the plaintext")
	}
	got, err := s.Open(context.Background(), testID, sealed)
	if err != nil || string(got) != "hunter2" {
		t.Fatalf("open: %q, %v", got, err)
	}
	if f.generated != 1 || f.decrypts != 1 {
		t.Fatalf("KMS calls: generate %d decrypt %d", f.generated, f.decrypts)
	}
	// Each version has its own data key.
	again, _ := s.Seal(context.Background(), testID, []byte("hunter2"))
	w1, _, _ := splitEnvelope(sealed)
	w2, _, _ := splitEnvelope(again)
	if bytes.Equal(w1, w2) {
		t.Fatal("two seals shared a wrapped data key")
	}
}

func TestKMSSealerRefusesAnotherIdentity(t *testing.T) {
	f := newFakeKMS(t)
	s := KMSSealer{Client: f, KeyARN: testKeyARN}
	sealed, err := s.Seal(context.Background(), testID, []byte("v"))
	if err != nil {
		t.Fatal(err)
	}
	for _, other := range []VersionID{
		{Organization: "org_b", App: "echo", Name: "API_TOKEN", Version: "sv_1"},
		{Organization: "org_a", App: "other", Name: "API_TOKEN", Version: "sv_1"},
		{Organization: "org_a", App: "echo", Name: "OTHER", Version: "sv_1"},
		{Organization: "org_a", App: "echo", Name: "API_TOKEN", Version: "sv_2"},
	} {
		if _, err := s.Open(context.Background(), other, sealed); !errors.Is(err, ErrKMSSecretUnavailable) {
			t.Fatalf("%+v opened another version's secret: %v", other, err)
		}
	}
}

func TestKMSSealerRefusesTamperingAndAnotherKey(t *testing.T) {
	f := newFakeKMS(t)
	s := KMSSealer{Client: f, KeyARN: testKeyARN}
	sealed, _ := s.Seal(context.Background(), testID, []byte("v"))
	tampered := bytes.Clone(sealed)
	tampered[len(tampered)-1] ^= 1
	if _, err := s.Open(context.Background(), testID, tampered); err == nil {
		t.Fatal("tampered ciphertext opened")
	}
	other := KMSSealer{Client: f, KeyARN: testKeyARN + "x"}
	if _, err := other.Open(context.Background(), testID, sealed); err == nil {
		t.Fatal("opened under a different key ARN")
	}
	f.keyID = "arn:aws:kms:eu-north-1:111122223333:key/other"
	if _, err := s.Seal(context.Background(), testID, []byte("v")); err == nil {
		t.Fatal("accepted a data key from another KMS key")
	}
}

func TestKMSSealerOpensLegacyStaticVersions(t *testing.T) {
	legacy := make([]byte, 32)
	_, _ = rand.Read(legacy)
	old, err := StaticSealer{Key: legacy}.Seal(context.Background(), testID, []byte("old"))
	if err != nil {
		t.Fatal(err)
	}
	f := newFakeKMS(t)
	without := KMSSealer{Client: f, KeyARN: testKeyARN}
	if _, err := without.Open(context.Background(), testID, old); err == nil {
		t.Fatal("a static version opened without the legacy key")
	}
	with := KMSSealer{Client: f, KeyARN: testKeyARN, Legacy: legacy}
	got, err := with.Open(context.Background(), testID, old)
	if err != nil || string(got) != "old" {
		t.Fatalf("legacy open: %q, %v", got, err)
	}
	if f.decrypts != 0 {
		t.Fatal("a static version was sent to KMS")
	}
	// A static value that happens to start with the magic still opens through the fallback.
	forged := append(bytes.Clone(kmsMagic), old...)
	if _, err := with.Open(context.Background(), testID, forged); err == nil {
		t.Fatal("a magic-prefixed non-envelope opened") // it is not a valid static value either
	}
}

func TestKMSSealerPropagatesKMSErrorsWithoutSealing(t *testing.T) {
	f := newFakeKMS(t)
	f.failNext = errors.New("AccessDeniedException")
	s := KMSSealer{Client: f, KeyARN: testKeyARN}
	if _, err := s.Seal(context.Background(), testID, []byte("v")); err == nil {
		t.Fatal("sealed without a data key")
	}
	if _, err := (KMSSealer{}).Seal(context.Background(), testID, []byte("v")); err == nil {
		t.Fatal("an unconfigured sealer sealed")
	}
	if _, err := s.Seal(context.Background(), VersionID{Organization: "org_a"}, []byte("v")); err == nil {
		t.Fatal("sealed to an incomplete identity")
	}
}

func TestStaticSealerMatchesTheOriginalFormat(t *testing.T) {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	sealed, err := SealVersion(key, testID.Organization, testID.App, testID.Name, testID.Version, "x")
	if err != nil {
		t.Fatal(err)
	}
	got, err := StaticSealer{Key: key}.Open(context.Background(), testID, sealed)
	if err != nil || string(got) != "x" {
		t.Fatalf("static open of the original format: %q, %v", got, err)
	}
}

func TestKeyRegionAcceptsOnlyCanonicalKeyARNs(t *testing.T) {
	if region, err := KeyRegion(testKeyARN); err != nil || region != "eu-north-1" {
		t.Fatalf("canonical ARN: %q, %v", region, err)
	}
	for _, bad := range []string{
		"", "alias/sema", "arn:aws:kms:eu-north-1:111122223333:alias/sema",
		"arn:aws:s3:::bucket", "arn:aws:kms:eu-north-1:1111:key/x", "arn:aws:kms:eu-north-1:111122223333:key/",
	} {
		if _, err := KeyRegion(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}
