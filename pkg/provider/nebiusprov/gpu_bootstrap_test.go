package nebiusprov

import (
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

func TestGPUUserDataPinsRuntimeProfileBeforeEnrollment(t *testing.T) {
	p := fakeProfile()
	p.GPU = appspec.GPU{Type: "L40S", Count: 1}
	p.GPUProfilePath = "/opt/semaphore/gpu-profile.json"
	p.GPUProfileSHA256 = strings.Repeat("b", 64)
	l := &Launcher{profile: p, launchKey: fakeLaunchKey}
	script, err := l.UserData("cluster-a-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{p.GPUProfileSHA256, "--gpu-profile '" + p.GPUProfilePath + "'"} {
		if !strings.Contains(script, want) {
			t.Fatalf("GPU bootstrap lacks %q", want)
		}
	}
	if strings.Index(script, p.GPUProfileSHA256) > strings.Index(script, "exec") {
		t.Fatal("runtime profile must be verified before the agent starts")
	}
	p.GPUProfileSHA256 = ""
	if p.Validate() == nil {
		t.Fatal("GPU profile without runtime pin admitted")
	}
	p = fakeProfile()
	p.GPUProfilePath = "/opt/semaphore/gpu-profile.json"
	p.GPUProfileSHA256 = strings.Repeat("b", 64)
	if p.Validate() == nil {
		t.Fatal("CPU profile with GPU runtime pin admitted")
	}
}
