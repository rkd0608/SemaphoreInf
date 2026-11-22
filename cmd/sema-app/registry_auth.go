package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/google/go-containerregistry/pkg/authn"
)

// ecrSourceAuth returns a registry authenticator backed by the controller's EC2 instance
// role. The controller mirrors a revision's image from the platform ECR into a placement's
// registry (ADR-112); on a non-EC2 local run the Docker keychain is used as before.
func ecrSourceAuth() (authn.Authenticator, error) {
	region := os.Getenv("SEMA_WORKER_EC2_REGION")
	if region == "" {
		return nil, nil
	}
	credentials, _, err := awsCredentials("SEMA_WORKER_EC2")
	if err != nil {
		return nil, err
	}
	return newECRAuth(ecr.New(ecr.Options{Region: region, Credentials: credentials})), nil
}

// ecrTokenAPI is the one ECR call the authenticator needs; tests replace it.
type ecrTokenAPI interface {
	GetAuthorizationToken(context.Context, *ecr.GetAuthorizationTokenInput, ...func(*ecr.Options)) (*ecr.GetAuthorizationTokenOutput, error)
}

type ecrAuth struct {
	client  ecrTokenAPI
	now     func() time.Time
	mu      sync.Mutex
	cached  *authn.AuthConfig
	expires time.Time
}

func newECRAuth(client ecrTokenAPI) *ecrAuth {
	return &ecrAuth{client: client, now: time.Now}
}

// Authorization returns a cached ECR token until shortly before it expires.
func (a *ecrAuth) Authorization() (*authn.AuthConfig, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cached != nil && a.now().Before(a.expires.Add(-5*time.Minute)) {
		return a.cached, nil
	}
	out, err := a.client.GetAuthorizationToken(context.Background(), &ecr.GetAuthorizationTokenInput{})
	if err != nil {
		return nil, fmt.Errorf("ecr authorization: %w", err)
	}
	if len(out.AuthorizationData) == 0 || out.AuthorizationData[0].AuthorizationToken == nil {
		return nil, errors.New("ecr authorization: empty token")
	}
	raw, err := base64.StdEncoding.DecodeString(aws.ToString(out.AuthorizationData[0].AuthorizationToken))
	if err != nil {
		return nil, errors.New("ecr authorization: invalid token")
	}
	user, password, ok := strings.Cut(string(raw), ":")
	if !ok || user == "" || password == "" {
		return nil, errors.New("ecr authorization: invalid token")
	}
	a.cached = &authn.AuthConfig{Username: user, Password: password}
	if data := out.AuthorizationData[0]; data.ExpiresAt != nil {
		a.expires = *data.ExpiresAt
	} else {
		a.expires = a.now().Add(12 * time.Hour)
	}
	return a.cached, nil
}
