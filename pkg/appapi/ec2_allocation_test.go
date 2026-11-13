package appapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/provider/ec2prov"
)

// simulatedEC2 answers the Query API for one launched instance. No AWS endpoint is contacted.
type simulatedEC2 struct {
	mu        sync.Mutex
	actions   []url.Values
	instance  string
	cluster   string
	allocated string
}

func (s *simulatedEC2) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != "ec2.us-east-1.amazonaws.com" || r.Header.Get("Authorization") == "" {
		return nil, errors.New("unapproved or unsigned EC2 request")
	}
	raw, _ := io.ReadAll(r.Body)
	form, _ := url.ParseQuery(string(raw))
	s.mu.Lock()
	defer s.mu.Unlock()
	s.actions = append(s.actions, form)
	body := ""
	switch form.Get("Action") {
	case "RunInstances":
		s.allocated, s.cluster = form.Get("ClientToken"), form.Get("TagSpecification.1.Tag.2.Value")
		body = "<RunInstancesResponse><instancesSet><item><instanceId>" + s.instance + "</instanceId></item></instancesSet></RunInstancesResponse>"
	case "DescribeInstances":
		body = "<DescribeInstancesResponse><reservationSet><item><instancesSet><item><instanceId>" + s.instance +
			"</instanceId><instanceState><name>running</name></instanceState><tagSet><item><key>semaphore:cluster</key><value>" + s.cluster +
			"</value></item><item><key>semaphore:allocation</key><value>" + s.allocated + "</value></item></tagSet></item></instancesSet></item></reservationSet></DescribeInstancesResponse>"
	case "TerminateInstances":
		body = "<TerminateInstancesResponse/>"
	default:
		return &http.Response{StatusCode: 400, Body: io.NopCloser(strings.NewReader("<Response><Errors><Error><Code>InvalidAction</Code></Error></Errors></Response>"))}, nil
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (s *simulatedEC2) count(action string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, form := range s.actions {
		if form.Get("Action") == action {
			n++
		}
	}
	return n
}

// requireEC2Allocation drives the allocator with the EC2 launcher on simulated responses: one
// pinned instance per prepared allocation, the capacity bound, reconciliation and termination.
func requireEC2Allocation(t *testing.T, ctx context.Context, store *appdir.Store, owner, org, app, revision string) {
	t.Helper()
	ec2 := &simulatedEC2{instance: "i-0123456789abcdef0"}
	profile := ec2prov.LaunchProfile{
		Profile: ec2prov.Profile{
			Region: "us-east-1", Account: "012345678901", Image: "ami-0abc", InstanceType: "t3.small",
			Subnet: "subnet-private", VPC: "vpc-1", InstanceProfile: "arn:aws:iam::012345678901:instance-profile/worker", SecurityGroup: "sg-worker",
		},
		ControlURL: "https://api.example.test", AgentPath: "/opt/semaphore/sema-app",
		AgentSHA256: strings.Repeat("a", 64), AppPort: 18080, IngressPort: 18443,
	}
	launcher, err := ec2prov.NewLauncherWithTransport(profile, aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{AccessKeyID: "AKIDLAUNCHERFIXTURE", SecretAccessKey: "launcher-secret"}, nil
	}), ec2)
	if err != nil {
		t.Fatal(err)
	}
	allocator, err := appdir.NewAllocator(ctx, appdir.AllocatorConfig{
		Store: store, Provider: launcher, Cluster: "ec2-proof", ID: "ec2-controller", TTL: 10 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	allocation, err := allocator.AllocatePreparedRevision(ctx, org, app, revision, 1)
	if err != nil || allocation.Ref != ec2.instance || allocation.State != appdir.AllocRunning {
		t.Fatalf("EC2 prepared allocation: %+v %v", allocation, err)
	}
	if ec2.allocated != allocation.ID || ec2.cluster != "ec2-proof" || ec2.count("RunInstances") != 1 {
		t.Fatal("RunInstances was not bound to the allocation by client token and tags")
	}
	if _, err := allocator.AllocatePreparedRevision(ctx, org, app, revision, 1); !errors.Is(err, appdir.ErrNoCapacity) || ec2.count("RunInstances") != 1 {
		t.Fatalf("the capacity bound did not stop a second instance: %v", err)
	}
	report, err := allocator.Reconcile(ctx)
	if err != nil || report.Orphans != 0 || report.Absent != 0 {
		t.Fatalf("reconcile against the tagged instance: %+v %v", report, err)
	}
	if err := allocator.Release(ctx, allocation.ID); err != nil {
		t.Fatal(err)
	}
	if ec2.count("TerminateInstances") != 1 {
		t.Fatal("release did not terminate the instance")
	}
	for _, form := range ec2.actions {
		if form.Get("Action") == "TerminateInstances" && form.Get("InstanceId.1") != ec2.instance {
			t.Fatal("release terminated another instance")
		}
	}
	requirePreparedScaling(t, ctx, store, allocator, ec2, owner, org, app)
}

// requirePreparedScaling checks the scaler allocates dedicated workers for the active prepared
// revision only while admission is open, and never beyond the app's desired supply.
func requirePreparedScaling(t *testing.T, ctx context.Context, store *appdir.Store, allocator *appdir.Allocator, ec2 *simulatedEC2, owner, org, app string) {
	t.Helper()
	cfg := appdir.ScalerConfig{Allocator: allocator, MaxAllocations: 4, IdleAfter: time.Hour}
	if _, err := store.SetOrgAppTraffic(ctx, owner, org, app, "suspend"); err != nil {
		t.Fatal(err)
	}
	if report, err := appdir.ScaleOnce(ctx, cfg); err != nil || report.Allocated != 0 || ec2.count("RunInstances") != 1 {
		t.Fatalf("scaler allocated a suspended app: %+v %v", report, err)
	}
	if _, err := store.SetOrgAppTraffic(ctx, owner, org, app, "resume"); err != nil {
		t.Fatal(err)
	}
	report, err := appdir.ScaleOnce(ctx, cfg)
	if err != nil || report.Allocated != 1 || ec2.count("RunInstances") != 2 {
		t.Fatalf("scaler did not allocate the warm prepared worker: %+v %v", report, err)
	}
	if report, err := appdir.ScaleOnce(ctx, cfg); err != nil || report.Allocated != 0 || ec2.count("RunInstances") != 2 {
		t.Fatalf("scaler exceeded the desired prepared supply: %+v %v", report, err)
	}
	if err := allocator.Release(ctx, ec2.allocated); err != nil {
		t.Fatal(err)
	}
}
