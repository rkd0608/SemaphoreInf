package ec2prov

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

const (
	launcherKey    = "AKIDLAUNCHERFIXTURE"
	launcherSecret = "launcher-secret-fixture-value"
	launcherToken  = "launcher-session-fixture-value"
)

func launchProfile() LaunchProfile {
	return LaunchProfile{
		Profile: Profile{
			Region: "us-east-1", Account: "012345678901", Image: "ami-0abc", InstanceType: "t3.small",
			Subnet: "subnet-private", VPC: "vpc-1", InstanceProfile: "arn:aws:iam::012345678901:instance-profile/worker", SecurityGroup: "sg-worker",
		},
		ControlURL: "https://api.example.test", AgentPath: "/opt/semaphore/sema-app",
		AgentSHA256: strings.Repeat("a", 64), AppPort: 18080, IngressPort: 18443,
	}
}

type ec2Stub struct {
	requests []url.Values
	headers  []http.Header
	reply    func(url.Values) (int, string, error)
}

func (s *ec2Stub) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.String() != "https://ec2.us-east-1.amazonaws.com/" || r.Method != http.MethodPost {
		return nil, errors.New("unapproved EC2 endpoint")
	}
	raw, _ := io.ReadAll(r.Body)
	form, _ := url.ParseQuery(string(raw))
	s.requests, s.headers = append(s.requests, form), append(s.headers, r.Header.Clone())
	code, body, err := s.reply(form)
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func newStubLauncher(t *testing.T, reply func(url.Values) (int, string, error)) (*Launcher, *ec2Stub) {
	t.Helper()
	l, err := NewLauncher(launchProfile(), aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{AccessKeyID: launcherKey, SecretAccessKey: launcherSecret, SessionToken: launcherToken}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	stub := &ec2Stub{reply: reply}
	l.http.Transport = stub
	return l, stub
}

func preparedRequest(t *testing.T) appdir.CreateRequest {
	t.Helper()
	spec, err := os.ReadFile("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	return appdir.CreateRequest{
		AllocationID: "cluster-a-0123456789abcdef", Cluster: "cluster-a", App: "echo", Spec: spec,
		Organization: "org_1", Revision: "rev_1",
		ResolvedImage: &appspec.ResolvedImage{Reference: "python@sha256:" + strings.Repeat("c", 64)},
	}
}

func TestLauncherRunsOnePinnedPrivateWorkerWithCredentialFreeUserData(t *testing.T) {
	l, stub := newStubLauncher(t, func(url.Values) (int, string, error) {
		return 200, "<RunInstancesResponse><instancesSet><item><instanceId>i-0123456789abcdef0</instanceId></item></instancesSet></RunInstancesResponse>", nil
	})
	req := preparedRequest(t)
	got, err := l.CreatePreparedRevision(t.Context(), req)
	if err != nil || got.Ref != "i-0123456789abcdef0" || got.Endpoint != "" {
		t.Fatalf("create: %+v %v", got, err)
	}
	if len(stub.requests) != 1 {
		t.Fatal("expected one RunInstances call")
	}
	form := stub.requests[0]
	want := map[string]string{
		"Action": "RunInstances", "ImageId": "ami-0abc", "InstanceType": "t3.small", "MinCount": "1", "MaxCount": "1",
		"ClientToken": req.AllocationID, "IamInstanceProfile.Arn": "arn:aws:iam::012345678901:instance-profile/worker",
		"InstanceInitiatedShutdownBehavior": "terminate", "MetadataOptions.HttpTokens": "required",
		"MetadataOptions.HttpPutResponseHopLimit": "1", "MetadataOptions.HttpEndpoint": "enabled",
		"NetworkInterface.1.SubnetId": "subnet-private", "NetworkInterface.1.SecurityGroupId.1": "sg-worker",
		"NetworkInterface.1.AssociatePublicIpAddress": "false", "NetworkInterface.1.DeleteOnTermination": "true",
		"TagSpecification.1.Tag.1.Key": allocationTagKey, "TagSpecification.1.Tag.1.Value": req.AllocationID,
		"TagSpecification.1.Tag.2.Key": clusterTagKey, "TagSpecification.1.Tag.2.Value": "cluster-a",
		// The root volume and interface carry the same tags, so a leftover child can be found.
		"TagSpecification.2.ResourceType": "volume", "TagSpecification.2.Tag.1.Value": req.AllocationID,
		"TagSpecification.2.Tag.2.Value":  "cluster-a",
		"TagSpecification.3.ResourceType": "network-interface", "TagSpecification.3.Tag.1.Value": req.AllocationID,
		"TagSpecification.3.Tag.2.Value": "cluster-a",
	}
	for key, value := range want {
		if form.Get(key) != value {
			t.Fatalf("%s = %q, want %q", key, form.Get(key), value)
		}
	}
	if form.Get("NetworkInterface.1.SecurityGroupId.2") != "" || form.Get("SecurityGroupId.1") != "" || form.Get("SubnetId") != "" {
		t.Fatal("the request carried security groups or a subnet outside the single pinned interface")
	}
	// ADR-153's root-volume mapping is opt-in: a profile without root_volume or scratch keeps
	// the AMI's own root volume, so live CPU workers launch exactly as before.
	for key := range form {
		if strings.HasPrefix(key, "BlockDeviceMapping.") {
			t.Fatalf("a profile without root_volume or scratch sent %s = %q", key, form.Get(key))
		}
	}
	auth := stub.headers[0].Get("Authorization")
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential="+launcherKey+"/") || !strings.Contains(auth, "/us-east-1/ec2/aws4_request") {
		t.Fatalf("request was not signed for EC2: %q", auth)
	}
	raw, err := base64.StdEncoding.DecodeString(form.Get("UserData"))
	if err != nil {
		t.Fatal(err)
	}
	script := string(raw)
	for _, must := range []string{
		"echo '" + strings.Repeat("a", 64) + "  '\"$agent\" | sha256sum -c -",
		// ADR-091: the worker enrolls itself over the private API; nothing relays for it.
		"prepared-worker --enroll-self --identity ec2", "--allocation '" + req.AllocationID + "'",
		"SEMA_API_URL='https://api.example.test'", "--base-port 18080 --ingress-port 18443",
		"X-aws-ec2-metadata-token-ttl-seconds",
	} {
		if !strings.Contains(script, must) {
			t.Fatalf("user data lacks %q:\n%s", must, script)
		}
	}
	for _, gone := range []string{"--enroll-stdio", "mkfifo", "/run/semaphore/relay"} {
		if strings.Contains(script, gone) {
			t.Fatalf("user data still waits for an operator relay (%q):\n%s", gone, script)
		}
	}
	// No credential of any kind reaches user data, tags or the form body.
	body := form.Encode() + script
	for _, secret := range []string{launcherSecret, launcherToken, "aw_", "ae_", "at_", "sk_", "sg_", "SEMA_APP_ADMIN_TOKEN", "SEMA_WORKER_ARTIFACT_TOKEN"} {
		if strings.Contains(body, secret) {
			t.Fatalf("launch request carried credential material %q", secret)
		}
	}
	if regexp.MustCompile(`AKIA[0-9A-Z]{16}`).MatchString(body) {
		t.Fatal("launch request carried an access key")
	}
	path := filepath.Join(t.TempDir(), "user-data.sh")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("sh", "-n", path).CombinedOutput(); err != nil {
		t.Fatalf("user data is not valid sh: %v %s", err, out)
	}
}

