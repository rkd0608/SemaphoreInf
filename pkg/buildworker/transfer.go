package buildworker

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/buildexport"
	"github.com/semaphoreinf/platform/pkg/buildsource"
)

// Transfer is supplied once on the guest's private input channel. The source
// identity and expiry come from the supervisor, separately from guest readback.
type Transfer struct {
	URL          string    `json:"url"`
	SourceSHA256 string    `json:"source_sha256"`
	SourceToken  string    `json:"source_token"`
	OutputToken  string    `json:"output_token"`
	ExpiresAt    time.Time `json:"expires_at"`
}

type TransferReceipt struct {
	ArchiveSHA256 string `json:"archive_sha256"`
	ArchiveBytes  int64  `json:"archive_bytes"`
}

// ValidateOrigin applies the same strict private-channel URL policy at startup.
func ValidateOrigin(origin string) error {
	grant := Transfer{URL: origin + "/v1/build-transfers/btx_" + strings.Repeat("0", 64),
		SourceSHA256: "sha256:" + strings.Repeat("0", 64), SourceToken: "bts_" + strings.Repeat("0", 64), OutputToken: "bto_" + strings.Repeat("0", 64), ExpiresAt: time.Now().Add(time.Minute)}
	_, err := grant.validate()
	return err
}

var (
	transferPath = regexp.MustCompile(`^/v1/build-transfers/(btx_[a-f0-9]{64})$`)
	sourceGrant  = regexp.MustCompile(`^bts_[a-f0-9]{64}$`)
	outputGrant  = regexp.MustCompile(`^bto_[a-f0-9]{64}$`)
	sourceDigest = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
)

func (t Transfer) validate() (string, error) {
	endpoint, err := url.Parse(t.URL)
	if err != nil || endpoint.Hostname() == "" || endpoint.User != nil ||
		endpoint.RawPath != "" || endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" {
		return "", errors.New("invalid build transfer endpoint")
	}
	match := transferPath.FindStringSubmatch(endpoint.Path)
	if len(match) == 0 || (endpoint.Scheme != "https" &&
		(endpoint.Scheme != "http" || !net.ParseIP(endpoint.Hostname()).IsLoopback())) {
		return "", errors.New("build transfer requires a scoped HTTPS endpoint or numeric loopback")
	}
	if !sourceGrant.MatchString(t.SourceToken) || !outputGrant.MatchString(t.OutputToken) ||
		!sourceDigest.MatchString(t.SourceSHA256) || !t.ExpiresAt.After(time.Now()) {
		return "", errors.New("invalid or expired build transfer grant")
	}
	return match[1], nil
}

// BuildAndUpload verifies the exact source, runs the pinned local client and
// sends one output. Publication authority stays with the trusted supervisor.
func BuildAndUpload(ctx context.Context, grant Transfer, request Request, scratchRoot string, logs io.Writer) (receipt TransferReceipt, err error) {
	id, err := grant.validate()
	if err != nil {
		return receipt, err
	}
	deadline := time.Now().Add(30 * time.Minute)
	if grant.ExpiresAt.Before(deadline) {
		deadline = grant.ExpiresAt
	}
	ctx, stop := context.WithDeadline(ctx, deadline)
	defer stop()
	info, err := os.Lstat(scratchRoot)
	if err != nil || !filepath.IsAbs(scratchRoot) || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return receipt, errors.New("build transfer requires an existing absolute private scratch directory")
	}
	scratch, err := os.MkdirTemp(scratchRoot, "sema-build-transfer-")
	if err != nil {
		return receipt, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()

	// This channel carries attempt credentials. Connect to the configured
	// private listener directly, and refuse redirects without forwarding them.
	transport := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	request.SourceSHA256 = grant.SourceSHA256
	request.Source, err = downloadManifest(ctx, client, grant)
	if err != nil {
		return receipt, err
	}
	request.SourceDir, err = downloadSource(ctx, client, grant, scratch, request.Source)
	if err != nil {
		return receipt, err
	}
	output, err := os.CreateTemp(scratch, "export-*.tar")
	if err != nil {
		return receipt, err
	}
	defer func() { _ = output.Close() }()
	hash := sha256.New()
	if err := Build(ctx, request, io.MultiWriter(output, hash), logs); err != nil {
		return receipt, err
	}
	length, err := output.Seek(0, io.SeekCurrent)
	if err != nil {
		return receipt, err
	}
	digest := fmt.Sprintf("sha256:%x", hash.Sum(nil))
	if !buildexport.ValidArchiveIdentity(digest, length) {
		return receipt, errors.New("invalid build export length or digest")
	}
	receipt = TransferReceipt{ArchiveSHA256: digest, ArchiveBytes: length}
	if err := uploadExport(ctx, client, grant, id, receipt, io.NewSectionReader(output, 0, length)); err != nil {
		return TransferReceipt{}, err
	}
	return receipt, nil
}

