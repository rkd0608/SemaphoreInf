package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"

	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/imagemirror"
	"github.com/semaphoreinf/platform/pkg/provider/nebiusprov"
)

// catalogArtifactStore is a placement's own S3-compatible artifact store (ADR-112). The catalog
// names its endpoint and bucket; credentials come only from the process environment under
// CredentialsEnv (<prefix>_ACCESS_KEY / _SECRET_KEY, or <prefix>_CREDENTIALS=instance-role).
type catalogArtifactStore struct {
	Endpoint       string `json:"endpoint"`
	Region         string `json:"region"`
	Bucket         string `json:"bucket"`
	CredentialsEnv string `json:"credentials_env"`
	// Registry, when set, mirrors each revision's image into the placement's own registry.
	Registry *catalogImageRegistry `json:"registry,omitempty"`
}

// catalogImageRegistry is a placement's container registry repository. It authenticates either
// with <CredentialsEnv>_USERNAME and <CredentialsEnv>_PASSWORD from the process environment, or,
// with Auth "nebius-service-account", as the controller's Nebius service account using fresh
// IAM tokens (no stored registry key; R6 per-run credentials).
type catalogImageRegistry struct {
	Repository     string `json:"repository"`
	CredentialsEnv string `json:"credentials_env,omitempty"`
	Auth           string `json:"auth,omitempty"`
}

// registryAuthNebiusServiceAccount authenticates to Nebius Container Registry with the
// service account in SEMA_NEBIUS_SERVICE_ACCOUNT_FILE.
const registryAuthNebiusServiceAccount = "nebius-service-account"

// nebiusRegistryHost matches Nebius Container Registry endpoints, cr.<region>.nebius.cloud.
var nebiusRegistryHost = regexp.MustCompile(`^cr\.[a-z0-9-]+\.nebius\.cloud/`)

// defaultNebiusRegistryTokens mints IAM tokens for the controller's service account.
func defaultNebiusRegistryTokens() (nebiusprov.TokenSource, error) {
	ctx, cancel := context.WithTimeout(context.Background(), nebiusSDKInit)
	defer cancel()
	return nebiusprov.NewSDK(ctx, os.Getenv("SEMA_NEBIUS_SERVICE_ACCOUNT_FILE"))
}

// nebiusRegistryTokens is replaced in tests.
var nebiusRegistryTokens = defaultNebiusRegistryTokens

// platformArtifactPrefix is the platform store's own credential prefix; a placement never
// reuses it, so a placement store cannot be the platform store under another name.
const platformArtifactPrefix = "SEMA_ARTIFACT_S3"

var (
	credentialEnvPrefix = regexp.MustCompile(`^SEMA_[A-Z0-9_]{1,48}$`)
	bucketName          = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
)

func (c catalogArtifactStore) validate() error {
	if err := artifactEndpoint(c.Endpoint); err != nil || c.Region == "" || !bucketName.MatchString(c.Bucket) {
		return errors.New("artifacts requires an HTTPS (or numeric loopback) endpoint, a region and a bucket")
	}
	if !credentialEnvPrefix.MatchString(c.CredentialsEnv) || c.CredentialsEnv == platformArtifactPrefix {
		return errors.New("artifacts.credentials_env must be a SEMA_ prefix distinct from " + platformArtifactPrefix)
	}
	if r := c.Registry; r != nil {
		if _, err := name.NewRepository(r.Repository, name.StrictValidation); err != nil || !strings.Contains(r.Repository, "/") {
			return errors.New("artifacts.registry.repository must be a registry repository without tag or digest")
		}
		switch {
		case r.Auth == registryAuthNebiusServiceAccount && r.CredentialsEnv == "":
			if !nebiusRegistryHost.MatchString(r.Repository) {
				return errors.New("artifacts.registry auth nebius-service-account needs a cr.<region>.nebius.cloud repository")
			}
		case r.Auth != "":
			return errors.New("artifacts.registry takes credentials_env or auth \"nebius-service-account\", not both or another")
		case !credentialEnvPrefix.MatchString(r.CredentialsEnv) || r.CredentialsEnv == platformArtifactPrefix ||
			r.CredentialsEnv == c.CredentialsEnv:
			return errors.New("artifacts.registry.credentials_env must be its own SEMA_ prefix")
		}
	}
	return nil
}

