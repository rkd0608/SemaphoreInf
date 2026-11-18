package checkpoint

import (
	"bytes"
	"context"
	"errors"
	"io"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	kmstypes "github.com/aws/aws-sdk-go-v2/service/kms/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
)

// S3 uses one immutable conditional Put per object. Configure the client with TLS,
// workload credentials and a bounded HTTP transport; no credentials are loaded here.
type S3 struct {
	Client *s3.Client
	Bucket string
}

func (s S3) Put(ctx context.Context, key string, data []byte) error {
	if s.Client == nil || s.Bucket == "" {
		return ErrInvalid
	}
	_, err := s.Client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(s.Bucket), Key: aws.String(key), Body: bytes.NewReader(data),
		ContentLength: aws.Int64(int64(len(data))), ContentType: aws.String("application/octet-stream"),
		IfNoneMatch: aws.String("*"),
	}, func(o *s3.Options) { o.RetryMaxAttempts = 1 })
	return err
}

func (s S3) Get(ctx context.Context, key string, limit int64) ([]byte, error) {
	if s.Client == nil || s.Bucket == "" || limit < 1 || limit > (1<<30)+28 {
		return nil, ErrInvalid
	}
	out, err := s.Client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.Bucket), Key: aws.String(key)}, func(o *s3.Options) { o.RetryMaxAttempts = 1 })
	if err != nil {
		var api smithy.APIError
		if errors.As(err, &api) && (api.ErrorCode() == "NoSuchKey" || api.ErrorCode() == "NotFound") {
			return nil, ErrUnrecoverable
		}
		return nil, err
	}
	defer func() { _ = out.Body.Close() }()
	if out.ContentLength != nil && *out.ContentLength > limit {
		return nil, ErrUnrecoverable
	}
	data, err := io.ReadAll(io.LimitReader(out.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, ErrUnrecoverable
	}
	return data, nil
}

type KMSAPI interface {
	GenerateDataKey(context.Context, *kms.GenerateDataKeyInput, ...func(*kms.Options)) (*kms.GenerateDataKeyOutput, error)
	Decrypt(context.Context, *kms.DecryptInput, ...func(*kms.Options)) (*kms.DecryptOutput, error)
}

// KMS requires a canonical symmetric key ARN (not a mutable alias). Each instance
// has one trusted key allowlist entry. Policy/grants must constrain the tenant context.
// Cloud IAM/KMS provisioning and key retirement remain deployment responsibilities.
type KMS struct {
	Client KMSAPI
	KeyARN string
}

func (k KMS) Generate(ctx context.Context, binding map[string]string) ([]byte, []byte, string, error) {
	if k.Client == nil || k.KeyARN == "" {
		return nil, nil, "", ErrInvalid
	}
	out, err := k.Client.GenerateDataKey(ctx, &kms.GenerateDataKeyInput{KeyId: aws.String(k.KeyARN), KeySpec: kmstypes.DataKeySpecAes256, EncryptionContext: binding}, func(o *kms.Options) { o.RetryMaxAttempts = 1 })
	if err != nil {
		return nil, nil, "", err
	}
	if out == nil || len(out.Plaintext) != 32 || len(out.CiphertextBlob) == 0 || aws.ToString(out.KeyId) != k.KeyARN {
		if out != nil {
			clear(out.Plaintext)
		}
		return nil, nil, "", ErrInvalid
	}
	return out.Plaintext, out.CiphertextBlob, k.KeyARN, nil
}

func (k KMS) Unwrap(ctx context.Context, keyID string, wrapped []byte, binding map[string]string) ([]byte, error) {
	if k.Client == nil || k.KeyARN == "" || keyID != k.KeyARN || len(wrapped) == 0 {
		return nil, ErrInvalid
	}
	out, err := k.Client.Decrypt(ctx, &kms.DecryptInput{KeyId: aws.String(k.KeyARN), CiphertextBlob: wrapped, EncryptionContext: binding}, func(o *kms.Options) { o.RetryMaxAttempts = 1 })
	if err != nil {
		return nil, err
	}
	if out == nil || len(out.Plaintext) != 32 || aws.ToString(out.KeyId) != k.KeyARN {
		if out != nil {
			clear(out.Plaintext)
		}
		return nil, ErrInvalid
	}
	return out.Plaintext, nil
}
