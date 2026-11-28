package appregistry

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	ststypes "github.com/aws/aws-sdk-go-v2/service/sts/types"
)

const ecrHost = "123456789012.dkr.ecr.eu-north-1.amazonaws.com"

func TestLayoutRepository(t *testing.T) {
	layout := Layout{Registry: ecrHost, Prefix: "sema"}
	repo, err := layout.Repository("org_ab12", "my-app")
	if err != nil || repo != "sema/org_ab12/my-app" {
		t.Fatalf("repository = %q, %v", repo, err)
	}
	for _, tc := range []struct{ org, app string }{
		{"", "my-app"}, {"org_ab12", ""}, {"ORG", "my-app"}, {"org/x", "app"}, {"org_ab12", "../x"}, {"org_ab12", "UPPER"},
	} {
		if _, err := layout.Repository(tc.org, tc.app); err == nil {
			t.Errorf("Repository(%q, %q) accepted an invalid name", tc.org, tc.app)
		}
	}
}

func TestLayoutCheckOwner(t *testing.T) {
	layout := Layout{Registry: ecrHost, Prefix: "sema"}
	digest := "@sha256:" + strings.Repeat("a", 64)
	for _, tc := range []struct {
		image string
		ok    bool
	}{
		{ecrHost + "/sema/org_ab12/my-app" + digest, true},
		{ecrHost + "/sema/org_ab12/other-app" + digest, true}, // any app of the same org
		{ecrHost + "/sema/org_zz99/my-app" + digest, false},   // another organization
		{ecrHost + "/sema/org_ab12" + digest, false},          // the org root, not an app repository
		{ecrHost + "/sema/org_ab12x/my-app" + digest, false},  // prefix of an org ID is not the org
		{ecrHost + "/fixtures/echo" + digest, false},          // platform registry, outside the prefix
		{"python" + digest, true},                             // a public image
		{"ghcr.io/acme/model" + digest, true},                 // the customer's own registry
		{strings.ToUpper(ecrHost) + "/sema/org_zz99/my-app" + digest, false},
		{ecrHost + ":443/sema/org_zz99/my-app" + digest, false},
		{ecrHost + "/sema/org_ab12/my-app:v1" + digest, true},
	} {
		err := layout.CheckOwner(tc.image, "org_ab12")
		if (err == nil) != tc.ok {
			t.Errorf("CheckOwner(%q) = %v, want ok=%v", tc.image, err, tc.ok)
		}
		if err != nil && !errors.Is(err, ErrForeignRepository) {
			t.Errorf("CheckOwner(%q) error %v is not ErrForeignRepository", tc.image, err)
		}
	}
}

func TestStaticIssuer(t *testing.T) {
	now := time.Unix(1000, 0)
	issuer := StaticIssuer{Layout: Layout{Registry: "127.0.0.1:5000", Prefix: "sema"}, Username: "u", Password: "p", TTL: 15 * time.Minute, Now: func() time.Time { return now }}
	cred, err := issuer.Issue(context.Background(), "org_ab12", "my-app")
	if err != nil {
		t.Fatal(err)
	}
	want := Credential{Registry: "127.0.0.1:5000", Repository: "sema/org_ab12/my-app", Username: "u", Password: "p", ExpiresAt: now.Add(15 * time.Minute)}
	if cred != want {
		t.Fatalf("credential = %+v, want %+v", cred, want)
	}
	if _, err := issuer.Issue(context.Background(), "org/../x", "my-app"); err == nil {
		t.Fatal("invalid org accepted")
	}
}

func TestNewStaticIssuerRefusesNonLoopbackRegistry(t *testing.T) {
	if _, err := NewStaticIssuer(Layout{Registry: ecrHost, Prefix: "sema"}, "u", "p"); err == nil {
		t.Fatal("a fixed credential was allowed for a non-loopback registry")
	}
	if _, err := NewStaticIssuer(Layout{Registry: "127.0.0.1:5000", Prefix: "sema"}, "u", "p"); err != nil {
		t.Fatal(err)
	}
}

type fakeSTS struct {
	input   *sts.AssumeRoleInput
	expires time.Time
	err     error
}

func (f *fakeSTS) AssumeRole(_ context.Context, in *sts.AssumeRoleInput, _ ...func(*sts.Options)) (*sts.AssumeRoleOutput, error) {
	f.input = in
	if f.err != nil {
		return nil, f.err
	}
	return &sts.AssumeRoleOutput{Credentials: &ststypes.Credentials{
		AccessKeyId: aws.String("ASIA_SESSION"), SecretAccessKey: aws.String("secret"), SessionToken: aws.String("token"),
		Expiration: aws.Time(f.expires),
	}}, nil
}

