package appregistry

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

// pushSessionSeconds is AssumeRole's minimum session length.
const pushSessionSeconds = 900

var ecrRegistryHost = regexp.MustCompile(`^([0-9]{12})\.dkr\.ecr\.([a-z]{2}(-[a-z]+)+-[0-9])\.amazonaws\.com$`)

// The AWS calls the issuer makes; tests replace them.
type STSAPI interface {
	AssumeRole(context.Context, *sts.AssumeRoleInput, ...func(*sts.Options)) (*sts.AssumeRoleOutput, error)
}

type ECRAdminAPI interface {
	CreateRepository(context.Context, *ecr.CreateRepositoryInput, ...func(*ecr.Options)) (*ecr.CreateRepositoryOutput, error)
	DeleteRepository(context.Context, *ecr.DeleteRepositoryInput, ...func(*ecr.Options)) (*ecr.DeleteRepositoryOutput, error)
	PutLifecyclePolicy(context.Context, *ecr.PutLifecyclePolicyInput, ...func(*ecr.Options)) (*ecr.PutLifecyclePolicyOutput, error)
}

type ECRTokenAPI interface {
	GetAuthorizationToken(context.Context, *ecr.GetAuthorizationTokenInput, ...func(*ecr.Options)) (*ecr.GetAuthorizationTokenOutput, error)
}

// ECRConfig wires the issuer. Admin runs with the control plane's own credentials (it creates
// repositories). TokenClient builds an ECR client from the scoped push session, so the token
// it returns carries only that session's permissions.
type ECRConfig struct {
	Layout      Layout
	PushRoleARN string
	STS         STSAPI
	Admin       ECRAdminAPI
	TokenClient func(aws.Credentials) ECRTokenAPI
	// Usage reads repository and image sizes for the per-organization storage cap. Without it
	// the cap cannot be checked and credential issuance refuses (fail closed).
	Usage ECRUsageAPI
}

// ECRIssuer issues ECR push credentials scoped to one repository (ADR-118).
type ECRIssuer struct {
	cfg     ECRConfig
	account string
	region  string
}

func NewECRIssuer(cfg ECRConfig) (*ECRIssuer, error) {
	if err := cfg.Layout.validate(); err != nil {
		return nil, err
	}
	match := ecrRegistryHost.FindStringSubmatch(cfg.Layout.Registry)
	if match == nil {
		return nil, errors.New("appregistry: the platform registry must be an ECR host such as 123456789012.dkr.ecr.eu-north-1.amazonaws.com")
	}
	if !strings.HasPrefix(cfg.PushRoleARN, "arn:aws:iam::") || cfg.STS == nil || cfg.Admin == nil || cfg.TokenClient == nil {
		return nil, errors.New("appregistry: the push role ARN and AWS clients are required")
	}
	return &ECRIssuer{cfg: cfg, account: match[1], region: match[2]}, nil
}

// Region is the registry's region, for building the default AWS clients.
func (e *ECRIssuer) Region() string { return e.region }

func (e *ECRIssuer) Issue(ctx context.Context, org, app string) (Credential, error) {
	repo, err := e.cfg.Layout.Repository(org, app)
	if err != nil {
		return Credential{}, err
	}
	if err := e.ensureRepository(ctx, repo, org, app); err != nil {
		return Credential{}, err
	}
	policy, err := pushSessionPolicy(fmt.Sprintf("arn:aws:ecr:%s:%s:repository/%s", e.region, e.account, repo))
	if err != nil {
		return Credential{}, err
	}
	session := "sema-push-" + org
	if len(session) > 64 {
		session = session[:64]
	}
	assumed, err := e.cfg.STS.AssumeRole(ctx, &sts.AssumeRoleInput{
		RoleArn: aws.String(e.cfg.PushRoleARN), RoleSessionName: aws.String(session),
		DurationSeconds: aws.Int32(pushSessionSeconds), Policy: aws.String(policy),
	})
	if err != nil {
		return Credential{}, fmt.Errorf("appregistry: assume the push role: %w", err)
	}
	c := assumed.Credentials
	if c == nil || c.AccessKeyId == nil || c.SecretAccessKey == nil || c.SessionToken == nil || c.Expiration == nil {
		return Credential{}, errors.New("appregistry: the push role returned incomplete credentials")
	}
	scoped := aws.Credentials{
		AccessKeyID: aws.ToString(c.AccessKeyId), SecretAccessKey: aws.ToString(c.SecretAccessKey),
		SessionToken: aws.ToString(c.SessionToken), CanExpire: true, Expires: aws.ToTime(c.Expiration),
	}
	out, err := e.cfg.TokenClient(scoped).GetAuthorizationToken(ctx, &ecr.GetAuthorizationTokenInput{})
	if err != nil {
		return Credential{}, fmt.Errorf("appregistry: ECR authorization: %w", err)
	}
	if len(out.AuthorizationData) == 0 || out.AuthorizationData[0].AuthorizationToken == nil {
		return Credential{}, errors.New("appregistry: ECR returned an empty authorization")
	}
	raw, err := base64.StdEncoding.DecodeString(aws.ToString(out.AuthorizationData[0].AuthorizationToken))
	if err != nil {
		return Credential{}, errors.New("appregistry: ECR returned an invalid authorization")
	}
	user, password, ok := strings.Cut(string(raw), ":")
	if !ok || user == "" || password == "" {
		return Credential{}, errors.New("appregistry: ECR returned an invalid authorization")
	}
	expires := scoped.Expires
	if tokenExpiry := out.AuthorizationData[0].ExpiresAt; tokenExpiry != nil && tokenExpiry.Before(expires) {
		expires = *tokenExpiry
	}
	return Credential{Registry: e.cfg.Layout.Registry, Repository: repo, Username: user, Password: password, ExpiresAt: expires}, nil
}

