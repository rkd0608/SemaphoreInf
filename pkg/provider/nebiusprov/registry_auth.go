package nebiusprov

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/nebius/gosdk/auth"
)

// TokenSource mints the service account's IAM bearer tokens (gosdk.SDK.BearerToken).
type TokenSource interface {
	BearerToken(ctx context.Context) (auth.BearerToken, error)
}

// registryTokenTimeout bounds one token mint.
const registryTokenTimeout = 30 * time.Second

// RegistryTokenAuth authenticates to Nebius Container Registry as the controller's service
// account: username "iam" and a freshly minted IAM token as the password, as Nebius documents
// for short-lived access. No static registry key is needed or stored.
type RegistryTokenAuth struct {
	Source TokenSource
}

var _ authn.Authenticator = RegistryTokenAuth{}

// Authorization mints a token for each registry session.
func (a RegistryTokenAuth) Authorization() (*authn.AuthConfig, error) {
	if a.Source == nil {
		return nil, errors.New("nebius registry auth has no token source")
	}
	ctx, cancel := context.WithTimeout(context.Background(), registryTokenTimeout)
	defer cancel()
	token, err := a.Source.BearerToken(ctx)
	if err != nil {
		return nil, fmt.Errorf("nebius registry token: %w", err)
	}
	if token.Token == "" {
		return nil, errors.New("nebius registry token is empty")
	}
	return &authn.AuthConfig{Username: "iam", Password: token.Token}, nil
}
