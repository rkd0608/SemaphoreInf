package appartifact

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

const (
	objectGrantTTL = 10 * time.Minute
	// Up to 2303 part versions, including empty files, with JSON escaping.
	maxObjectReceipt = 16 << 20
	// ArtifactGrantJSONLimit also covers the signed URLs and headers for those parts.
	ArtifactGrantJSONLimit = 32 << 20
)

// ObjectStore verifies uploaded files in a versioned, private S3-compatible bucket.
// The caller configures the endpoint and supplies the trusted preparation service's credentials.
type ObjectStore struct {
	client *s3.Client
	bucket string
	// Hosted APIs and placement controllers attach the shared durable quota ledger.
	quota          ObjectQuota
	quotaScope     string
	quotaProbeOnce sync.Once
	quotaProbeErr  error
}

func NewObjectStore(client *s3.Client, bucket string) (*ObjectStore, error) {
	if client == nil || bucket == "" {
		return nil, errors.New("artifacts: S3 client and bucket required")
	}
	return &ObjectStore{client: client, bucket: bucket}, nil
}

// ObjectPrefix identifies a bundle's objects. The uploader writes each declared file
// under files/<path>. Only the verifier may write complete.json.
func ObjectPrefix(org, app string, manifest appspec.ArtifactManifest) (string, error) {
	id, err := manifest.Digest()
	if err != nil {
		return "", err
	}
	return objectPrefix(org, app, id)
}

func objectPrefix(org, app, id string) (string, error) {
	if !organizationID.MatchString(org) || !appspec.ValidName(app) || !bundleID.MatchString(id) {
		return "", errors.New("artifacts: invalid organization or app")
	}
	return "release-artifacts/" + org + "/" + app + "/" + id + "/", nil
}

type objectReceipt struct {
	PublishedAt time.Time  `json:"published_at,omitempty"`
	Prefix      string     `json:"prefix"`
	Versions    []string   `json:"versions,omitempty"`
	Parts       [][]string `json:"parts,omitempty"`
	// Layout "blobs" means each file's parts live in the organization's content-addressed blobs
	// (placement copies, ADR-112); the keys derive from the file's SHA-256, never from the receipt.
	Layout string `json:"layout,omitempty"`
	// Keys is an internal snapshot for in-progress upload promotion, never trusted from a receipt.
	Keys map[string]string `json:"-"`
}

// partKey is the object key of one part of the i-th canonical file.
func (r objectReceipt) partKey(i int, file appspec.ArtifactFile, part int) string {
	if r.Layout == blobLayout {
		org := strings.Split(r.Prefix, "/")[1]
		return blobPartKey(org, file.SHA256, part)
	}
	canonical := objectChunkKey(r.Prefix, i, part)
	if key := r.Keys[canonical]; key != "" {
		return key
	}
	return canonical
}

// Complete verifies a stable version of every file, then conditionally publishes their receipt.
// A retry uses the first committed receipt, including after an ambiguous publish response.
func (s *ObjectStore) Complete(ctx context.Context, org, app string, manifest appspec.ArtifactManifest) error {
	prefix, err := ObjectPrefix(org, app, manifest)
	if err != nil {
		return err
	}
	if _, err := s.readReceipt(ctx, prefix, manifest); err == nil {
		return nil
	} else if !errors.Is(err, ErrUploadNotFound) {
		return err
	}
	receipt := objectReceipt{Prefix: prefix, Versions: make([]string, 0, len(manifest.Files))}
	for _, file := range manifest.Canonical().Files {
		version, err := s.verifyObject(ctx, prefix+"files/"+file.Path, file)
		if err != nil {
			return fmt.Errorf("verify artifact %s: %w", file.Path, err)
		}
		receipt.Versions = append(receipt.Versions, version)
	}
	return s.publishReceipt(ctx, receipt, manifest)
}

func (s *ObjectStore) publishReceipt(ctx context.Context, receipt objectReceipt, manifest appspec.ArtifactManifest) error {
	if receipt.PublishedAt.IsZero() {
		receipt.PublishedAt = time.Now().UTC().Truncate(time.Second)
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err = s.putOnce(ctx, receipt.Prefix+"complete.json", raw, maxObjectReceipt)
	if err == nil {
		return nil
	}
	if _, readErr := s.readReceipt(ctx, receipt.Prefix, manifest); readErr == nil {
		return nil
	}
	return fmt.Errorf("publish artifact receipt: %w", err)
}

func (s *ObjectStore) verifyObject(ctx context.Context, key string, file appspec.ArtifactFile) (string, error) {
	obj, err := s.getObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)})
	if err != nil {
		return "", objectError(err)
	}
	defer func() { _ = obj.Body.Close() }()
	version := aws.ToString(obj.VersionId)
	if !immutableVersion(version) {
		return "", errors.New("artifact object has no immutable version")
	}
	if obj.ContentLength == nil || *obj.ContentLength != file.Size {
		return "", errArtifactMismatch
	}
	if err := verifyFileBytes(ctx, file, obj.Body, io.Discard); err != nil {
		return "", err
	}
	return version, nil
}

