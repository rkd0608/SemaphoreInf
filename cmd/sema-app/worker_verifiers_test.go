package main

import (
	"testing"

	"github.com/semaphoreinf/platform/pkg/appapi"
)

func TestLocalWorkerIdentityOnlyOnALoopbackStack(t *testing.T) {
	env := func(values map[string]string) func(string) string {
		return func(name string) string { return values[name] }
	}
	local := map[string]string{"SEMA_WORKER_LOCAL_IDENTITY": "1", "SEMA_ARTIFACT_S3_ENDPOINT": "http://127.0.0.1:9100"}
	// Local workers are unprofiled, so the API verifies them directly, not through the
	// profile-keyed registry that EC2 uses.
	got, err := workerVerifiers("127.0.0.1:8080", env(local))
	if err != nil || got != (appapi.LocalWorkerIdentity{}) {
		t.Fatalf("loopback stack: %v %v", got, err)
	}
	if got, err := workerVerifiers("127.0.0.1:8080", env(nil)); err != nil || got != nil {
		t.Fatalf("no worker identity configured: %v %v", got, err)
	}
	both := map[string]string{
		"SEMA_WORKER_LOCAL_IDENTITY": "1", "SEMA_ARTIFACT_S3_ENDPOINT": "http://127.0.0.1:9100",
		"SEMA_WORKER_EC2_REGION": "us-east-1",
	}
	if got, err := workerVerifiers("127.0.0.1:8080", env(both)); err == nil {
		t.Fatalf("EC2 and local worker identities enabled together: %v", got)
	}
	for name, tc := range map[string]struct {
		listen string
		env    map[string]string
	}{
		"public listen":   {"0.0.0.0:8080", local},
		"private listen":  {"10.0.0.5:8080", local},
		"remote storage":  {"127.0.0.1:8080", map[string]string{"SEMA_WORKER_LOCAL_IDENTITY": "1", "SEMA_ARTIFACT_S3_ENDPOINT": "https://s3.us-east-1.amazonaws.com"}},
		"unknown setting": {"127.0.0.1:8080", map[string]string{"SEMA_WORKER_LOCAL_IDENTITY": "yes", "SEMA_ARTIFACT_S3_ENDPOINT": "http://127.0.0.1:9100"}},
	} {
		if got, err := workerVerifiers(tc.listen, env(tc.env)); err == nil {
			t.Errorf("%s: local worker identity enabled: %v", name, got)
		}
	}
}
