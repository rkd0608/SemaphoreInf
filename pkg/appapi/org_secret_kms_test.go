package appapi

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appsecret"
)

const kmsTestKeyARN = "arn:aws:kms:eu-north-1:111122223333:key/0b7e1f3c-0000-4000-8000-000000000002"

// contextKMS is an in-memory KMS: it wraps data keys with its own key and refuses a Decrypt
// whose encryption context or key differs from the GenerateDataKey call, as AWS KMS does.
type contextKMS struct {
	aead     cipher.AEAD
	contexts map[string]string // wrapped blob -> canonical context
}

func newContextKMS(t *testing.T) *contextKMS {
	t.Helper()
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	block, _ := aes.NewCipher(key)
	aead, _ := cipher.NewGCM(block)
	return &contextKMS{aead: aead, contexts: map[string]string{}}
}

func canonical(ec map[string]string) string {
	return ec["sema:organization"] + "|" + ec["sema:app"] + "|" + ec["sema:secret"] + "|" + ec["sema:version"]
}

func (k *contextKMS) GenerateDataKey(_ context.Context, in *kms.GenerateDataKeyInput, _ ...func(*kms.Options)) (*kms.GenerateDataKeyOutput, error) {
	plain := make([]byte, 32)
	_, _ = rand.Read(plain)
	nonce := make([]byte, k.aead.NonceSize())
	_, _ = rand.Read(nonce)
	wrapped := k.aead.Seal(nonce, nonce, plain, []byte(canonical(in.EncryptionContext)))
	k.contexts[string(wrapped)] = canonical(in.EncryptionContext)
	return &kms.GenerateDataKeyOutput{Plaintext: bytes.Clone(plain), CiphertextBlob: wrapped, KeyId: aws.String(kmsTestKeyARN)}, nil
}

func (k *contextKMS) Decrypt(_ context.Context, in *kms.DecryptInput, _ ...func(*kms.Options)) (*kms.DecryptOutput, error) {
	n := k.aead.NonceSize()
	if aws.ToString(in.KeyId) != kmsTestKeyARN || len(in.CiphertextBlob) < n {
		return nil, errors.New("InvalidCiphertextException")
	}
	plain, err := k.aead.Open(nil, in.CiphertextBlob[:n], in.CiphertextBlob[n:], []byte(canonical(in.EncryptionContext)))
	if err != nil {
		return nil, errors.New("InvalidCiphertextException")
	}
	return &kms.DecryptOutput{Plaintext: plain, KeyId: aws.String(kmsTestKeyARN)}, nil
}

// CORE-02e: with a KMS sealer, a version created through the API is stored as a KMS envelope
// bound to its identity, never as plaintext or under the static key alone; a version created
// before KMS was enabled still opens.
func TestPgOrganizationSecretVersionsAreSealedThroughKMS(t *testing.T) {
	store, dsn := pilotTestStoreWithDSN(t)
	if err := store.Migrate(t.Context(), "../../infra/migrations/0010_app_organizations.sql", "../../infra/migrations/0019_app_organization_archive.sql",
		"../../infra/migrations/0021_app_service_key_rotation_audit.sql", "../../infra/migrations/0022_app_service_key_permissions.sql",
		"../../infra/migrations/0020_app_invitation_lifecycle.sql", "../../infra/migrations/0011_app_deployment_revisions.sql",
		"../../infra/migrations/0074_org_app_delete.sql", "../../infra/migrations/0075_service_key_creator.sql", "../../infra/migrations/0076_org_registry_limit.sql", "../../infra/migrations/0077_app_incarnations.sql"); err != nil {
		t.Fatal(err)
	}
	s, err := New(store, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	static := bytes.Repeat([]byte{23}, 32)
	if err := s.UseOrgSecretSealer(appsecret.StaticSealer{Key: static}); err == nil {
		t.Fatal("a sealer was accepted before organizations were enabled")
	}
	if err := s.EnableLocalOrganizations(static); err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	object := func(method, path, token string, body any, want int) map[string]any {
		t.Helper()
		code, env, raw := call(t, h, method, path, token, body)
		if code != want {
			t.Fatalf("%s %s returned %d, expected %d: %s", method, path, code, want, raw)
		}
		return env.Data.(map[string]any)
	}
	owner := object(http.MethodPost, "/v1/operator/local-identities", admin,
		map[string]string{"subject": "kms-owner", "email": "kms-owner@example.test"}, http.StatusCreated)["token"].(string)
	org := object(http.MethodPost, "/v1/orgs", owner, map[string]string{"name": "KMS team"}, http.StatusCreated)["id"].(string)
	path := "/v1/orgs/" + org + "/secrets/api-token/versions"
	const before, after = "value-sealed-before-kms", "value-sealed-with-kms"
	old := object(http.MethodPost, path, owner, map[string]string{"app": "echo", "value": before}, http.StatusCreated)["id"].(string)

	fake := newContextKMS(t)
	sealer := appsecret.KMSSealer{Client: fake, KeyARN: kmsTestKeyARN, Legacy: static}
	if err := s.UseOrgSecretSealer(sealer); err != nil {
		t.Fatal(err)
	}
	created := object(http.MethodPost, path, owner, map[string]string{"app": "echo", "value": after}, http.StatusCreated)["id"].(string)

	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	sealedOf := func(version string) []byte {
		t.Helper()
		var sealed []byte
		if err := conn.QueryRow(t.Context(), `SELECT sealed FROM app_org_secret_versions WHERE version_id=$1`, version).Scan(&sealed); err != nil {
			t.Fatal(err)
		}
		return sealed
	}
	newSealed, oldSealed := sealedOf(created), sealedOf(old)
	if !bytes.HasPrefix(newSealed, []byte("SMK1")) || bytes.Contains(newSealed, []byte(after)) {
		t.Fatal("the new version is not a KMS envelope, or holds its plaintext")
	}
	if bytes.HasPrefix(oldSealed, []byte("SMK1")) {
		t.Fatal("the pre-KMS version was rewritten")
	}
	if len(fake.contexts) != 1 {
		t.Fatalf("%d data keys generated, want 1", len(fake.contexts))
	}
	for blob, ctx := range fake.contexts {
		if ctx != org+"|echo|api-token|"+created || !bytes.Contains(newSealed, []byte(blob)) {
			t.Fatalf("data key bound to %q, want this version's identity", ctx)
		}
	}
	id := func(version string) appsecret.VersionID {
		return appsecret.VersionID{Organization: org, App: "echo", Name: "api-token", Version: version}
	}
	if got, err := sealer.Open(t.Context(), id(created), newSealed); err != nil || string(got) != after {
		t.Fatalf("KMS version: %q, %v", got, err)
	}
	if got, err := sealer.Open(t.Context(), id(old), oldSealed); err != nil || string(got) != before {
		t.Fatalf("pre-KMS version: %q, %v", got, err)
	}
	if _, err := (appsecret.StaticSealer{Key: static}).Open(t.Context(), id(created), newSealed); err == nil {
		t.Fatal("the static key alone opened a KMS-sealed version")
	}
	if _, err := sealer.Open(t.Context(), id(old), newSealed); err == nil || !strings.Contains(err.Error(), "KMS") {
		t.Fatalf("a KMS envelope opened under another version's identity: %v", err)
	}
}