func getSource(ctx context.Context, client *http.Client, grant Transfer, path string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, grant.URL+path, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+grant.SourceToken)
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("build input request: %w", err)
	}
	if response.StatusCode != http.StatusOK || response.Header.Get("X-Source-SHA256") != grant.SourceSHA256 {
		_ = response.Body.Close()
		return nil, fmt.Errorf("build input refused or differed from its identity (HTTP %d)", response.StatusCode)
	}
	return response, nil
}

func downloadManifest(ctx context.Context, client *http.Client, grant Transfer) (buildsource.Manifest, error) {
	var result struct{ Data buildsource.Manifest }
	response, err := getSource(ctx, client, grant, "/manifest")
	if err != nil {
		return result.Data, err
	}
	defer func() { _ = response.Body.Close() }()
	const limit = 4 << 20
	raw, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return result.Data, err
	}
	if len(raw) > limit || json.Unmarshal(raw, &result) != nil {
		return result.Data, errors.New("invalid build source manifest response")
	}
	if digest, err := result.Data.Digest(); err != nil || digest != grant.SourceSHA256 {
		return result.Data, errors.New("build source manifest differs from its expected digest")
	}
	return result.Data, nil
}

func downloadSource(ctx context.Context, client *http.Client, grant Transfer, scratch string, manifest buildsource.Manifest) (string, error) {
	response, err := getSource(ctx, client, grant, "/source")
	if err != nil {
		return "", err
	}
	defer func() { _ = response.Body.Close() }()
	input, err := os.CreateTemp(scratch, "source-*.tar")
	if err != nil {
		return "", err
	}
	defer func() {
		_ = input.Close()
		_ = os.Remove(input.Name())
	}()
	length, err := io.Copy(input, io.LimitReader(response.Body, buildsource.MaxArchiveBytes+1))
	if err != nil {
		return "", err
	}
	digest := response.Trailer.Get("X-Archive-SHA256")
	if length > buildsource.MaxArchiveBytes || !buildexport.ValidArchiveIdentity(digest, length) {
		return "", errors.New("build source transfer exceeded its bound or lacked a completed digest")
	}
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	return buildsource.Extract(ctx, scratch, manifest, input, digest)
}

func uploadExport(ctx context.Context, client *http.Client, grant Transfer, id string, receipt TransferReceipt, archive io.Reader) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, grant.URL+"/output", archive)
	if err != nil {
		return err
	}
	request.ContentLength = receipt.ArchiveBytes
	request.Header.Set("Authorization", "Bearer "+grant.OutputToken)
	request.Header.Set("X-Archive-SHA256", receipt.ArchiveSHA256)
	request.Header.Set("Content-Type", "application/x-tar")
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("build output upload requires reconciliation: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusCreated {
		return fmt.Errorf("build output upload requires reconciliation (HTTP %d)", response.StatusCode)
	}
	var result struct {
		Data struct {
			TransferReceipt
			ID    string `json:"id"`
			State string `json:"state"`
		}
	}
	const limit = 4096
	raw, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || len(raw) > limit || json.Unmarshal(raw, &result) != nil ||
		result.Data.ID != id || result.Data.State != "stored" || result.Data.TransferReceipt != receipt {
		return errors.New("build output upload requires exact stored-receipt reconciliation")
	}
	return nil
}

// DecodeTransfer accepts one bounded grant document from the private channel.
func DecodeTransfer(input io.Reader) (Transfer, error) {
	var grant Transfer
	const limit = 16 << 10
	raw, err := io.ReadAll(io.LimitReader(input, limit+1))
	if err != nil {
		return grant, err
	}
	if len(raw) > limit || json.Unmarshal(raw, &grant) != nil {
		return grant, errors.New("invalid build transfer grant document")
	}
	return grant, nil
}