func TestLauncherRefusesNonPreparedRequestsAndProfiles(t *testing.T) {
	l, stub := newStubLauncher(t, func(url.Values) (int, string, error) { return 500, "", nil })
	if _, err := l.Create(t.Context(), preparedRequest(t)); !errors.Is(err, appdir.ErrNotCreated) {
		t.Fatal("generic create was not refused")
	}
	for name, edit := range map[string]func(*appdir.CreateRequest){
		"no revision":         func(r *appdir.CreateRequest) { r.Revision = "" },
		"no resolved image":   func(r *appdir.CreateRequest) { r.ResolvedImage = nil },
		"generic agent token": func(r *appdir.CreateRequest) { r.AgentToken = "at_" + strings.Repeat("1", 64) },
		"unsafe allocation":   func(r *appdir.CreateRequest) { r.AllocationID = "x'; rm -rf /" },
	} {
		req := preparedRequest(t)
		edit(&req)
		if _, err := l.CreatePreparedRevision(t.Context(), req); !errors.Is(err, appdir.ErrNotCreated) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if len(stub.requests) != 0 {
		t.Fatal("a refused request reached EC2")
	}
	creds := aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) { return aws.Credentials{}, nil })
	for name, edit := range map[string]func(*LaunchProfile){
		"plain HTTP control": func(p *LaunchProfile) { p.ControlURL = "http://api.example.test" },
		"quoted control":     func(p *LaunchProfile) { p.ControlURL = "https://api.example.test/'x" },
		"unpinned agent":     func(p *LaunchProfile) { p.AgentSHA256 = "" },
		"agent traversal":    func(p *LaunchProfile) { p.AgentPath = "/opt/../tmp/agent" },
		"shared ports":       func(p *LaunchProfile) { p.IngressPort = p.AppPort },
		"ICE on app port":    func(p *LaunchProfile) { p.ICEUDPPort = p.AppPort },
		"ICE port range":     func(p *LaunchProfile) { p.ICEUDPPort = 70000 },
		"no security group":  func(p *LaunchProfile) { p.SecurityGroup = "" },
		"unsafe AMI":         func(p *LaunchProfile) { p.Image = "ami-1 --x" },
	} {
		p := launchProfile()
		edit(&p)
		if _, err := NewLauncher(p, creds); err == nil {
			t.Fatalf("%s profile accepted", name)
		}
	}
}

