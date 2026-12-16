package appartifact

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

const (
	ObjectChunkBytes = 16 << 20
	objectUploadTTL  = 5 * time.Minute
)

type UploadGrant struct {
	URL     string      `json:"url"`
	Headers http.Header `json:"headers"`
}

func (s *ObjectStore) StartUpload(ctx context.Context, org, app string, manifest appspec.ArtifactManifest) (UploadStatus, error) {
	id, err := s.writeUploadManifest(ctx, org, app, manifest)
	if err != nil {
		return UploadStatus{}, err
	}
	return s.UploadStatus(ctx, org, app, id)
}

func (s *ObjectStore) writeUploadManifest(ctx context.Context, org, app string, manifest appspec.ArtifactManifest) (string, error) {
	id, err := manifest.Digest()
	if err != nil {
		return "", err
	}
	prefix, err := objectPrefix(org, app, id)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(manifest.Canonical())
	if err != nil {
		return "", err
	}
	_, err = s.putOnce(ctx, prefix+"manifest.json", raw, 256<<10)
	if err != nil {
		return "", err
	}
	return id, nil
}

func (s *ObjectStore) uploadManifest(ctx context.Context, prefix, id string) (appspec.ArtifactManifest, error) {
	var manifest appspec.ArtifactManifest
	obj, err := s.getObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: aws.String(prefix + "manifest.json")})
	if err != nil {
		return manifest, objectError(err)
	}
	defer func() { _ = obj.Body.Close() }()
	const limit = 256 << 10
	raw, err := io.ReadAll(io.LimitReader(obj.Body, limit+1))
	if err != nil {
		return manifest, err
	}
	if len(raw) > limit || json.Unmarshal(raw, &manifest) != nil {
		return manifest, errors.New("invalid object upload manifest")
	}
	if digest, err := manifest.Digest(); err != nil || digest != id {
		return manifest, errors.New("object upload manifest does not match its ID")
	}
	return manifest.Canonical(), nil
}

func (s *ObjectStore) UploadStatus(ctx context.Context, org, app, id string) (UploadStatus, error) {
	prefix, err := objectPrefix(org, app, id)
	if err != nil {
		return UploadStatus{}, err
	}
	manifest, err := s.uploadManifest(ctx, prefix, id)
	if err != nil {
		return UploadStatus{}, err
	}
	status := objectUploadStatus(id, manifest, false)
	if _, err := s.readReceipt(ctx, prefix, manifest); err == nil {
		return objectUploadStatus(id, manifest, true), nil
	} else if !errors.Is(err, ErrUploadNotFound) {
		return UploadStatus{}, err
	}
	// Large bundles span multiple listing pages. Bound the complete scan by the
	// validated manifest's part count; unrelated keys or broken cursors refuse.
	maxChunks := 0
	for _, file := range manifest.Files {
		maxChunks += objectPartCount(file.Size)
	}
	sizes := make(map[string]int64)
	keys, err := s.uploadKeys(ctx, org, prefix)
	if err != nil {
		return UploadStatus{}, err
	}
	if s.quota != nil {
		for canonical, key := range keys {
			head, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &s.bucket, Key: &key})
			if errors.Is(objectError(err), ErrUploadNotFound) {
				continue
			}
			if err != nil {
				return UploadStatus{}, err
			}
			if head.Metadata["sema-retired"] != "true" && head.ContentLength != nil {
				sizes[canonical] = *head.ContentLength
			}
		}
	} else {
		input := &s3.ListObjectsV2Input{Bucket: &s.bucket, Prefix: aws.String(prefix + "chunks/"), MaxKeys: aws.Int32(1000)}
		tokens := make(map[string]bool)
		listed := 0
		for page := 0; ; page++ {
			list, err := s.client.ListObjectsV2(ctx, input)
			if err != nil {
				return UploadStatus{}, err
			}
			listed += len(list.Contents)
			if listed > maxChunks || page > maxChunks {
				return UploadStatus{}, errors.New("artifact chunk listing exceeded its bound")
			}
			for _, obj := range list.Contents {
				if obj.Size != nil {
					sizes[aws.ToString(obj.Key)] = *obj.Size
				}
			}
			if !aws.ToBool(list.IsTruncated) {
				break
			}
			token := aws.ToString(list.NextContinuationToken)
			if token == "" || tokens[token] {
				return UploadStatus{}, errors.New("invalid artifact chunk listing cursor")
			}
			tokens[token] = true
			input.ContinuationToken = &token
		}
	}
	for i, file := range manifest.Files {
		if _, err := s.reuseBlob(ctx, org, file); err == nil {
			status.Files[i].Offset = file.Size
			continue
		} else if !errors.Is(err, ErrUploadNotFound) {
			return UploadStatus{}, err
		}
		for part := range objectPartCount(file.Size) {
			offset := int64(part) * ObjectChunkBytes
			size := objectPartSize(file.Size, part)
			if stored, ok := sizes[objectChunkKey(prefix, i, part)]; !ok || stored != size {
				break
			}
			status.Files[i].Offset = offset + size
		}
	}
	return status, nil
}

