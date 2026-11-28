package main

import (
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appregistry"
)

func TestRegistryPushConfig(t *testing.T) {
	env := func(values map[string]string) func(string) string {
		return func(key string) string { return values[key] }
	}
	if issuer, _, err := registryPushConfig(env(nil)); issuer != nil || err != nil {
		t.Fatalf("unset: issuer=%v err=%v", issuer, err)
	}
	issuer, layout, err := registryPushConfig(env(map[string]string{
		"SEMA_PLATFORM_REGISTRY": "127.0.0.1:5000", "SEMA_PLATFORM_REGISTRY_USERNAME": "u", "SEMA_PLATFORM_REGISTRY_PASSWORD": "p",
	}))
	if err != nil || layout.Prefix != "sema" {
		t.Fatalf("local: layout=%+v err=%v", layout, err)
	}
	if _, ok := issuer.(*appregistry.StaticIssuer); !ok {
		t.Fatalf("local issuer = %T", issuer)
	}
	// awsCredentials reads the process environment, as the API does at startup.
	t.Setenv("SEMA_REGISTRY_ACCESS_KEY", "AKIA_TEST")
	t.Setenv("SEMA_REGISTRY_SECRET_KEY", "secret")
	issuer, _, err = registryPushConfig(env(map[string]string{
		"SEMA_PLATFORM_REGISTRY": "123456789012.dkr.ecr.eu-north-1.amazonaws.com", "SEMA_REGISTRY_PUSH_ROLE_ARN": "arn:aws:iam::123456789012:role/push",
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SEMA_REGISTRY_ACCESS_KEY", "")
	t.Setenv("SEMA_REGISTRY_SECRET_KEY", "")
	if _, ok := issuer.(*appregistry.ECRIssuer); !ok {
		t.Fatalf("ECR issuer = %T", issuer)
	}
	for name, values := range map[string]map[string]string{
		"no issuer":              {"SEMA_PLATFORM_REGISTRY": "127.0.0.1:5000"},
		"both issuers":           {"SEMA_PLATFORM_REGISTRY": "127.0.0.1:5000", "SEMA_REGISTRY_PUSH_ROLE_ARN": "arn:aws:iam::1:role/x", "SEMA_PLATFORM_REGISTRY_USERNAME": "u"},
		"static login off-host":  {"SEMA_PLATFORM_REGISTRY": "registry.example.com", "SEMA_PLATFORM_REGISTRY_USERNAME": "u", "SEMA_PLATFORM_REGISTRY_PASSWORD": "p"},
		"ECR role, non-ECR host": {"SEMA_PLATFORM_REGISTRY": "registry.example.com", "SEMA_REGISTRY_PUSH_ROLE_ARN": "arn:aws:iam::1:role/x"},
		"ECR role, no AWS creds": {"SEMA_PLATFORM_REGISTRY": "123456789012.dkr.ecr.eu-north-1.amazonaws.com", "SEMA_REGISTRY_PUSH_ROLE_ARN": "arn:aws:iam::1:role/x"},
	} {
		if _, _, err := registryPushConfig(env(values)); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "AKIA") {
			t.Errorf("%s: error leaks a credential: %v", name, err)
		}
	}
}