func TestLauncherClassifiesOutcomesForTheAllocator(t *testing.T) {
	cases := map[string]struct {
		reply      func(url.Values) (int, string, error)
		notCreated bool
		failure    appdir.ProviderCreateFailure
	}{
		"capacity":      {func(url.Values) (int, string, error) { return 400, errXML("InsufficientInstanceCapacity"), nil }, true, appdir.ProviderCapacityUnavailable},
		"quota":         {func(url.Values) (int, string, error) { return 400, errXML("VcpuLimitExceeded"), nil }, true, appdir.ProviderQuotaExceeded},
		"bad profile":   {func(url.Values) (int, string, error) { return 400, errXML("InvalidSubnetID.NotFound"), nil }, true, appdir.ProviderInvalidProfile},
		"unknown 4xx":   {func(url.Values) (int, string, error) { return 400, errXML("SomethingNew"), nil }, false, appdir.ProviderCreateAmbiguous},
		"server error":  {func(url.Values) (int, string, error) { return 503, errXML("InsufficientInstanceCapacity"), nil }, false, appdir.ProviderCreateAmbiguous},
		"lost response": {func(url.Values) (int, string, error) { return 0, "", errors.New("connection reset") }, false, appdir.ProviderCreateAmbiguous},
		"no instance":   {func(url.Values) (int, string, error) { return 200, "<RunInstancesResponse/>", nil }, false, appdir.ProviderCreateAmbiguous},
	}
	for name, c := range cases {
		l, _ := newStubLauncher(t, c.reply)
		_, err := l.CreatePreparedRevision(t.Context(), preparedRequest(t))
		if err == nil || errors.Is(err, appdir.ErrNotCreated) != c.notCreated {
			t.Fatalf("%s: %v (definitely not created: %v)", name, err, errors.Is(err, appdir.ErrNotCreated))
		}
		if got := appdir.ClassifyProviderCreate(err); got != c.failure {
			t.Fatalf("%s: reason %q, want %q", name, got, c.failure)
		}
	}
}