func objectUploadStatus(id string, manifest appspec.ArtifactManifest, complete bool) UploadStatus {
	status := UploadStatus{ID: id, Complete: complete, ChunkBytes: ObjectChunkBytes, Files: make([]UploadFile, len(manifest.Files))}
	for i, file := range manifest.Files {
		status.Files[i].ArtifactFile = file
		if complete {
			status.Files[i].Offset = file.Size
		}
	}
	return status
}

func objectPartCount(size int64) int { return max(1, int((size+ObjectChunkBytes-1)/ObjectChunkBytes)) }

func objectPartSize(size int64, part int) int64 {
	return min(ObjectChunkBytes, size-int64(part)*ObjectChunkBytes)
}

func objectChunkKey(prefix string, file, part int) string {
	return prefix + "chunks/" + strconv.Itoa(file) + "/" + strconv.Itoa(part)
}

func (s *ObjectStore) SignUploadChunk(ctx context.Context, org, app, id string, index int, offset int64, checksum string) (UploadGrant, error) {
	prefix, err := objectPrefix(org, app, id)
	if err != nil {
		return UploadGrant{}, err
	}
	manifest, err := s.uploadManifest(ctx, prefix, id)
	if err != nil {
		return UploadGrant{}, err
	}
	raw, err := decodeUploadChecksum(checksum)
	if err != nil || len(raw) != sha256.Size || base64.StdEncoding.EncodeToString(raw) != checksum ||
		index < 0 || index >= len(manifest.Files) || offset < 0 || offset%ObjectChunkBytes != 0 ||
		offset/ObjectChunkBytes >= int64(objectPartCount(manifest.Files[index].Size)) {
		return UploadGrant{}, ErrUploadConflict
	}
	if _, err := s.readReceipt(ctx, prefix, manifest); err == nil {
		return UploadGrant{}, ErrUploadConflict
	} else if !errors.Is(err, ErrUploadNotFound) {
		return UploadGrant{}, err
	}
	part := int(offset / ObjectChunkBytes)
	size := objectPartSize(manifest.Files[index].Size, part)
	empty := sha256.Sum256(nil)
	if size == 0 && !bytes.Equal(raw, empty[:]) {
		return UploadGrant{}, ErrUploadConflict
	}
	key := objectChunkKey(prefix, index, part)
	if s.quota != nil {
		if err := s.VerifyQuotaStorage(ctx); err != nil {
			return UploadGrant{}, err
		}
		attempt, err := uploadContentKey(key, checksum)
		if err != nil {
			return UploadGrant{}, err
		}
		nonce := make([]byte, 16)
		if _, err = rand.Read(nonce); err != nil {
			return UploadGrant{}, err
		}
		key, err = s.quota.SelectArtifactUpload(ctx, s.quotaScope, org, key, attempt+"/"+hex.EncodeToString(nonce), size, time.Now().Add(objectUploadTTL))
		if err != nil {
			return UploadGrant{}, err
		}
	}
	signer := s3.NewPresignClient(s.client, func(o *s3.PresignOptions) { o.Expires = objectUploadTTL })
	req, err := signer.PresignPutObject(ctx, &s3.PutObjectInput{
		Bucket: &s.bucket, Key: &key, IfNoneMatch: aws.String("*"),
		ContentLength: aws.Int64(size), ChecksumSHA256: &checksum,
	})
	if err != nil {
		return UploadGrant{}, errors.New("could not sign artifact upload")
	}
	u, err := objectURL(req.URL)
	if err != nil || !validSignedObjectURL(u, objectUploadTTL) {
		return UploadGrant{}, errors.New("object store returned an invalid upload grant")
	}
	signed := signedHeaderNames(u)
	signedChecksum := u.Query().Get("X-Amz-Checksum-Sha256") == checksum ||
		(req.SignedHeader.Get("X-Amz-Checksum-Sha256") == checksum && slices.Contains(signed, "x-amz-checksum-sha256"))
	if req.SignedHeader.Get("If-None-Match") != "*" || !slices.Contains(signed, "if-none-match") || !signedChecksum || (size > 0 && !slices.Contains(signed, "content-length")) {
		return UploadGrant{}, errors.New("object store returned an invalid upload grant")
	}
	return UploadGrant{URL: req.URL, Headers: req.SignedHeader}, nil
}

