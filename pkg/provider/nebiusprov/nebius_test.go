package nebiusprov

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	compute "github.com/nebius/gosdk/proto/nebius/compute/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func TestProfileValidation(t *testing.T) {
	if err := fakeProfile().Validate(); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*Profile){
		"no project":        func(p *Profile) { p.Project = "" },
		"bad region":        func(p *Profile) { p.Region = "EU" },
		"no security group": func(p *Profile) { p.SecurityGroup = "" },
		"no image":          func(p *Profile) { p.ImageID = "" },
		"tiny disk":         func(p *Profile) { p.DiskGiB = 5 },
		"http control":      func(p *Profile) { p.ControlURL = "http://api.example.test" },
		"quoted control":    func(p *Profile) { p.ControlURL = "https://api.example.test/'x" },
		"short digest":      func(p *Profile) { p.AgentSHA256 = "abc" },
		"low port":          func(p *Profile) { p.IngressPort = 80 },
		"same ports":        func(p *Profile) { p.ICEUDPPort = p.IngressPort },
		"gpu without type":  func(p *Profile) { p.GPU = appspec.GPU{Count: 1} },
		"bad serving check": func(p *Profile) { p.ServingCheck = "remote" },
		"quoted serving":    func(p *Profile) { p.ServingCheck = "local' x" },
	} {
		p := fakeProfile()
		edit(&p)
		if p.Validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestUserDataCarriesOnlyThisAllocationsCredential(t *testing.T) {
	f := newNebiusFake(t)
	script, err := f.launcher.UserData("cluster-a-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	cred := LaunchCredential(fakeLaunchKey, "cluster-a-0123456789abcdef")
	for _, want := range []string{
		"sha256sum -c", cred, "--identity nebius", "--advertise-host verified", "--listen-host 0.0.0.0",
		"--ingress-port 18443", "--ice-udp-port 18500", "SEMA_API_URL='https://api.example.test'",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("boot script lacks %q", want)
		}
	}
	if strings.Contains(script, string(fakeLaunchKey)) || strings.Contains(script, LaunchCredential(fakeLaunchKey, "other")) {
		t.Fatal("boot script carries the launch key or another allocation's credential")
	}
	if _, err := f.launcher.UserData("Bad;id"); err == nil {
		t.Fatal("unsafe allocation ID accepted")
	}
}

// TestUserDataServingCheck: the profile's serving check reaches the worker's command line, and a
// profile without one renders no flag, so the worker keeps its own default (ADR-117 rollout).
func TestUserDataServingCheck(t *testing.T) {
	const allocation = "cluster-a-0123456789abcdef"
	scripts := map[appdir.ServingCheck]string{}
	for _, tc := range []struct {
		check appdir.ServingCheck
		want  string
	}{
		{"", ""},
		{appdir.ServingCheckDirectory, " --serving-check directory\n"},
		{appdir.ServingCheckLocal, " --serving-check local\n"},
	} {
		profile := fakeProfile()
		profile.ServingCheck = tc.check
		if err := profile.Validate(); err != nil {
			t.Fatalf("%q: %v", tc.check, err)
		}
		script, err := (&Launcher{profile: profile, launchKey: fakeLaunchKey}).UserData(allocation)
		if err != nil {
			t.Fatalf("%q: %v", tc.check, err)
		}
		if tc.want == "" && strings.Contains(script, "--serving-check") {
			t.Errorf("unset serving check rendered a flag")
		}
		if tc.want != "" && !strings.Contains(script, tc.want) {
			t.Errorf("%q: boot script lacks %q", tc.check, tc.want)
		}
		scripts[tc.check] = script
	}
	// The flag is the only difference, so a profile without it renders the pre-ADR-117 script.
	if got := strings.Replace(scripts[appdir.ServingCheckLocal], " --serving-check local", "", 1); got != scripts[""] {
		t.Error("an unset serving check changed the boot script beyond the flag")
	}
	bad := fakeProfile()
	bad.ServingCheck = "remote"
	if _, err := (&Launcher{profile: bad, launchKey: fakeLaunchKey}).UserData(allocation); err == nil {
		t.Fatal("invalid serving check rendered")
	}
}

func TestVerifierRefusesAMismatchedVM(t *testing.T) {
	id := newNebiusIdentity(t)
	proof := id.Prove(id.q)
	for name, edit := range map[string]func(*compute.Instance){
		"stopped":        func(i *compute.Instance) { i.Status.State = compute.InstanceStatus_STOPPED },
		"another preset": func(i *compute.Instance) { i.Spec.Resources.Size = &compute.ResourcesSpec_Preset{Preset: "8vcpu-32gb"} },
		"open group":     func(i *compute.Instance) { i.Spec.NetworkInterfaces[0].SecurityGroups[0].Id = "vpcsecuritygroup-open" },
		"extra group": func(i *compute.Instance) {
			i.Spec.NetworkInterfaces[0].SecurityGroups = append(i.Spec.NetworkInterfaces[0].SecurityGroups, &compute.SecurityGroup{Id: "vpcsecuritygroup-x"})
		},
		"no public IP":    func(i *compute.Instance) { i.Status.NetworkInterfaces[0].PublicIpAddress = nil },
		"renamed":         func(i *compute.Instance) { i.Metadata.Name = "someone-else" },
		"another project": func(i *compute.Instance) { i.Metadata.ParentId = "project-e00other" },
	} {
		id.f.mu.Lock()
		saved := id.f.insts[id.q.ProviderRef]
		changed := cloneInstance(saved)
		edit(changed)
		id.f.insts[id.q.ProviderRef] = changed
		id.f.mu.Unlock()
		if r, err := id.verifier.VerifyWorker(t.Context(), id.q, proof); err == nil {
			t.Errorf("%s VM accepted: %+v", name, r)
		}
		id.f.mu.Lock()
		id.f.insts[id.q.ProviderRef] = saved
		id.f.mu.Unlock()
	}
	expired := id.q
	expired.ExpiresAt = time.Now().Add(-time.Second)
	if _, err := id.verifier.VerifyWorker(t.Context(), expired, id.Prove(expired)); err == nil {
		t.Fatal("expired challenge accepted")
	}
	other := id.q
	other.ProfileID = "nebius:another"
	if _, err := id.verifier.VerifyWorker(t.Context(), other, id.Prove(other)); err == nil {
		t.Fatal("another profile's allocation accepted")
	}
}

func cloneInstance(i *compute.Instance) *compute.Instance {
	return protoClone(i)
}

func TestWorkerIdentityReadsItsVMAndProvesOnlyItsOwnChallenges(t *testing.T) {
	cred := LaunchCredential(fakeLaunchKey, "alloc-1")
	file := t.TempDir() + "/launch-credential"
	if err := os.WriteFile(file, []byte(cred), 0o600); err != nil {
		t.Fatal(err)
	}
	imds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Metadata") != "true" || r.Method != http.MethodGet || r.URL.Path != "/v1/instance-data/id" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte("computeinstance-e00self\n"))
	}))
	defer imds.Close()
	w, err := NewInstanceIdentity(file)
	if err != nil {
		t.Fatal(err)
	}
	w.metadata = imds.URL + "/v1/instance-data/id"
	ctx := context.Background()
	if ref, err := w.Ref(ctx); err != nil || ref != "computeinstance-e00self" {
		t.Fatalf("ref %q %v", ref, err)
	}
	q := appdir.WorkerChallenge{Allocation: "alloc-1", ProviderRef: "computeinstance-e00self", Nonce: "n"}
	proof, err := w.Prove(ctx, q)
	if err != nil || proof != ProveChallenge(cred, q) {
		t.Fatalf("proof %q %v", proof, err)
	}
	q.ProviderRef = "computeinstance-e00other"
	if _, err := w.Prove(ctx, q); err == nil {
		t.Fatal("proved a challenge for another VM")
	}
	if _, err := NewInstanceIdentity(""); err == nil {
		t.Fatal("no credential file accepted")
	}
}