func TestCatalogPlacementRefusesIncompatibleAppsAndPinsZone(t *testing.T) {
	l, stub := newStubLauncher(t, func(form url.Values) (int, string, error) {
		if form.Get("Action") == "RunInstances" {
			return 200, "<RunInstancesResponse><instancesSet><item><instanceId>i-0123456789abcdef0</instanceId></item></instancesSet></RunInstancesResponse>", nil
		}
		item := instanceXML("i-0123456789abcdef0", "running", "cluster-a-0123456789abcdef", "ami-0abc", "subnet-private")
		item = strings.Replace(item, "</instanceId>", "</instanceId><placement><availabilityZone>us-east-1b</availabilityZone></placement>", 1)
		return 200, describeXML("", item), nil
	})
	l.profile.AvailabilityZone = "us-east-1a"
	caps := l.PreparedWorkerCapabilities()
	if !caps.VMIsolation || !caps.PrivateNetwork || !caps.InstanceIdentity || !caps.CustomImages ||
		caps.UDPIngress || caps.CacheVolumes || caps.Billing != (appdir.ProviderBilling{}) {
		t.Fatalf("unexpected EC2 capabilities: %+v", caps)
	}
	webRTC := appspec.Spec{Protocol: "webrtc", WebRTC: &appspec.WebRTC{ICEUDPPort: 40001}}
	if err := appdir.CheckPreparedPlacement(l, webRTC); !errors.Is(err, appdir.ErrPlacementUnavailable) {
		t.Fatalf("WebRTC without ICE: %v", err)
	}
	l.profile.ICEUDPPort = 40000
	if err := appdir.CheckPreparedPlacement(l, appspec.Spec{Protocol: "webrtc"}); !errors.Is(err, appdir.ErrPlacementUnavailable) {
		t.Fatalf("WebRTC without app ICE: %v", err)
	}
	if err := appdir.CheckPreparedPlacement(l, webRTC); err != nil {
		t.Fatalf("WebRTC with ICE: %v", err)
	}
	gpu := appspec.Spec{Protocol: "websocket", GPU: appspec.GPU{Type: "H100", Count: 1}}
	if err := appdir.CheckPreparedPlacement(l, gpu); !errors.Is(err, appdir.ErrPlacementUnavailable) {
		t.Fatalf("GPU app on a CPU profile: %v", err)
	}
	l.profile.GPU = gpu.GPU
	// R7: a GPU revision whose type and count match the profile is admitted on it; the exact
	// device binding and runtime are the worker's pinned preflight, not a placement refusal.
	if err := appdir.CheckPreparedPlacement(l, gpu); err != nil {
		t.Fatalf("matching GPU app on a GPU profile refused: %v", err)
	}
	mismatched := gpu
	mismatched.GPU.Count = 2
	if err := appdir.CheckPreparedPlacement(l, mismatched); !errors.Is(err, appdir.ErrPlacementUnavailable) {
		t.Fatalf("GPU count mismatch accepted: %v", err)
	}
	l.profile.GPU = appspec.GPU{}
	req := preparedRequest(t)
	missingSpec := req
	missingSpec.Spec = nil
	if _, err := l.CreatePreparedRevision(t.Context(), missingSpec); !errors.Is(err, appdir.ErrNotCreated) || len(stub.requests) != 0 {
		t.Fatalf("EC2 launch without placement inputs: %v", err)
	}
	withCache := req
	withCache.CacheVolume = &appdir.CacheVolumeLease{ID: "cv_not-supported"}
	if _, err := l.CreatePreparedRevision(t.Context(), withCache); !errors.Is(err, appdir.ErrPlacementUnavailable) || len(stub.requests) != 0 {
		t.Fatalf("EC2 launch without cache volume support: %v", err)
	}
	if _, err := l.CreatePreparedRevision(t.Context(), req); err != nil || len(stub.requests) != 1 ||
		stub.requests[0].Get("Placement.AvailabilityZone") != "us-east-1a" {
		t.Fatalf("catalog launch did not pin the configured zone: %v", err)
	}
	_, expected := l.LaunchProfile()
	got, found, err := l.InspectRef(t.Context(), "i-0123456789abcdef0")
	if err != nil || !found || got.Placement == expected {
		t.Fatalf("wrong-zone instance matched pinned placement: %+v %v", got, err)
	}
}

func errXML(code string) string {
	return "<Response><Errors><Error><Code>" + code + "</Code></Error></Errors></Response>"
}