type fakeECRAdmin struct {
	created   []*ecr.CreateRepositoryInput
	lifecycle []*ecr.PutLifecyclePolicyInput
	deleted   []*ecr.DeleteRepositoryInput
	exists    bool
	missing   bool
}

func (f *fakeECRAdmin) DeleteRepository(_ context.Context, in *ecr.DeleteRepositoryInput, _ ...func(*ecr.Options)) (*ecr.DeleteRepositoryOutput, error) {
	f.deleted = append(f.deleted, in)
	if f.missing {
		return nil, &ecrtypes.RepositoryNotFoundException{Message: aws.String("gone")}
	}
	return &ecr.DeleteRepositoryOutput{}, nil
}

func (f *fakeECRAdmin) CreateRepository(_ context.Context, in *ecr.CreateRepositoryInput, _ ...func(*ecr.Options)) (*ecr.CreateRepositoryOutput, error) {
	f.created = append(f.created, in)
	if f.exists {
		return nil, &ecrtypes.RepositoryAlreadyExistsException{Message: aws.String("exists")}
	}
	return &ecr.CreateRepositoryOutput{}, nil
}

func (f *fakeECRAdmin) PutLifecyclePolicy(_ context.Context, in *ecr.PutLifecyclePolicyInput, _ ...func(*ecr.Options)) (*ecr.PutLifecyclePolicyOutput, error) {
	f.lifecycle = append(f.lifecycle, in)
	return &ecr.PutLifecyclePolicyOutput{}, nil
}

type fakeECRToken struct {
	creds   aws.Credentials
	expires time.Time
}

func (f *fakeECRToken) GetAuthorizationToken(ctx context.Context, _ *ecr.GetAuthorizationTokenInput, _ ...func(*ecr.Options)) (*ecr.GetAuthorizationTokenOutput, error) {
	token := base64.StdEncoding.EncodeToString([]byte("AWS:ecr-password"))
	return &ecr.GetAuthorizationTokenOutput{AuthorizationData: []ecrtypes.AuthorizationData{{
		AuthorizationToken: aws.String(token), ExpiresAt: aws.Time(f.expires), ProxyEndpoint: aws.String("https://" + ecrHost),
	}}}, nil
}

