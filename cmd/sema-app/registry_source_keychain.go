package main

import (
	"regexp"

	"github.com/google/go-containerregistry/pkg/authn"
)

// ecrRegistryHost matches a private ECR registry host, e.g. 123456789012.dkr.ecr.eu-north-1.amazonaws.com.
var ecrRegistryHost = regexp.MustCompile(`^[0-9]{12}\.dkr\.ecr(-fips)?\.[a-z0-9-]+\.amazonaws\.com(\.cn)?$`)

// sourceKeychain gives the controller's ECR login only to ECR registries. Any other source
// (a public image such as docker.io/vllm/vllm-openai) uses the fallback keychain, anonymous
// when there is none: sending an ECR token to Docker Hub fails as a malformed credential.
type sourceKeychain struct {
	ecr      authn.Authenticator
	fallback authn.Keychain
}

func (k sourceKeychain) Resolve(target authn.Resource) (authn.Authenticator, error) {
	if k.ecr != nil && ecrRegistryHost.MatchString(target.RegistryStr()) {
		return k.ecr, nil
	}
	if k.fallback != nil {
		return k.fallback.Resolve(target)
	}
	return authn.Anonymous, nil
}