func TestLauncherListsByTagAndTerminatesIdempotently(t *testing.T) {
	l, stub := newStubLauncher(t, func(form url.Values) (int, string, error) {
		switch form.Get("Action") {
		case "DescribeInstances":
			return 200, `<DescribeInstancesResponse><reservationSet><item><instancesSet>
<item><instanceId>i-0aaaaaaaaaaaaaaaa</instanceId><instanceState><name>running</name></instanceState>
 <tagSet><item><key>semaphore:cluster</key><value>cluster-a</value></item><item><key>semaphore:allocation</key><value>cluster-a-1</value></item></tagSet></item>
<item><instanceId>i-0bbbbbbbbbbbbbbbb</instanceId><instanceState><name>stopping</name></instanceState>
 <tagSet><item><key>semaphore:cluster</key><value>cluster-a</value></item></tagSet></item>
<item><instanceId>i-0cccccccccccccccc</instanceId><instanceState><name>running</name></instanceState>
 <tagSet><item><key>semaphore:cluster</key><value>cluster-b</value></item></tagSet></item>
</instancesSet></item></reservationSet></DescribeInstancesResponse>`, nil
		case "TerminateInstances":
			if form.Get("InstanceId.1") == "i-0dddddddddddddddd" {
				return 400, errXML("InvalidInstanceID.NotFound"), nil
			}
			if form.Get("InstanceId.1") == "i-0eeeeeeeeeeeeeeee" {
				return 400, errXML("UnauthorizedOperation"), nil
			}
			return 200, "<TerminateInstancesResponse/>", nil
		}
		return 400, errXML("InvalidAction"), nil
	})
	resources, err := l.List(t.Context(), "cluster-a")
	if err != nil || len(resources) != 2 {
		t.Fatalf("list: %+v %v", resources, err)
	}
	unprofiled, unplaced := profileID("", "", "", "", ""), "/us-east-1/"
	if resources[0] != (appdir.ProviderResource{AllocationID: "cluster-a-1", Ref: "i-0aaaaaaaaaaaaaaaa", Running: true, Phase: appdir.PhaseRunning, Profile: unprofiled, Placement: unplaced}) ||
		resources[1] != (appdir.ProviderResource{Ref: "i-0bbbbbbbbbbbbbbbb", Phase: appdir.PhaseStopping, Profile: unprofiled, Placement: unplaced}) {
		t.Fatalf("list classified instances wrongly: %+v", resources)
	}
	describe := stub.requests[0]
	// Every state is listed, terminated included, so a terminal instance is evidence, not absence.
	if describe.Get("Filter.1.Name") != "tag:semaphore:cluster" || describe.Get("Filter.1.Value.1") != "cluster-a" ||
		describe.Get("Filter.2.Name") != "" || describe.Get("MaxResults") != listPageSize {
		t.Fatalf("list filter: %v", describe)
	}
	if err := l.Terminate(t.Context(), "i-0aaaaaaaaaaaaaaaa"); err != nil {
		t.Fatal(err)
	}
	if err := l.Terminate(t.Context(), "i-0dddddddddddddddd"); err != nil {
		t.Fatalf("terminating a missing instance is not idempotent: %v", err)
	}
	if err := l.Terminate(t.Context(), "i-0eeeeeeeeeeeeeeee"); err == nil {
		t.Fatal("a refused terminate was reported as success")
	}
	calls := len(stub.requests)
	if err := l.Terminate(t.Context(), "not-an-instance"); err == nil || len(stub.requests) != calls {
		t.Fatal("an invalid reference reached EC2")
	}
}

// instanceXML renders one DescribeInstances item launched from the given profile fields.
func instanceXML(id, state, allocation, image, subnet string) string {
	return `<item><instanceId>` + id + `</instanceId><instanceState><name>` + state + `</name></instanceState>
<imageId>` + image + `</imageId><instanceType>t3.small</instanceType><subnetId>` + subnet + `</subnetId>
<groupSet><item><groupId>sg-worker</groupId></item></groupSet>
<iamInstanceProfile><arn>arn:aws:iam::012345678901:instance-profile/worker</arn></iamInstanceProfile>
<tagSet><item><key>semaphore:cluster</key><value>cluster-a</value></item><item><key>semaphore:allocation</key><value>` + allocation + `</value></item></tagSet></item>`
}

func describeXML(next string, items ...string) string {
	return `<DescribeInstancesResponse><reservationSet><item><ownerId>012345678901</ownerId><instancesSet>` + strings.Join(items, "") +
		`</instancesSet></item></reservationSet><nextToken>` + next + `</nextToken></DescribeInstancesResponse>`
}