// placementImageMirror builds the registry mirror for a placement from its own credentials.
func placementImageMirror(r *catalogImageRegistry, provider string) (*imagemirror.Mirror, error) {
	ecrLogin, err := ecrSourceAuth()
	if err != nil {
		return nil, err
	}
	source := sourceKeychain{ecr: ecrLogin, fallback: authn.DefaultKeychain}
	if r.Auth == registryAuthNebiusServiceAccount {
		if provider != "nebius" {
			return nil, errors.New("only a Nebius placement may use the Nebius service account for its registry")
		}
		tokens, err := nebiusRegistryTokens()
		if err != nil {
			return nil, err
		}
		return imagemirror.New(imagemirror.Config{
			SourceKeychain: source, Target: r.Repository, TargetAuth: nebiusprov.RegistryTokenAuth{Source: tokens},
		})
	}
	user, password := os.Getenv(r.CredentialsEnv+"_USERNAME"), os.Getenv(r.CredentialsEnv+"_PASSWORD")
	if user == "" || password == "" {
		return nil, fmt.Errorf("placement registry requires process-only %s_USERNAME and %s_PASSWORD", r.CredentialsEnv, r.CredentialsEnv)
	}
	return imagemirror.New(imagemirror.Config{
		SourceKeychain: source, Target: r.Repository, TargetAuth: &authn.Basic{Username: user, Password: password},
	})
}

func artifactEndpoint(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || (u.Scheme != "https" && (u.Scheme != "http" || !net.ParseIP(u.Hostname()).IsLoopback())) {
		return errors.New("artifact endpoint must be HTTPS or numeric loopback")
	}
	return nil
}

// expectContinueBytes makes the S3 client send Expect: 100-continue on any body of 1 byte or more.
const expectContinueBytes = 1

// s3ArtifactStore builds an object store from an endpoint and a credential prefix.
func s3ArtifactStore(endpoint, region, bucket, prefix string) (*appartifact.ObjectStore, error) {
	if err := artifactEndpoint(endpoint); err != nil || region == "" {
		return nil, fmt.Errorf("artifact storage requires a region and an HTTPS or numeric loopback endpoint (%s)", prefix)
	}
	credentials, _, err := awsCredentials(prefix)
	if err != nil {
		return nil, err
	}
	client := s3.New(s3.Options{
		Region: region, BaseEndpoint: &endpoint, UsePathStyle: true, Credentials: credentials,
		// Every write with a body asks before sending it. Nebius evaluates If-None-Match before
		// reading the body and documents unexpected errors for clients that send it unasked;
		// S3 accepts the header too. The quota's conditional writes depend on a clean refusal.
		ContinueHeaderThresholdBytes: expectContinueBytes,
	})
	return appartifact.NewObjectStore(client, bucket)
}

// placementArtifactStores builds each placement's copy store, reading the platform store once.
// A fleet with no placement stores needs no platform store credentials.
func placementArtifactStores(selected []catalogPlacement, platform func() (*appartifact.ObjectStore, error)) (map[string]appdir.BundlePlacementStore, error) {
	out := map[string]appdir.BundlePlacementStore{}
	var source *appartifact.ObjectStore
	for _, p := range selected {
		if p.artifacts == nil {
			continue
		}
		if source == nil {
			var err error
			if source, err = platform(); err != nil {
				return nil, fmt.Errorf("placement %s copies artifacts from the platform store: %w", p.name, err)
			}
		}
		a := p.artifacts
		target, err := s3ArtifactStore(a.Endpoint, a.Region, a.Bucket, a.CredentialsEnv)
		if err != nil {
			return nil, fmt.Errorf("placement %s artifacts: %w", p.name, err)
		}
		store := appdir.BundlePlacementStore{Provider: p.provider, Source: source, Target: target}
		if a.Registry != nil {
			mirror, err := placementImageMirror(a.Registry, p.provider)
			if err != nil {
				return nil, fmt.Errorf("placement %s registry: %w", p.name, err)
			}
			store.Images = mirror
		}
		out[p.name] = store
	}
	return out, nil
}

// apiPlacementArtifactStores reads the provider catalog only for its artifact stores, so the
// API can sign each placement's worker grants. Provider configs are not loaded here.
func apiPlacementArtifactStores(path string) (map[string]*appartifact.ObjectStore, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("SEMA_ARTIFACT_PLACEMENT_CATALOG: %w", err)
	}
	defer func() { _ = file.Close() }()
	var catalog struct {
		Profiles []catalogProfile `json:"profiles"`
	}
	if err := decodeProviderConfig(file, &catalog); err != nil {
		return nil, fmt.Errorf("invalid provider catalog: %w", err)
	}
	stores := map[string]*appartifact.ObjectStore{}
	for _, p := range catalog.Profiles {
		if p.Artifacts == nil {
			continue
		}
		if !catalogProfileName.MatchString(p.Name) || stores[p.Name] != nil {
			return nil, errors.New("provider catalog requires unique lowercase profile names")
		}
		if err := p.Artifacts.validate(); err != nil {
			return nil, fmt.Errorf("profile %q: %w", p.Name, err)
		}
		a := p.Artifacts
		store, err := s3ArtifactStore(a.Endpoint, a.Region, a.Bucket, a.CredentialsEnv)
		if err != nil {
			return nil, fmt.Errorf("profile %q artifacts: %w", p.Name, err)
		}
		stores[p.Name] = store
	}
	if len(stores) == 0 {
		return nil, errors.New("SEMA_ARTIFACT_PLACEMENT_CATALOG names no placement with an artifact store")
	}
	return stores, nil
}