// ensureRepository creates the app's repository on first use: immutable tags, scan on push,
// encrypted, tagged, with an untagged-image expiry. An existing repository is left unchanged.
func (e *ECRIssuer) ensureRepository(ctx context.Context, repo, org, app string) error {
	_, err := e.cfg.Admin.CreateRepository(ctx, &ecr.CreateRepositoryInput{
		RepositoryName:             aws.String(repo),
		ImageTagMutability:         ecrtypes.ImageTagMutabilityImmutable,
		ImageScanningConfiguration: &ecrtypes.ImageScanningConfiguration{ScanOnPush: true},
		EncryptionConfiguration:    &ecrtypes.EncryptionConfiguration{EncryptionType: ecrtypes.EncryptionTypeAes256},
		Tags: []ecrtypes.Tag{
			{Key: aws.String("managed-by"), Value: aws.String("semaphore")},
			{Key: aws.String("semaphore-org"), Value: aws.String(org)},
			{Key: aws.String("semaphore-app"), Value: aws.String(app)},
		},
	})
	var exists *ecrtypes.RepositoryAlreadyExistsException
	if errors.As(err, &exists) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("appregistry: create repository %s: %w", repo, err)
	}
	_, err = e.cfg.Admin.PutLifecyclePolicy(ctx, &ecr.PutLifecyclePolicyInput{
		RepositoryName: aws.String(repo), LifecyclePolicyText: aws.String(untaggedLifecyclePolicy),
	})
	if err != nil {
		return fmt.Errorf("appregistry: set the lifecycle policy of %s: %w", repo, err)
	}
	return nil
}

const untaggedLifecyclePolicy = `{"rules":[{"rulePriority":1,"description":"expire untagged images 7 days after push","selection":{"tagStatus":"untagged","countType":"sinceImagePushed","countUnit":"days","countNumber":7},"action":{"type":"expire"}}]}`

// pushSessionPolicy narrows the push role's session to one repository: the push and read
// actions on that repository ARN, and the registry login (which has no resource scope).
func pushSessionPolicy(repoARN string) (string, error) {
	type statement struct {
		Effect   string   `json:"Effect"`
		Action   []string `json:"Action"`
		Resource []string `json:"Resource"`
	}
	policy := struct {
		Version   string      `json:"Version"`
		Statement []statement `json:"Statement"`
	}{
		Version: "2012-10-17",
		Statement: []statement{
			{Effect: "Allow", Action: []string{"ecr:GetAuthorizationToken"}, Resource: []string{"*"}},
			{Effect: "Allow", Action: []string{
				"ecr:BatchCheckLayerAvailability", "ecr:InitiateLayerUpload", "ecr:UploadLayerPart",
				"ecr:CompleteLayerUpload", "ecr:PutImage", "ecr:BatchGetImage", "ecr:GetDownloadUrlForLayer",
			}, Resource: []string{repoARN}},
		},
	}
	data, err := json.Marshal(policy)
	return string(data), err
}

// DefaultTokenClient builds an ECR client in region that signs with the scoped session.
func DefaultTokenClient(region string) func(aws.Credentials) ECRTokenAPI {
	return func(creds aws.Credentials) ECRTokenAPI {
		return ecr.New(ecr.Options{Region: region, Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return creds, nil
		})})
	}
}

// RegionOf returns the region of an ECR registry host.
func RegionOf(registry string) (string, error) {
	match := ecrRegistryHost.FindStringSubmatch(registry)
	if match == nil {
		return "", errors.New("appregistry: not an ECR registry host")
	}
	return match[2], nil
}

// RemoveRepository deletes a retired app's repository and its images. A repository that is
// already gone counts as removed, so a retry after a lost reply succeeds.
func (e *ECRIssuer) RemoveRepository(ctx context.Context, org, app string) error {
	repo, err := e.cfg.Layout.Repository(org, app)
	if err != nil {
		return err
	}
	_, err = e.cfg.Admin.DeleteRepository(ctx, &ecr.DeleteRepositoryInput{RepositoryName: aws.String(repo), Force: true})
	var missing *ecrtypes.RepositoryNotFoundException
	if err != nil && !errors.As(err, &missing) {
		return fmt.Errorf("appregistry: delete repository %s: %w", repo, err)
	}
	return nil
}