func TestLauncherPagesEveryStateAndReportsTheLaunchProfile(t *testing.T) {
	pages := map[string]string{
		"": describeXML("page-2",
			instanceXML("i-0aaaaaaaaaaaaaaaa", "pending", "a-1", "ami-0abc", "subnet-private"),
			instanceXML("i-0bbbbbbbbbbbbbbbb", "running", "a-2", "ami-0abc", "subnet-private")),
		"page-2": describeXML("page-3",
			instanceXML("i-0cccccccccccccccc", "stopped", "a-3", "ami-0abc", "subnet-private"),
			instanceXML("i-0dddddddddddddddd", "shutting-down", "a-4", "ami-0abc", "subnet-private")),
		"page-3": describeXML("",
			instanceXML("i-0eeeeeeeeeeeeeeee", "terminated", "a-5", "ami-0abc", "subnet-private"),
			instanceXML("i-0ffffffffffffffff", "running", "a-6", "ami-0other", "subnet-private")),
	}
	l, stub := newStubLauncher(t, func(form url.Values) (int, string, error) {
		return 200, pages[form.Get("NextToken")], nil
	})
	resources, err := l.List(t.Context(), "cluster-a")
	if err != nil || len(resources) != 6 || len(stub.requests) != 3 {
		t.Fatalf("paged list: %d resources, %d requests, %v", len(resources), len(stub.requests), err)
	}
	want := []string{appdir.PhasePending, appdir.PhaseRunning, appdir.PhaseStopped, appdir.PhaseStopping, appdir.PhaseTerminal, appdir.PhaseRunning}
	profile, placement := l.LaunchProfile()
	for i, r := range resources {
		if r.Phase != want[i] || r.Running != (want[i] == appdir.PhasePending || want[i] == appdir.PhaseRunning) {
			t.Fatalf("instance %d phase %q running=%v, want %q", i, r.Phase, r.Running, want[i])
		}
		if (r.Profile == profile) != (i < 5) || r.Placement != placement {
			t.Fatalf("instance %d profile %q placement %q against launch profile %q in %q", i, r.Profile, r.Placement, profile, placement)
		}
	}
	if placement != "012345678901/us-east-1/subnet-private" {
		t.Fatalf("placement %q", placement)
	}
	// An unknown state or a repeated page token is an error, never a partial listing.
	pages[""] = describeXML("", instanceXML("i-0aaaaaaaaaaaaaaaa", "hibernating", "a-1", "ami-0abc", "subnet-private"))
	if _, err := l.List(t.Context(), "cluster-a"); err == nil {
		t.Fatal("an unknown instance state was classified")
	}
	pages[""] = describeXML("loop", instanceXML("i-0aaaaaaaaaaaaaaaa", "running", "a-1", "ami-0abc", "subnet-private"))
	pages["loop"] = describeXML("loop")
	if _, err := l.List(t.Context(), "cluster-a"); err == nil {
		t.Fatal("a repeated page token was accepted")
	}
}

func TestLauncherInspectsByReferenceAndAllocation(t *testing.T) {
	l, stub := newStubLauncher(t, func(form url.Values) (int, string, error) {
		switch {
		case form.Get("InstanceId.1") == "i-0aaaaaaaaaaaaaaaa":
			return 200, describeXML("", instanceXML("i-0aaaaaaaaaaaaaaaa", "terminated", "a-1", "ami-0abc", "subnet-private")), nil
		case form.Get("InstanceId.1") == "i-0bbbbbbbbbbbbbbbb":
			return 400, errXML("InvalidInstanceID.NotFound"), nil
		case form.Get("InstanceId.1") != "":
			return 503, errXML("Unavailable"), nil
		case form.Get("Filter.2.Value.1") == "a-2" && form.Get("NextToken") == "":
			return 200, describeXML("more", instanceXML("i-0cccccccccccccccc", "running", "a-2", "ami-0abc", "subnet-private")), nil
		case form.Get("Filter.2.Value.1") == "a-2":
			return 200, describeXML("", instanceXML("i-0dddddddddddddddd", "pending", "a-2", "ami-0abc", "subnet-private")), nil
		}
		return 200, describeXML(""), nil
	})
	if r, found, err := l.InspectRef(t.Context(), "i-0aaaaaaaaaaaaaaaa"); err != nil || !found || r.Phase != appdir.PhaseTerminal || r.AllocationID != "a-1" {
		t.Fatalf("inspect terminated: %+v %v %v", r, found, err)
	}
	if _, found, err := l.InspectRef(t.Context(), "i-0bbbbbbbbbbbbbbbb"); err != nil || found {
		t.Fatalf("NotFound is authoritative absence: %v %v", found, err)
	}
	if _, found, err := l.InspectRef(t.Context(), "i-0eeeeeeeeeeeeeeee"); err == nil || found {
		t.Fatal("a server error was treated as an answer")
	}
	calls := len(stub.requests)
	if _, _, err := l.InspectRef(t.Context(), "not-an-instance"); err == nil || len(stub.requests) != calls {
		t.Fatal("an invalid reference reached EC2")
	}
	found, err := l.InspectAllocation(t.Context(), "cluster-a", "a-2")
	if err != nil || len(found) != 2 {
		t.Fatalf("inspect allocation across pages: %+v %v", found, err)
	}
	last := stub.requests[len(stub.requests)-1]
	if last.Get("Filter.1.Value.1") != "cluster-a" || last.Get("Filter.2.Name") != "tag:semaphore:allocation" || last.Get("NextToken") != "more" {
		t.Fatalf("inspect allocation filter: %v", last)
	}
	if none, err := l.InspectAllocation(t.Context(), "cluster-a", "a-9"); err != nil || len(none) != 0 {
		t.Fatalf("empty inspection: %+v %v", none, err)
	}
}

