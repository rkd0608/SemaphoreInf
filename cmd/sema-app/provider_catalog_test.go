package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/provider/dockerprov"
)

func TestControllerProviderCatalog(t *testing.T) {
	profile := `{
		"name":"staging-cpu",
		"provider":"ec2",
		"pricing":{"instance_micros_per_hour":75000},
		"config":{
			"region":"us-east-1","availability_zone":"us-east-1a","account":"012345678901",
			"image":"ami-0abc","instance_type":"t3.small","subnet":"subnet-private","vpc":"vpc-1",
			"instance_profile":"arn:aws:iam::012345678901:instance-profile/worker","security_group":"sg-worker",
			"control_url":"https://api.example.test","agent_path":"/opt/semaphore/sema-app",
			"agent_sha256":"` + strings.Repeat("a", 64) + `","app_port":18080,"ingress_port":18443,
			"gpu":{"type":"","count":0},
			"billing":{"increment_seconds":1,"minimum_seconds":60}
		}
	}`
	adapters := controllerProviderAdapters(dockerprov.Config{}, nil)
	path := filepath.Join(t.TempDir(), "providers.json")
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(`{"profiles":[`+content+`]}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(profile + "," + strings.Replace(profile, "staging-cpu", "another", 1))
	factory, price, err := readProviderCatalog(path, "staging-cpu", "", adapters)
	if err != nil || price.InstanceMicrosPerHour != 75000 || factory == nil {
		t.Fatalf("valid catalog refused: price=%+v err=%v", price, err)
	}
	t.Setenv("SEMA_EC2_LAUNCHER_CREDENTIALS", "instance-role")
	launcher, err := factory()
	if err != nil {
		t.Fatal(err)
	}
	_, placement := launcher.(appdir.ProfiledProvider).LaunchProfile()
	if placement != "012345678901/us-east-1/subnet-private" {
		t.Fatalf("wrong selected placement: %q", placement)
	}
	if got := launcher.(appdir.PreparedRevisionProvider).PreparedWorkerCapabilities().Billing; got.IncrementSeconds != 1 || got.MinimumSeconds != 60 {
		t.Fatalf("wrong declared billing: %+v", got)
	}
	for name, content := range map[string]string{
		"duplicate name":       profile + "," + profile,
		"unknown provider":     strings.Replace(profile, `"ec2"`, `"unknown"`, 1),
		"negative price":       strings.Replace(profile, "75000", "-1", 1),
		"invalid billing":      strings.Replace(profile, `"increment_seconds":1`, `"increment_seconds":0`, 1),
		"bad zone":             strings.Replace(profile, "us-east-1a", "us-west-2a", 1),
		"credential field":     strings.Replace(profile, `"app_port":18080`, `"secret_key":"fixture","app_port":18080`, 1),
		"mismatched GPU shape": strings.Replace(profile, `"count":0`, `"count":1`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			write(content)
			if _, _, err := readProviderCatalog(path, "staging-cpu", "", adapters); err == nil {
				t.Fatal("invalid catalog accepted")
			}
		})
	}
	write(profile)
	if _, _, err := readProviderCatalog(path, "absent", "", adapters); err == nil {
		t.Fatal("missing selected profile accepted")
	}
	if _, _, err := readProviderCatalog(path, "staging-cpu", "exec", adapters); err == nil {
		t.Fatal("conflicting legacy provider accepted")
	}
}