func immutableVersion(version string) bool {
	return version != "" && version != "null" && len(version) <= 1024
}

func (s *ObjectStore) readReceipt(ctx context.Context, prefix string, manifest appspec.ArtifactManifest) (objectReceipt, error) {
	var receipt objectReceipt
	obj, err := s.getObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(prefix + "complete.json")})
	if err != nil {
		return receipt, objectError(err)
	}
	defer func() { _ = obj.Body.Close() }()
	if !immutableVersion(aws.ToString(obj.VersionId)) {
		return receipt, errors.New("artifact receipt has no immutable version")
	}
	raw, err := io.ReadAll(io.LimitReader(obj.Body, maxObjectReceipt+1))
	if err != nil {
		return receipt, err
	}
	if len(raw) > maxObjectReceipt || json.Unmarshal(raw, &receipt) != nil || receipt.Prefix != prefix {
		return receipt, errors.New("invalid artifact completion receipt")
	}
	if len(receipt.Parts) == 0 && len(receipt.Versions) == len(manifest.Files) {
		for _, version := range receipt.Versions {
			if !immutableVersion(version) {
				return receipt, errors.New("invalid version in artifact completion receipt")
			}
		}
		return receipt, nil
	}
	if len(receipt.Versions) != 0 || len(receipt.Parts) != len(manifest.Files) ||
		(receipt.Layout != "" && receipt.Layout != blobLayout) {
		return receipt, errors.New("invalid artifact completion receipt")
	}
	for i, file := range manifest.Canonical().Files {
		if len(receipt.Parts[i]) != objectPartCount(file.Size) {
			return receipt, errors.New("invalid part count in artifact completion receipt")
		}
		for _, version := range receipt.Parts[i] {
			if !immutableVersion(version) {
				return receipt, errors.New("invalid part version in artifact completion receipt")
			}
		}
	}
	return receipt, nil
}

func objectError(err error) error {
	var api smithy.APIError
	if errors.As(err, &api) && (api.ErrorCode() == "NoSuchKey" || api.ErrorCode() == "NotFound") {
		return ErrUploadNotFound
	}
	return err
}

// ObjectGrant signs a read of one exact object version. The URL and headers are credentials.
type ObjectGrant struct {
	URL     string        `json:"url,omitempty"`
	Headers http.Header   `json:"headers,omitempty"`
	Version string        `json:"version,omitempty"`
	Parts   []ObjectGrant `json:"parts,omitempty"`
}

// DownloadGrants loads only the completed receipt. It signs the recorded object versions in
// canonical manifest order, so a later overwrite cannot redirect preparation to new bytes.
func (s *ObjectStore) DownloadGrants(ctx context.Context, org, app string, manifest appspec.ArtifactManifest) ([]ObjectGrant, error) {
	return s.DownloadGrantsUntil(ctx, org, app, manifest, time.Now().Add(objectGrantTTL))
}

func (s *ObjectStore) DownloadGrantsUntil(ctx context.Context, org, app string, manifest appspec.ArtifactManifest, expires time.Time) ([]ObjectGrant, error) {
	prefix, err := ObjectPrefix(org, app, manifest)
	if err != nil {
		return nil, err
	}
	receipt, err := s.readReceipt(ctx, prefix, manifest)
	if err != nil {
		return nil, err
	}
	signer := s3.NewPresignClient(s.client)
	grants := make([]ObjectGrant, 0, len(manifest.Files))
	for i, file := range manifest.Canonical().Files {
		if len(receipt.Parts) == 0 {
			grant, err := s.signDownload(ctx, signer, prefix+"files/"+file.Path, receipt.Versions[i], expires)
			if err != nil {
				return nil, err
			}
			grants = append(grants, grant)
			continue
		}
		grant := ObjectGrant{Parts: make([]ObjectGrant, 0, len(receipt.Parts[i]))}
		for part, version := range receipt.Parts[i] {
			p, err := s.signDownload(ctx, signer, receipt.partKey(i, file, part), version, expires)
			if err != nil {
				return nil, err
			}
			grant.Parts = append(grant.Parts, p)
		}
		grants = append(grants, grant)
	}
	return grants, nil
}

