package ec2prov

import (
	"github.com/semaphoreinf/platform/pkg/appspec"
	"strings"
	"testing"
)

func TestGPUWorkerRequiresAndVerifiesRuntimeProfile(t *testing.T) {
	p := launchProfile()
	p.GPU = appspec.GPU{Type: "H100", Count: 1}
	if p.Validate() == nil {
		t.Fatal("GPU without runtime pins accepted")
	}
	p.GPUProfilePath = "/opt/semaphore/gpu/h100.json"
	p.GPUProfileSHA256 = strings.Repeat("b", 64)
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	l := &Launcher{profile: p}
	script, err := l.UserData("cluster-a-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script, "echo '"+p.GPUProfileSHA256+"  "+p.GPUProfilePath+"' | sha256sum -c -") || !strings.Contains(script, "--gpu-profile '"+p.GPUProfilePath+"'") {
		t.Fatal("GPU preflight pins not passed")
	}
	p.GPUProfilePath = "/tmp/../evil"
	if p.Validate() == nil {
		t.Fatal("unsafe path accepted")
	}
}
