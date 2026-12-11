package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/provider/dockerprov"
)

const nebiusCatalogConfig = `{
	"project":"project-e00fixture","region":"eu-north1","subnet":"vpcsubnet-e00fixture",
	"security_group":"vpcsecuritygroup-e00gw","platform":"cpu-d3","preset":"2vcpu-8gb",
	"image_id":"computeimage-e00worker","disk_gib":40,"gpu":{"type":"","count":0},
	"billing":{"increment_seconds":60,"minimum_seconds":60},
	"control_url":"https://api.example.test","agent_path":"/opt/semaphore/sema-app",
	"agent_sha256":"` + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" + `",
	"app_port":18080,"ingress_port":18443,"ice_udp_port":18500
}`

func TestNebiusIsACatalogEntryNotAFlag(t *testing.T) {
	adapters := controllerProviderAdapters(dockerprov.Config{}, nil)
	if adapters["nebius"].Legacy != nil {
		t.Fatal("nebius selectable without a catalog entry")
	}
	path := filepath.Join(t.TempDir(), "providers.json")
	write := func(config string) {
		t.Helper()
		entry := `{"name":"nebius-cpu","provider":"nebius","pricing":{"instance_micros_per_hour":60000},"config":` + config + `}`
		if err := os.WriteFile(path, []byte(`{"profiles":[`+entry+`]}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(nebiusCatalogConfig)
	factory, price, err := readProviderCatalog(path, "nebius-cpu", "", adapters)
	if err != nil || factory == nil || price.InstanceMicrosPerHour != 60000 {
		t.Fatalf("nebius catalog entry: %+v %v", price, err)
	}
	// Credentials are checked when the controller connects, never written to the catalog.
	t.Setenv("SEMA_NEBIUS_LAUNCH_KEY", "")
	if _, err := factory(); err == nil || !strings.Contains(err.Error(), "SEMA_NEBIUS_LAUNCH_KEY") {
		t.Fatalf("connected without a launch key: %v", err)
	}
	t.Setenv("SEMA_NEBIUS_LAUNCH_KEY", strings.Repeat("ab", 32))
	t.Setenv("SEMA_NEBIUS_SERVICE_ACCOUNT_FILE", "")
	if _, err := factory(); err == nil || !strings.Contains(err.Error(), "SEMA_NEBIUS_SERVICE_ACCOUNT_FILE") {
		t.Fatalf("connected without a service account: %v", err)
	}
	for name, config := range map[string]string{
		"unknown field": strings.Replace(nebiusCatalogConfig, `"disk_gib":40`, `"disk_gib":40,"token":"x"`, 1),
		"http control":  strings.Replace(nebiusCatalogConfig, "https://api", "http://api", 1),
		"no image":      strings.Replace(nebiusCatalogConfig, `"computeimage-e00worker"`, `""`, 1),
	} {
		write(config)
		if _, _, err := readProviderCatalog(path, "nebius-cpu", "", adapters); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestNebiusLaunchKeyAndVerifierConfiguration(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for _, bad := range []string{"", "zz", strings.Repeat("ab", 16)} {
		if _, err := nebiusLaunchKey(env(map[string]string{"SEMA_NEBIUS_LAUNCH_KEY": bad})); err == nil {
			t.Errorf("launch key %q accepted", bad)
		}
	}
	if key, err := nebiusLaunchKey(env(map[string]string{"SEMA_NEBIUS_LAUNCH_KEY": strings.Repeat("ab", 32)})); err != nil || len(key) != 32 {
		t.Fatalf("valid key: %v", err)
	}
	profile := filepath.Join(t.TempDir(), "nebius.json")
	if err := os.WriteFile(profile, []byte(nebiusCatalogConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	// The API refuses to start half-configured, and never with the local fixture verifier.
	if _, err := workerVerifiers("127.0.0.1:8080", env(map[string]string{"SEMA_WORKER_NEBIUS_PROFILE_FILE": profile})); err == nil {
		t.Fatal("nebius verifier without a launch key")
	}
	if _, err := workerVerifiers("127.0.0.1:8080", env(map[string]string{
		"SEMA_WORKER_NEBIUS_PROFILE_FILE": profile, "SEMA_WORKER_LOCAL_IDENTITY": "1",
	})); err == nil {
		t.Fatal("local fixture verifier combined with nebius")
	}
	if _, err := workerVerifiers("127.0.0.1:8080", env(map[string]string{
		"SEMA_WORKER_NEBIUS_PROFILE_FILE": profile, "SEMA_NEBIUS_LAUNCH_KEY": strings.Repeat("ab", 32),
	})); err == nil {
		t.Fatal("nebius verifier without a service account")
	}
}

func TestNebiusWorkerProverNeedsItsCredentialFile(t *testing.T) {
	t.Setenv("SEMA_NEBIUS_LAUNCH_CREDENTIAL_FILE", "")
	if _, err := workerIdentityProver("nebius", "", "https://api.example.test"); err == nil {
		t.Fatal("nebius prover without a credential file")
	}
	if _, err := workerIdentityProver("nebius", "computeinstance-x", "https://api.example.test"); err == nil {
		t.Fatal("nebius prover accepted --provider-ref")
	}
	t.Setenv("SEMA_NEBIUS_LAUNCH_CREDENTIAL_FILE", "/run/semaphore/launch-credential")
	if _, err := workerIdentityProver("nebius", "", "https://api.example.test"); err != nil {
		t.Fatal(err)
	}
}