func (s *ObjectStore) signDownload(ctx context.Context, signer *s3.PresignClient, key, version string, expires time.Time) (ObjectGrant, error) {
	ttl := min(time.Until(expires), objectGrantTTL).Truncate(time.Second)
	if ttl < time.Second {
		return ObjectGrant{}, errors.New("artifact preparation grant deadline expired")
	}
	physical, err := s.physicalKey(ctx, key)
	if err != nil {
		return ObjectGrant{}, err
	}
	key = physical
	req, err := signer.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: &s.bucket, Key: &key, VersionId: &version,
	}, func(o *s3.PresignOptions) { o.Expires = ttl })
	if err != nil {
		return ObjectGrant{}, errors.New("could not sign artifact download")
	}
	grant := ObjectGrant{URL: req.URL, Headers: req.SignedHeader, Version: version}
	if !validObjectGrant(grant) {
		return ObjectGrant{}, errors.New("object store returned an invalid versioned grant")
	}
	return grant, nil
}

// PrepareFromObjects materializes a verified bundle using only its short-lived read grants.
// The caller supplies the trusted revision's spec. The downloaded bytes are independently verified.
func (s *LocalStore) PrepareFromObjects(ctx context.Context, org string, spec appspec.Spec, grants []ObjectGrant) (string, error) {
	digest, _, err := s.PrepareFromObjectsReport(ctx, org, spec, grants)
	return digest, err
}

// PrepareFromObjectsReport is PrepareFromObjects that also reports how many files were
// downloaded and how many were reused from the organization's file store. A bundle that
// already exists is only verified, and reports nothing.
func (s *LocalStore) PrepareFromObjectsReport(ctx context.Context, org string, spec appspec.Spec, grants []ObjectGrant) (string, PrepareReport, error) {
	var report PrepareReport
	if spec.Artifacts == nil || len(grants) != len(spec.Artifacts.Files) {
		return "", report, errors.New("artifact grants must match the spec manifest")
	}
	transport := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 30 * time.Second, DisableCompression: true,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	digest, err := s.prepare(ctx, org, spec, func(payload string, _ []appspec.ArtifactFile) error {
		// The organization directory exists by now: prepare created it for the bundle.
		store, err := s.blobs(org)
		if err != nil {
			return err
		}
		report, err = store.materialize(ctx, client, payload, spec.Artifacts.Canonical().Files, grants)
		return err
	})
	return digest, report, err
}

func validObjectGrant(grant ObjectGrant) bool {
	u, err := objectURL(grant.URL)
	if err != nil {
		return false
	}
	query := u.Query()
	return len(grant.Parts) == 0 && validSignedObjectURL(u, objectGrantTTL) &&
		immutableVersion(grant.Version) && query.Get("versionId") == grant.Version
}

func validSignedObjectURL(u *url.URL, ttl time.Duration) bool {
	q := u.Query()
	seconds, err := strconv.Atoi(q.Get("X-Amz-Expires"))
	return err == nil && seconds > 0 && seconds <= int(ttl/time.Second) &&
		q.Get("X-Amz-Algorithm") == "AWS4-HMAC-SHA256" && q.Get("X-Amz-Signature") != ""
}

func signedHeaderNames(u *url.URL) []string {
	return strings.Split(u.Query().Get("X-Amz-SignedHeaders"), ";")
}

func objectURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" ||
		(u.Scheme != "https" && (u.Scheme != "http" || !net.ParseIP(u.Hostname()).IsLoopback())) {
		return nil, errors.New("artifact object URL requires HTTPS or numeric loopback")
	}
	return u, nil
}

func downloadFile(ctx context.Context, client *http.Client, payload string, file appspec.ArtifactFile, grant ObjectGrant) error {
	return writePreparedFile(payload, file, func(out io.Writer) error {
		hash := sha256.New()
		output := progressWriter(ctx, io.MultiWriter(out, hash))
		if len(grant.Parts) == 0 {
			if err := downloadObject(ctx, client, grant, file.Size, output); err != nil {
				return err
			}
		} else {
			if len(grant.Parts) != objectPartCount(file.Size) {
				return errors.New("invalid artifact download part count")
			}
			for i, part := range grant.Parts {
				if err := downloadObject(ctx, client, part, objectPartSize(file.Size, i), output); err != nil {
					return err
				}
			}
		}
		if fmt.Sprintf("sha256:%x", hash.Sum(nil)) != file.SHA256 {
			return errArtifactMismatch
		}
		return nil
	})
}

func downloadObject(ctx context.Context, client *http.Client, grant ObjectGrant, size int64, out io.Writer) error {
	if !validObjectGrant(grant) {
		return errors.New("invalid versioned artifact download grant")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, grant.URL, nil)
	if err != nil {
		return errors.New("invalid artifact download request")
	}
	req.Header = grant.Headers.Clone()
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("artifact download request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("artifact download returned HTTP %d", resp.StatusCode)
	}
	if resp.Header.Get("X-Amz-Version-Id") != grant.Version || resp.ContentLength != size {
		return errors.New("downloaded artifact version or size did not match")
	}
	n, err := io.Copy(out, io.LimitReader(contextReader{ctx, resp.Body}, size+1))
	if err == nil && n != size {
		err = errArtifactMismatch
	}
	return err
}
