package ec2prov

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// The link-local instance metadata service. IMDSv2 session tokens are mandatory.
const imdsOrigin = "http://169.254.169.254"

// InstanceIdentity runs on the worker. It reads the instance ID, region and EC2 instance
// identity role credentials from IMDSv2 and signs the challenge-bound STS proof.
// [Instance identity roles](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/iam-roles-for-amazon-ec2.html#ec2-instance-identity-roles)
type InstanceIdentity struct {
	base string
	http *http.Client
}

func NewInstanceIdentity() *InstanceIdentity {
	identity, _ := newInstanceIdentity(imdsOrigin)
	return identity
}

// newInstanceIdentity accepts only the link-local service or a loopback test fixture.
func newInstanceIdentity(base string) (*InstanceIdentity, error) {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "http" || u.Path != "" || u.User != nil || u.RawQuery != "" ||
		(u.Host != "169.254.169.254" && !net.ParseIP(u.Hostname()).IsLoopback()) {
		return nil, errors.New("instance metadata must be the link-local service")
	}
	return &InstanceIdentity{base: base, http: &http.Client{
		Timeout: 5 * time.Second,
		// Never send metadata requests through a proxy or follow redirects.
		Transport:     &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: 2 * time.Second}).DialContext},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (m *InstanceIdentity) request(ctx context.Context, method, path, token string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, method, m.base+path, nil)
	if err != nil {
		return "", err
	}
	if token == "" {
		req.Header.Set("X-aws-ec2-metadata-token-ttl-seconds", "60")
	} else {
		req.Header.Set("X-aws-ec2-metadata-token", token)
	}
	resp, err := m.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("instance metadata %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil || resp.StatusCode != http.StatusOK || len(body) == 0 {
		return "", fmt.Errorf("instance metadata %s: %s", path, resp.Status)
	}
	return strings.TrimSpace(string(body)), nil
}

func (m *InstanceIdentity) session(ctx context.Context) (string, error) {
	return m.request(ctx, http.MethodPut, "/latest/api/token", "")
}

// Identity returns the instance ID and region this worker runs as.
func (m *InstanceIdentity) Identity(ctx context.Context) (instance, region string, err error) {
	token, err := m.session(ctx)
	if err != nil {
		return "", "", err
	}
	return m.identity(ctx, token)
}

func (m *InstanceIdentity) identity(ctx context.Context, token string) (string, string, error) {
	instance, err := m.request(ctx, http.MethodGet, "/latest/meta-data/instance-id", token)
	if err != nil {
		return "", "", err
	}
	region, err := m.request(ctx, http.MethodGet, "/latest/meta-data/placement/region", token)
	if err != nil {
		return "", "", err
	}
	if !instanceID.MatchString(instance) || !regionName.MatchString(region) {
		return "", "", errors.New("instance metadata returned an invalid instance or region")
	}
	return instance, region, nil
}

// Prove refuses a challenge for another instance, then signs it with the instance identity role.
// Ref is the instance ID this worker runs as: its provider reference.
func (m *InstanceIdentity) Ref(ctx context.Context) (string, error) {
	instance, _, err := m.Identity(ctx)
	return instance, err
}

func (m *InstanceIdentity) Prove(ctx context.Context, q appdir.WorkerChallenge) (string, error) {
	token, err := m.session(ctx)
	if err != nil {
		return "", err
	}
	instance, region, err := m.identity(ctx, token)
	if err != nil {
		return "", err
	}
	if q.ProviderRef != instance {
		return "", errors.New("worker challenge names another instance")
	}
	raw, err := m.request(ctx, http.MethodGet, "/latest/meta-data/identity-credentials/ec2/security-credentials/ec2-instance", token)
	if err != nil {
		return "", err
	}
	var role struct {
		Code            string    `json:"Code"`
		AccessKeyID     string    `json:"AccessKeyId"`
		SecretAccessKey string    `json:"SecretAccessKey"`
		Token           string    `json:"Token"`
		Expiration      time.Time `json:"Expiration"`
	}
	if err := json.Unmarshal([]byte(raw), &role); err != nil || role.Code != "Success" || role.AccessKeyID == "" ||
		role.SecretAccessKey == "" || role.Token == "" || !time.Now().Add(time.Minute).Before(role.Expiration) {
		return "", errors.New("instance identity role credentials are unavailable")
	}
	return SignWorkerProof(ctx, region, q, aws.Credentials{
		AccessKeyID: role.AccessKeyID, SecretAccessKey: role.SecretAccessKey, SessionToken: role.Token,
		CanExpire: true, Expires: role.Expiration,
	})
}