func TestCreateRefusalLogsProviderCauseAndKeepsCategory(t *testing.T) {
	f := newNebiusFake(t)
	req := preparedRequest(t)
	cause := "disk size below image minimum"
	f.mu.Lock()
	f.refused[createKey(req.AllocationID)] = status.Error(codes.InvalidArgument, cause)
	f.mu.Unlock()
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	defer slog.SetDefault(previous)
	_, err := f.launcher.CreatePreparedRevision(t.Context(), req)
	if !errors.Is(err, appdir.ProviderInvalidProfile) {
		t.Fatalf("refusal lost its classification: %v", err)
	}
	if !strings.Contains(logs.String(), cause) || !strings.Contains(logs.String(), req.AllocationID) {
		t.Fatalf("provider cause or allocation missing: %s", logs.String())
	}
}

func TestCreatePermissionDeniedIsDistinctFromCapacityAndAmbiguity(t *testing.T) {
	f := newNebiusFake(t)
	req := preparedRequest(t)
	f.mu.Lock()
	f.refused[createKey(req.AllocationID)] = status.Error(codes.PermissionDenied, "permission denied")
	f.mu.Unlock()
	_, err := f.launcher.CreatePreparedRevision(t.Context(), req)
	if !errors.Is(err, appdir.ErrNotCreated) || appdir.ClassifyProviderCreate(err) != appdir.ProviderCreatePermissionDenied {
		t.Fatalf("permission denial must be a definite, identifiable refusal: %v", err)
	}
}