func newTestECRIssuer(t *testing.T, stsAPI *fakeSTS, admin *fakeECRAdmin, token *fakeECRToken) *ECRIssuer {
	t.Helper()
	issuer, err := NewECRIssuer(ECRConfig{
		Layout:      Layout{Registry: ecrHost, Prefix: "sema"},
		PushRoleARN: "arn:aws:iam::123456789012:role/sema-registry-push",
		STS:         stsAPI,
		Admin:       admin,
		TokenClient: func(creds aws.Credentials) ECRTokenAPI {
			token.creds = creds
			return token
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return issuer
}

func TestECRIssuerScopesTheSessionToOneRepository(t *testing.T) {
	now := time.Now()
	stsAPI := &fakeSTS{expires: now.Add(15 * time.Minute)}
	admin := &fakeECRAdmin{}
	token := &fakeECRToken{expires: now.Add(12 * time.Hour)}
	issuer := newTestECRIssuer(t, stsAPI, admin, token)
	cred, err := issuer.Issue(context.Background(), "org_ab12", "my-app")
	if err != nil {
		t.Fatal(err)
	}
	if cred.Registry != ecrHost || cred.Repository != "sema/org_ab12/my-app" || cred.Username != "AWS" || cred.Password != "ecr-password" {
		t.Fatalf("credential = %+v", cred)
	}
	// The reported expiry is the earlier of the session and the token.
	if !cred.ExpiresAt.Equal(stsAPI.expires) {
		t.Fatalf("expires = %v, want the session's %v", cred.ExpiresAt, stsAPI.expires)
	}
	if token.creds.AccessKeyID != "ASIA_SESSION" || token.creds.SessionToken != "token" {
		t.Fatal("the token was not requested with the scoped session")
	}
	in := stsAPI.input
	if aws.ToInt32(in.DurationSeconds) != 900 || aws.ToString(in.RoleArn) != "arn:aws:iam::123456789012:role/sema-registry-push" {
		t.Fatalf("assume role input = %+v", in)
	}
	if name := aws.ToString(in.RoleSessionName); len(name) > 64 || !strings.HasPrefix(name, "sema-push-") {
		t.Fatalf("session name %q", name)
	}
	var policy struct {
		Statement []struct {
			Effect   string
			Action   []string
			Resource []string
		}
	}
	if err := json.Unmarshal([]byte(aws.ToString(in.Policy)), &policy); err != nil {
		t.Fatalf("session policy is not JSON: %v", err)
	}
	repoARN := "arn:aws:ecr:eu-north-1:123456789012:repository/sema/org_ab12/my-app"
	var sawPush, sawLogin bool
	for _, st := range policy.Statement {
		if st.Effect != "Allow" {
			t.Fatalf("unexpected effect %q", st.Effect)
		}
		for _, action := range st.Action {
			switch action {
			case "ecr:GetAuthorizationToken":
				sawLogin = len(st.Resource) == 1 && st.Resource[0] == "*"
			case "ecr:BatchCheckLayerAvailability", "ecr:InitiateLayerUpload", "ecr:UploadLayerPart",
				"ecr:CompleteLayerUpload", "ecr:PutImage", "ecr:BatchGetImage", "ecr:GetDownloadUrlForLayer":
				if len(st.Resource) != 1 || st.Resource[0] != repoARN {
					t.Fatalf("push action %s not limited to %s: %v", action, repoARN, st.Resource)
				}
				sawPush = true
			default:
				t.Fatalf("session policy grants an unexpected action %q", action)
			}
		}
	}
	if !sawPush || !sawLogin {
		t.Fatal("session policy lacks push or login permissions")
	}
	if len(admin.created) != 1 {
		t.Fatalf("created %d repositories", len(admin.created))
	}
	create := admin.created[0]
	if aws.ToString(create.RepositoryName) != "sema/org_ab12/my-app" || create.ImageTagMutability != ecrtypes.ImageTagMutabilityImmutable {
		t.Fatalf("create input = %+v", create)
	}
	if len(admin.lifecycle) != 1 || !strings.Contains(aws.ToString(admin.lifecycle[0].LifecyclePolicyText), "untagged") {
		t.Fatal("new repository has no untagged-image lifecycle rule")
	}
}

func TestECRIssuerReusesAnExistingRepository(t *testing.T) {
	now := time.Now()
	admin := &fakeECRAdmin{exists: true}
	issuer := newTestECRIssuer(t, &fakeSTS{expires: now.Add(15 * time.Minute)}, admin, &fakeECRToken{expires: now.Add(12 * time.Hour)})
	if _, err := issuer.Issue(context.Background(), "org_ab12", "my-app"); err != nil {
		t.Fatal(err)
	}
	if len(admin.lifecycle) != 0 {
		t.Fatal("an existing repository's lifecycle policy was overwritten")
	}
}

func TestECRIssuerReportsAssumeRoleFailureWithoutCredential(t *testing.T) {
	issuer := newTestECRIssuer(t, &fakeSTS{err: errors.New("AccessDenied")}, &fakeECRAdmin{}, &fakeECRToken{})
	if _, err := issuer.Issue(context.Background(), "org_ab12", "my-app"); err == nil || !strings.Contains(err.Error(), "AccessDenied") {
		t.Fatalf("err = %v", err)
	}
}

func TestNewECRIssuerValidatesConfiguration(t *testing.T) {
	for _, registry := range []string{"127.0.0.1:5000", "ghcr.io", "123.dkr.ecr.eu-north-1.amazonaws.com.evil.example"} {
		_, err := NewECRIssuer(ECRConfig{Layout: Layout{Registry: registry, Prefix: "sema"}, PushRoleARN: "arn:aws:iam::1:role/x", STS: &fakeSTS{}, Admin: &fakeECRAdmin{}, TokenClient: func(aws.Credentials) ECRTokenAPI { return &fakeECRToken{} }})
		if err == nil {
			t.Errorf("registry %q accepted as ECR", registry)
		}
	}
}

func TestECRIssuerRemovesARetiredRepository(t *testing.T) {
	admin := &fakeECRAdmin{}
	issuer := newTestECRIssuer(t, &fakeSTS{}, admin, &fakeECRToken{})
	if err := issuer.RemoveRepository(context.Background(), "org_ab12", "my-app"); err != nil {
		t.Fatal(err)
	}
	if len(admin.deleted) != 1 || aws.ToString(admin.deleted[0].RepositoryName) != "sema/org_ab12/my-app" || !admin.deleted[0].Force {
		t.Fatalf("delete input = %+v", admin.deleted)
	}
	admin.missing = true
	if err := issuer.RemoveRepository(context.Background(), "org_ab12", "my-app"); err != nil {
		t.Fatalf("an already removed repository was an error: %v", err)
	}
	if err := issuer.RemoveRepository(context.Background(), "org/../x", "my-app"); err == nil {
		t.Fatal("an invalid org was accepted")
	}
}