func TestLauncherInventoriesAndDeletesOwnedChildren(t *testing.T) {
	l, stub := newStubLauncher(t, func(form url.Values) (int, string, error) {
		switch form.Get("Action") {
		case "DescribeVolumes":
			if form.Get("NextToken") == "" {
				return 200, `<DescribeVolumesResponse><volumeSet><item><volumeId>vol-0aaaaaaaaaaaaaaaa</volumeId><status>available</status></item>
<item><volumeId>vol-0bbbbbbbbbbbbbbbb</volumeId><status>deleted</status></item></volumeSet><nextToken>v2</nextToken></DescribeVolumesResponse>`, nil
			}
			return 200, `<DescribeVolumesResponse><volumeSet><item><volumeId>vol-0cccccccccccccccc</volumeId><status>in-use</status></item></volumeSet></DescribeVolumesResponse>`, nil
		case "DescribeNetworkInterfaces":
			return 200, `<DescribeNetworkInterfacesResponse><networkInterfaceSet><item><networkInterfaceId>eni-0aaaaaaaaaaaaaaaa</networkInterfaceId><status>available</status></item>
<item><networkInterfaceId>eni-0bbbbbbbbbbbbbbbb</networkInterfaceId><status>in-use</status></item></networkInterfaceSet></DescribeNetworkInterfacesResponse>`, nil
		case "DescribeAddresses":
			return 200, `<DescribeAddressesResponse><addressesSet><item><allocationId>eipalloc-0aaaaaaaaaaaaaaaa</allocationId></item>
<item><allocationId>eipalloc-0bbbbbbbbbbbbbbbb</allocationId><associationId>eipassoc-1</associationId></item></addressesSet></DescribeAddressesResponse>`, nil
		case "DeleteVolume":
			if form.Get("VolumeId") == "vol-0dddddddddddddddd" {
				return 400, errXML("InvalidVolume.NotFound"), nil
			}
			return 200, "<DeleteVolumeResponse/>", nil
		case "DeleteNetworkInterface":
			return 400, errXML("UnauthorizedOperation"), nil
		case "ReleaseAddress":
			return 200, "<ReleaseAddressResponse/>", nil
		}
		return 400, errXML("InvalidAction"), nil
	})
	if got := l.ExpectedChildren(); len(got) != 2 || got[0] != "network-interface" || got[1] != "volume" {
		t.Fatalf("expected children %v", got)
	}
	children, err := l.InspectChildren(t.Context(), "cluster-a", "cluster-a-1")
	if err != nil || len(children) != 7 {
		t.Fatalf("inventory: %+v %v", children, err)
	}
	want := map[string]appdir.ChildResource{
		"vol-0aaaaaaaaaaaaaaaa":      {Kind: "volume", Ref: "vol-0aaaaaaaaaaaaaaaa", State: "available", Deletable: true},
		"vol-0bbbbbbbbbbbbbbbb":      {Kind: "volume", Ref: "vol-0bbbbbbbbbbbbbbbb", State: "deleted", Gone: true},
		"vol-0cccccccccccccccc":      {Kind: "volume", Ref: "vol-0cccccccccccccccc", State: "in-use"},
		"eni-0aaaaaaaaaaaaaaaa":      {Kind: "network-interface", Ref: "eni-0aaaaaaaaaaaaaaaa", State: "available", Deletable: true},
		"eni-0bbbbbbbbbbbbbbbb":      {Kind: "network-interface", Ref: "eni-0bbbbbbbbbbbbbbbb", State: "in-use"},
		"eipalloc-0aaaaaaaaaaaaaaaa": {Kind: "address", Ref: "eipalloc-0aaaaaaaaaaaaaaaa", State: "unassociated", Deletable: true},
		"eipalloc-0bbbbbbbbbbbbbbbb": {Kind: "address", Ref: "eipalloc-0bbbbbbbbbbbbbbbb", State: "associated"},
	}
	for _, c := range children {
		if want[c.Ref] != c {
			t.Fatalf("child %s classified as %+v", c.Ref, c)
		}
	}
	for _, form := range stub.requests {
		if form.Get("Filter.1.Name") != "tag:semaphore:cluster" || form.Get("Filter.1.Value.1") != "cluster-a" ||
			form.Get("Filter.2.Name") != "tag:semaphore:allocation" || form.Get("Filter.2.Value.1") != "cluster-a-1" {
			t.Fatalf("inventory was not scoped to the allocation's tags: %v", form)
		}
	}
	if err := l.DeleteChild(t.Context(), want["vol-0aaaaaaaaaaaaaaaa"]); err != nil {
		t.Fatal(err)
	}
	if err := l.DeleteChild(t.Context(), appdir.ChildResource{Kind: "volume", Ref: "vol-0dddddddddddddddd"}); err != nil {
		t.Fatalf("deleting a missing volume is not idempotent: %v", err)
	}
	if err := l.DeleteChild(t.Context(), want["eni-0aaaaaaaaaaaaaaaa"]); err == nil {
		t.Fatal("a refused interface delete was reported as success")
	}
	if err := l.DeleteChild(t.Context(), want["eipalloc-0aaaaaaaaaaaaaaaa"]); err != nil {
		t.Fatal(err)
	}
	calls := len(stub.requests)
	for _, bad := range []appdir.ChildResource{{Kind: "volume", Ref: "i-0aaaaaaaaaaaaaaaa"}, {Kind: "snapshot", Ref: "snap-0aaaaaaaa"}} {
		if err := l.DeleteChild(t.Context(), bad); err == nil {
			t.Fatalf("an invalid child %+v was accepted", bad)
		}
	}
	if len(stub.requests) != calls {
		t.Fatal("an invalid child reached EC2")
	}
	last := stub.requests[calls-1]
	if last.Get("Action") != "ReleaseAddress" || last.Get("AllocationId") != "eipalloc-0aaaaaaaaaaaaaaaa" {
		t.Fatalf("release request: %v", last)
	}
}