func TestPreparedArtifactPresenceMatchesSpec(t *testing.T) {
	f := newNebiusFake(t)
	l := f.launcher
	req := preparedRequest(t)
	req.ArtifactSHA256 = "unexpected"
	if _, err := l.CreatePreparedRevision(t.Context(), req); !errors.Is(err, appdir.ProviderInvalidProfile) {
		t.Fatalf("invented manifest: %v", err)
	}
	spec, err := appspec.Parse(req.Spec)
	if err != nil {
		t.Fatal(err)
	}
	spec.Artifacts = &appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{{Path: "weights", Size: 1, SHA256: "sha256:" + strings.Repeat("ab", 32)}}}
	req.Spec, err = json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	req.ArtifactSHA256 = ""
	if _, err := l.CreatePreparedRevision(t.Context(), req); !errors.Is(err, appdir.ProviderInvalidProfile) {
		t.Fatalf("missing required manifest: %v", err)
	}
	if f.creates != 0 {
		t.Fatal("invalid artifact binding reached provider create")
	}
	req.ArtifactSHA256, err = spec.Artifacts.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.CreatePreparedRevision(t.Context(), req); err != nil {
		t.Fatalf("artifact-backed revision refused: %v", err)
	}
}

// TestUserDataDownloadsPinnedAgent: a profile with agent_url fetches the release at boot and
// verifies it against agent_sha256 before running it; without one the baked binary runs.
func TestUserDataDownloadsPinnedAgent(t *testing.T) {
	f := newNebiusFake(t)
	baked, err := f.launcher.UserData("cluster-a-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(baked, "curl") || !strings.Contains(baked, "agent='"+fakeProfile().AgentPath+"'") {
		t.Fatal("a profile without agent_url must run the baked agent")
	}
	p := fakeProfile()
	p.AgentURL = "https://get.example.test/agent/sema-linux-amd64"
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	f.launcher.profile = p
	script, err := f.launcher.UserData("cluster-a-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	download := strings.Index(script, "curl -fsS")
	verify := strings.Index(script, "'"+p.AgentSHA256+"  '\"$agent.download\" | sha256sum -c -")
	run := strings.Index(script, `exec "$agent" prepared-worker`)
	if download < 0 || verify < download || run < verify {
		t.Fatalf("agent must be downloaded, then verified, then run:\n%s", script)
	}
	for name, raw := range map[string]string{
		"http":     "http://get.example.test/agent",
		"quoted":   "https://get.example.test/a'gent",
		"query":    "https://get.example.test/agent?x=1",
		"userinfo": "https://u:p@get.example.test/agent",
	} {
		bad := fakeProfile()
		bad.AgentURL = raw
		if bad.Validate() == nil {
			t.Errorf("%s agent_url accepted", name)
		}
	}
}

// Plan 38 M5: a Nebius preset names its GPU count (8gpu-128vcpu-1600gb). The profile must
// declare the same count, a CPU profile cannot take a GPU preset, and a reviewed GPU quota
// is spent in GPUs, so one worker uses exactly gpu.count units.
func TestProfilePresetMatchesItsGPUCount(t *testing.T) {
	gpu := func(count int, preset string, units uint64) Profile {
		p := fakeProfile()
		p.Platform, p.Preset = "gpu-h100-sxm", preset
		p.GPU = appspec.GPU{Type: "H100", Count: count}
		p.GPUProfilePath, p.GPUProfileSHA256 = "/opt/semaphore/gpu-profile.json", strings.Repeat("c", 64)
		p.Supply = SupplyConfig{Tenant: "tenant-e00fixture", Quotas: []QuotaRequirement{{Name: "compute.instance.gpu.h100", Units: units}}}
		return p
	}
	for _, ok := range []Profile{gpu(8, "8gpu-128vcpu-1600gb", 8), gpu(1, "1gpu-16vcpu-200gb", 1)} {
		if err := ok.Validate(); err != nil {
			t.Fatal(ok.Preset, err)
		}
	}
	cpuOnGPU := fakeProfile()
	cpuOnGPU.Preset = "8gpu-128vcpu-1600gb"
	for name, bad := range map[string]Profile{
		"preset larger than the declared set":  gpu(1, "8gpu-128vcpu-1600gb", 1),
		"preset smaller than the declared set": gpu(8, "1gpu-16vcpu-200gb", 8),
		"GPU profile on a CPU preset":          gpu(8, "128vcpu-1600gb", 8),
		"CPU profile on a GPU preset":          cpuOnGPU,
		"GPU quota counts machines not GPUs":   gpu(8, "8gpu-128vcpu-1600gb", 1),
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
