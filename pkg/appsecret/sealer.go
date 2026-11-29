package appsecret

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	kmstypes "github.com/aws/aws-sdk-go-v2/service/kms/types"
)

// Plan 18 CORE-02e: organization secret versions are sealed through a VersionSealer. The
// static sealer is the original single operator key; the KMS sealer is envelope encryption,
// one AWS KMS data key per version, bound to the version's identity both in the KMS encryption
// context and in the AES-GCM associated data. Only the wrapped data key is ever stored.

// VersionID is the immutable identity a secret version is sealed to.
type VersionID struct {
	Organization, App, Name, Version string
}

func (id VersionID) valid() bool {
	return id.Organization != "" && id.App != "" && id.Name != "" && id.Version != ""
}

// VersionSealer seals and opens organization secret versions.
type VersionSealer interface {
	Seal(ctx context.Context, id VersionID, value []byte) ([]byte, error)
	Open(ctx context.Context, id VersionID, sealed []byte) ([]byte, error)
}

// StaticSealer uses one 32-byte operator key (the format before KMS).
type StaticSealer struct{ Key []byte }

func (s StaticSealer) Seal(_ context.Context, id VersionID, value []byte) ([]byte, error) {
	return SealVersion(s.Key, id.Organization, id.App, id.Name, id.Version, string(value))
}

func (s StaticSealer) Open(_ context.Context, id VersionID, sealed []byte) ([]byte, error) {
	return OpenVersion(s.Key, id.Organization, id.App, id.Name, id.Version, sealed)
}

// KMSAPI is the part of the KMS client the sealer uses.
type KMSAPI interface {
	GenerateDataKey(context.Context, *kms.GenerateDataKeyInput, ...func(*kms.Options)) (*kms.GenerateDataKeyOutput, error)
	Decrypt(context.Context, *kms.DecryptInput, ...func(*kms.Options)) (*kms.DecryptOutput, error)
}

// kmsMagic starts every KMS envelope. Static ciphertext starts with a random nonce, so a
// static value can match it by chance (2^-32); Open then still falls back to the legacy key.
var kmsMagic = []byte("SMK1")

const (
	dataKeyBytes = 32
	// maxWrappedKey bounds the stored KMS ciphertext blob of a 256-bit data key.
	maxWrappedKey = 1024
)

// ErrKMSSecretUnavailable: a KMS envelope could not be opened (wrong key, context or access).
var ErrKMSSecretUnavailable = errors.New("organization secret could not be opened through KMS")

// KMSSealer seals new versions with a data key from one symmetric KMS key. KeyARN must be the
// key's canonical ARN, not an alias, so a repointed alias cannot redirect decryption. Legacy,
// when set, opens versions sealed with the static key before KMS was enabled.
type KMSSealer struct {
	Client KMSAPI
	KeyARN string
	Legacy []byte
}

// EncryptionContext is the KMS context a version's data key is bound to. Key policy and IAM can
// condition on it (kms:EncryptionContext:sema:organization), and CloudTrail records it.
func EncryptionContext(id VersionID) map[string]string {
	return map[string]string{
		"sema:organization": id.Organization,
		"sema:app":          id.App,
		"sema:secret":       id.Name,
		"sema:version":      id.Version,
	}
}

func (k KMSSealer) ready() error {
	if k.Client == nil || k.KeyARN == "" {
		return errors.New("appsecret: KMS sealer needs a client and a key ARN")
	}
	return nil
}

