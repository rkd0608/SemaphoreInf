package checkpoint

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func TestS3ConditionalAndBoundedIO(t *testing.T) {
	ctx := context.Background()
	var stored []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256") {
			t.Error("unsigned object request")
		}
		if r.Method == http.MethodPut {
			if r.Header.Get("If-None-Match") != "*" {
				t.Error("mutable object write")
			}
			if stored != nil {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			stored, _ = io.ReadAll(r.Body)
			w.Header().Set("ETag", `"test"`)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "missing"):
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(404)
			_, _ = io.WriteString(w, "<Error><Code>NoSuchKey</Code></Error>")
		case strings.HasSuffix(r.URL.Path, "denied"):
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(403)
			_, _ = io.WriteString(w, "<Error><Code>AccessDenied</Code></Error>")
		case strings.HasSuffix(r.URL.Path, "stream"):
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			_, _ = io.WriteString(w, "oversize streaming object")
		default:
			w.Header().Set("Content-Length", fmt.Sprint(len(stored)))
			_, _ = w.Write(stored)
		}
	}))
	defer server.Close()
	client := s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(server.URL), UsePathStyle: true, Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{AccessKeyID: "local-test", SecretAccessKey: "local-test"}, nil
	})})
	store := S3{Client: client, Bucket: "snapshots"}
	if err := store.Put(ctx, "key", []byte("ciphertext")); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(ctx, "key", []byte("overwrite")); err == nil {
		t.Fatal("overwrote immutable object")
	}
	b, err := store.Get(ctx, "key", 10)
	if err != nil || !bytes.Equal(b, stored) {
		t.Fatal(string(b), err)
	}
	for _, key := range []string{"key", "stream", "missing"} {
		if _, err := store.Get(ctx, key, 2); !errors.Is(err, ErrUnrecoverable) {
			t.Fatalf("%s: %v", key, err)
		}
	}
	if _, err := store.Get(ctx, "denied", 100); err == nil || errors.Is(err, ErrUnrecoverable) {
		t.Fatal("access denial treated as corruption", err)
	}
	if err := (S3{}).Put(ctx, "x", nil); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := (S3{}).Get(ctx, "x", 2); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := store.Get(ctx, "x", 0); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := store.Get(cancelled, "key", 10); err == nil {
		t.Fatal("ignored cancellation")
	}
}

type kmsStub struct {
	invalid bool
	err     error
	calls   int
	key     []byte
}

func (k *kmsStub) GenerateDataKey(_ context.Context, in *kms.GenerateDataKeyInput, opts ...func(*kms.Options)) (*kms.GenerateDataKeyOutput, error) {
	k.calls++
	var config kms.Options
	for _, o := range opts {
		o(&config)
	}
	if config.RetryMaxAttempts != 1 || in.EncryptionContext["tenant"] != "opaque" || in.KeySpec != "AES_256" {
		return nil, errors.New("missing context/key spec/single attempt")
	}
	if k.err != nil {
		return nil, k.err
	}
	id := aws.ToString(in.KeyId)
	if k.invalid {
		id = "wrong"
	}
	k.key = bytes.Repeat([]byte{42}, 32)
	return &kms.GenerateDataKeyOutput{Plaintext: k.key, CiphertextBlob: []byte("wrapped"), KeyId: aws.String(id)}, nil
}

func (k *kmsStub) Decrypt(_ context.Context, in *kms.DecryptInput, opts ...func(*kms.Options)) (*kms.DecryptOutput, error) {
	k.calls++
	var config kms.Options
	for _, o := range opts {
		o(&config)
	}
	if config.RetryMaxAttempts != 1 || in.EncryptionContext["tenant"] != "opaque" {
		return nil, errors.New("missing context/single attempt")
	}
	if k.err != nil {
		return nil, k.err
	}
	id := aws.ToString(in.KeyId)
	if k.invalid {
		id = "wrong"
	}
	k.key = bytes.Repeat([]byte{42}, 32)
	return &kms.DecryptOutput{Plaintext: k.key, KeyId: aws.String(id)}, nil
}

func TestKMSBindingAndKeyAllowlist(t *testing.T) {
	ctx := context.Background()
	binding := map[string]string{"tenant": "opaque"}
	client := &kmsStub{}
	k := KMS{Client: client, KeyARN: "arn:test:key"}
	plain, wrapped, id, err := k.Generate(ctx, binding)
	if err != nil || len(plain) != 32 || id != k.KeyARN {
		t.Fatal(err)
	}
	got, err := k.Unwrap(ctx, id, wrapped, binding)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatal(err)
	}
	before := client.calls
	if _, err := k.Unwrap(ctx, "foreign-key", wrapped, binding); !errors.Is(err, ErrInvalid) || before != client.calls {
		t.Fatal("foreign KMS key accepted", err)
	}
	if _, _, _, err := (KMS{}).Generate(ctx, binding); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := (KMS{}).Unwrap(ctx, id, wrapped, binding); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	client.invalid = true
	if _, _, _, err := k.Generate(ctx, binding); !errors.Is(err, ErrInvalid) || !bytes.Equal(client.key, make([]byte, 32)) {
		t.Fatal("unexpected key not erased", err)
	}
	if _, err := k.Unwrap(ctx, id, wrapped, binding); !errors.Is(err, ErrInvalid) || !bytes.Equal(client.key, make([]byte, 32)) {
		t.Fatal("unexpected key not erased", err)
	}
	client.err = errors.New("KMS unavailable")
	if _, _, _, err := k.Generate(ctx, binding); !errors.Is(err, client.err) {
		t.Fatal(err)
	}
	if _, err := k.Unwrap(ctx, id, wrapped, binding); !errors.Is(err, client.err) {
		t.Fatal(err)
	}
}
