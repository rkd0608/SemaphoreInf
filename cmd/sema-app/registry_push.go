package main

import (
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/semaphoreinf/platform/pkg/appregistry"
)

// registryPushConfig reads the platform-registry settings for `sema-app api` (ADR-118):
//
//	SEMA_PLATFORM_REGISTRY         registry host; unset turns the feature off
//	SEMA_PLATFORM_REGISTRY_PREFIX  repository prefix (default sema)
//	SEMA_REGISTRY_PUSH_ROLE_ARN    ECR: the push role the API assumes per credential
//	SEMA_REGISTRY_CREDENTIALS      ECR: keys or instance-role, as for other AWS roles
//	SEMA_PLATFORM_REGISTRY_USERNAME / _PASSWORD   local stack only: a loopback registry's login
//
// It returns a nil issuer when the feature is off.
func registryPushConfig(getenv func(string) string) (appregistry.Issuer, appregistry.Layout, error) {
	host := getenv("SEMA_PLATFORM_REGISTRY")
	if host == "" {
		return nil, appregistry.Layout{}, nil
	}
	layout := appregistry.Layout{Registry: host, Prefix: getenv("SEMA_PLATFORM_REGISTRY_PREFIX")}
	if layout.Prefix == "" {
		layout.Prefix = "sema"
	}
	role := getenv("SEMA_REGISTRY_PUSH_ROLE_ARN")
	user, password := getenv("SEMA_PLATFORM_REGISTRY_USERNAME"), getenv("SEMA_PLATFORM_REGISTRY_PASSWORD")
	switch {
	case role != "" && (user != "" || password != ""):
		return nil, layout, errors.New("set either SEMA_REGISTRY_PUSH_ROLE_ARN (ECR) or the local registry login, not both")
	case role != "":
		region, err := appregistry.RegionOf(host)
		if err != nil {
			return nil, layout, fmt.Errorf("SEMA_PLATFORM_REGISTRY: %w", err)
		}
		credentials, _, err := awsCredentials("SEMA_REGISTRY")
		if err != nil {
			return nil, layout, err
		}
		admin := ecr.New(ecr.Options{Region: region, Credentials: credentials})
		issuer, err := appregistry.NewECRIssuer(appregistry.ECRConfig{
			Layout:      layout,
			PushRoleARN: role,
			STS:         sts.New(sts.Options{Region: region, Credentials: credentials}),
			Admin:       admin,
			TokenClient: appregistry.DefaultTokenClient(region),
			Usage:       admin,
		})
		return issuer, layout, err
	case user != "" || password != "":
		issuer, err := appregistry.NewStaticIssuer(layout, user, password)
		return issuer, layout, err
	}
	return nil, layout, errors.New("SEMA_PLATFORM_REGISTRY needs SEMA_REGISTRY_PUSH_ROLE_ARN (ECR) or, for a local registry, SEMA_PLATFORM_REGISTRY_USERNAME and _PASSWORD")
}