func (k KMSSealer) Seal(ctx context.Context, id VersionID, value []byte) ([]byte, error) {
	if err := k.ready(); err != nil {
		return nil, err
	}
	if !id.valid() {
		return nil, errors.New("appsecret: incomplete secret version identity")
	}
	out, err := k.Client.GenerateDataKey(ctx, &kms.GenerateDataKeyInput{
		KeyId: aws.String(k.KeyARN), KeySpec: kmstypes.DataKeySpecAes256, EncryptionContext: EncryptionContext(id),
	}, func(o *kms.Options) { o.RetryMaxAttempts = 1 })
	if err != nil {
		return nil, fmt.Errorf("appsecret: KMS data key: %w", err)
	}
	if out == nil || len(out.Plaintext) != dataKeyBytes || len(out.CiphertextBlob) == 0 ||
		len(out.CiphertextBlob) > maxWrappedKey || aws.ToString(out.KeyId) != k.KeyARN {
		if out != nil {
			clear(out.Plaintext)
		}
		return nil, errors.New("appsecret: KMS returned an unexpected data key")
	}
	defer clear(out.Plaintext)
	header := make([]byte, 0, len(kmsMagic)+2+len(out.CiphertextBlob))
	header = append(header, kmsMagic...)
	header = binary.BigEndian.AppendUint16(header, uint16(len(out.CiphertextBlob)))
	header = append(header, out.CiphertextBlob...)
	sealed, err := SealVersion(out.Plaintext, id.Organization, id.App, id.Name, id.Version, string(value))
	if err != nil {
		return nil, err
	}
	return append(header, sealed...), nil
}

func (k KMSSealer) Open(ctx context.Context, id VersionID, sealed []byte) ([]byte, error) {
	if err := k.ready(); err != nil {
		return nil, err
	}
	wrapped, body, isKMS := splitEnvelope(sealed)
	if !isKMS {
		return k.openLegacy(id, sealed, errors.New("appsecret: version predates KMS and no legacy key is configured"))
	}
	out, err := k.Client.Decrypt(ctx, &kms.DecryptInput{
		KeyId: aws.String(k.KeyARN), CiphertextBlob: wrapped, EncryptionContext: EncryptionContext(id),
	}, func(o *kms.Options) { o.RetryMaxAttempts = 1 })
	if err != nil {
		return k.openLegacy(id, sealed, fmt.Errorf("%w: %w", ErrKMSSecretUnavailable, err))
	}
	if out == nil || len(out.Plaintext) != dataKeyBytes || aws.ToString(out.KeyId) != k.KeyARN {
		if out != nil {
			clear(out.Plaintext)
		}
		return k.openLegacy(id, sealed, ErrKMSSecretUnavailable)
	}
	defer clear(out.Plaintext)
	value, err := OpenVersion(out.Plaintext, id.Organization, id.App, id.Name, id.Version, body)
	if err != nil {
		return k.openLegacy(id, sealed, err)
	}
	return value, nil
}

// openLegacy opens a value sealed with the static key, or returns cause.
func (k KMSSealer) openLegacy(id VersionID, sealed []byte, cause error) ([]byte, error) {
	if len(k.Legacy) != 32 {
		return nil, cause
	}
	value, err := OpenVersion(k.Legacy, id.Organization, id.App, id.Name, id.Version, sealed)
	if err != nil {
		return nil, cause
	}
	return value, nil
}

// splitEnvelope returns the wrapped data key and the AES-GCM body of a KMS envelope.
func splitEnvelope(sealed []byte) (wrapped, body []byte, ok bool) {
	if !bytes.HasPrefix(sealed, kmsMagic) || len(sealed) < len(kmsMagic)+2 {
		return nil, nil, false
	}
	n := int(binary.BigEndian.Uint16(sealed[len(kmsMagic):]))
	start := len(kmsMagic) + 2
	if n == 0 || n > maxWrappedKey || len(sealed) < start+n+1 {
		return nil, nil, false
	}
	return sealed[start : start+n], sealed[start+n:], true
}

// KeyRegion returns the region of a canonical symmetric KMS key ARN
// (arn:aws:kms:REGION:ACCOUNT:key/ID). Aliases and other resources are refused, so the key
// that wraps data keys cannot be changed by repointing an alias.
func KeyRegion(arn string) (string, error) {
	parts := strings.Split(arn, ":")
	if len(parts) != 6 || parts[0] != "arn" || !strings.HasPrefix(parts[1], "aws") || parts[2] != "kms" ||
		parts[3] == "" || len(parts[4]) != 12 || !strings.HasPrefix(parts[5], "key/") || len(parts[5]) <= len("key/") {
		return "", errors.New("appsecret: expected a canonical KMS key ARN (arn:aws:kms:REGION:ACCOUNT:key/ID), not an alias")
	}
	return parts[3], nil
}