// A WebRTC-capable worker publishes its ICE UDP port; without one the flag is absent and the
// worker refuses WebRTC apps.
func TestLauncherUserDataPublishesTheICEPortOnlyWhenConfigured(t *testing.T) {
	creds := aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) { return aws.Credentials{}, nil })
	for _, port := range []int{0, 40000} {
		p := launchProfile()
		p.ICEUDPPort = port
		l, err := NewLauncher(p, creds)
		if err != nil {
			t.Fatal(err)
		}
		script, err := l.UserData("alloc-1")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(script, "--require-userns-remap") {
			t.Fatalf("hosted workers must require user-namespace remapping:\n%s", script)
		}
		has := strings.Contains(script, "--ice-udp-port 40000")
		if (port != 0) != has || (port == 0 && strings.Contains(script, "--ice-udp-port")) {
			t.Fatalf("ICE port %d in user data: %t\n%s", port, has, script)
		}
		path := filepath.Join(t.TempDir(), "user-data.sh")
		if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("sh", "-n", path).CombinedOutput(); err != nil {
			t.Fatalf("user data is not valid sh: %v %s", err, out)
		}
	}
}

// Plan 20: a staging worker reports CloudWatch metrics every minute when the profile asks.
func TestLauncherEnablesDetailedMonitoringOnlyWhenAsked(t *testing.T) {
	for _, detailed := range []bool{false, true} {
		profile := launchProfile()
		profile.DetailedMonitoring = detailed
		l, err := NewLauncher(profile, aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: launcherKey, SecretAccessKey: launcherSecret, SessionToken: launcherToken}, nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		stub := &ec2Stub{reply: func(url.Values) (int, string, error) {
			return 200, "<RunInstancesResponse><instancesSet><item><instanceId>i-0123456789abcdef0</instanceId></item></instancesSet></RunInstancesResponse>", nil
		}}
		l.http.Transport = stub
		if _, err := l.CreatePreparedRevision(t.Context(), preparedRequest(t)); err != nil {
			t.Fatal(err)
		}
		got := stub.requests[0].Get("Monitoring.Enabled")
		if (detailed && got != "true") || (!detailed && got != "") {
			t.Fatalf("detailed=%v: Monitoring.Enabled=%q", detailed, got)
		}
	}
}

func TestPreparedArtifactPresenceMatchesSpec(t *testing.T) {
	l, stub := newStubLauncher(t, func(url.Values) (int, string, error) {
		return 200, "<RunInstancesResponse><instancesSet><item><instanceId>i-0123456789abcdef0</instanceId></item></instancesSet></RunInstancesResponse>", nil
	})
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
	if len(stub.requests) != 0 {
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