func (s *ObjectStore) CompleteUpload(ctx context.Context, org, app, id string) (UploadStatus, error) {
	prefix, err := objectPrefix(org, app, id)
	if err != nil {
		return UploadStatus{}, err
	}
	manifest, err := s.uploadManifest(ctx, prefix, id)
	if err != nil {
		return UploadStatus{}, err
	}
	complete := objectUploadStatus(id, manifest, true)
	if _, err := s.readReceipt(ctx, prefix, manifest); err == nil {
		return complete, nil
	} else if !errors.Is(err, ErrUploadNotFound) {
		return UploadStatus{}, err
	}
	// New uploads and public imports share organization blobs. First verify the
	// exact upload versions; publish only blob-layout receipts so placement/grants
	// and cache reuse have one representation. Promotion currently reads/writes an
	// extra storage copy; quantify this preparation overhead in Plan 28 timings.
	keys, err := s.uploadKeys(ctx, org, prefix)
	if err != nil {
		return UploadStatus{}, err
	}
	uploaded := objectReceipt{Prefix: prefix, Keys: keys, Parts: make([][]string, len(manifest.Files))}
	published := objectReceipt{Prefix: prefix, Parts: make([][]string, len(manifest.Files)), Layout: blobLayout}
	for i, file := range manifest.Files {
		versions, err := s.reuseBlob(ctx, org, file)
		if err == nil {
			published.Parts[i] = versions
			continue
		}
		if !errors.Is(err, ErrUploadNotFound) {
			return UploadStatus{}, err
		}
		hash := sha256.New()
		for part := range objectPartCount(file.Size) {
			version, err := s.hashUploadChunk(ctx, uploaded.partKey(i, file, part), objectPartSize(file.Size, part), hash)
			if err != nil {
				return UploadStatus{}, fmt.Errorf("verify artifact %s: %w", file.Path, err)
			}
			uploaded.Parts[i] = append(uploaded.Parts[i], version)
		}
		if fmt.Sprintf("sha256:%x", hash.Sum(nil)) != file.SHA256 {
			return UploadStatus{}, ErrObjectUploadIntegrity
		}
	}
	for i, file := range manifest.Files {
		if len(published.Parts[i]) != 0 {
			continue
		}
		versions, err := s.copyBlob(ctx, s, org, prefix, uploaded, i, file)
		if err != nil {
			return UploadStatus{}, err
		}
		published.Parts[i] = versions
	}
	return complete, s.publishReceipt(ctx, published, manifest)
}

var ErrObjectUploadIntegrity = errors.New("artifact SHA-256 differs from the manifest; correct the source and rerun with --restart")

func (s *ObjectStore) hashUploadChunk(ctx context.Context, key string, size int64, hash io.Writer) (string, error) {
	obj, err := s.getObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: &key})
	if err != nil {
		if errors.Is(objectError(err), ErrUploadNotFound) {
			return "", ErrUploadConflict
		}
		return "", err
	}
	defer func() { _ = obj.Body.Close() }()
	version := aws.ToString(obj.VersionId)
	if !immutableVersion(version) || obj.ContentLength == nil || *obj.ContentLength != size {
		return "", ErrObjectUploadIntegrity
	}
	n, err := io.Copy(hash, io.LimitReader(contextReader{ctx, obj.Body}, size+1))
	if err != nil {
		return "", err
	}
	if n != size {
		return "", ErrObjectUploadIntegrity
	}
	return version, nil
}

func (s *ObjectStore) VerifyCompleted(ctx context.Context, org string, spec appspec.Spec) error {
	if spec.Artifacts == nil {
		return ErrUploadNotFound
	}
	prefix, err := ObjectPrefix(org, spec.Name, *spec.Artifacts)
	if err != nil {
		return err
	}
	_, err = s.readReceipt(ctx, prefix, *spec.Artifacts)
	return err
}
