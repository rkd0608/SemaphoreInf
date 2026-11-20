package ec2prov

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/provider/internal/conformance"
)

// ec2Fake is EC2's recorded fake for the conformance kit (ADR-104): EC2's Query API request
// and reply shapes over in-memory instances, with client-token idempotency, tag filters,
// pagination, termination states and a detached volume per instance.
type ec2Fake struct {
	t        *testing.T
	mu       sync.Mutex
	launcher *Launcher
	req      appdir.CreateRequest
	seq      int
	insts    map[string]*fakeInstance
	tokens   map[string]string
	volumes  map[string]*fakeVolume
	faults   map[conformance.Fault]bool
	paged    bool
	slow     map[string]bool
}

type fakeInstance struct {
	id, state, cluster, allocation string
	tagged                         bool
}

type fakeVolume struct {
	id, cluster, allocation, instance string
}

func newEC2Fake(t *testing.T) conformance.Fixture {
	f := &ec2Fake{
		t: t, req: preparedRequest(t), insts: map[string]*fakeInstance{}, tokens: map[string]string{},
		volumes: map[string]*fakeVolume{}, faults: map[conformance.Fault]bool{}, slow: map[string]bool{},
	}
	f.launcher, _ = newStubLauncher(t, f.reply)
	return f
}

func (f *ec2Fake) Adapter() conformance.Machine  { return f.launcher }
func (f *ec2Fake) Request() appdir.CreateRequest { return f.req }
func (f *ec2Fake) DetachedChildren() bool        { return true }
func (f *ec2Fake) UnknownRef() string            { return "i-0ffffffffffffffff" }
func (f *ec2Fake) Inject(fault conformance.Fault) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if fault == conformance.PagedListing {
		f.paged = true
		return
	}
	f.faults[fault] = true
}

func (f *ec2Fake) take(fault conformance.Fault) bool {
	armed := f.faults[fault]
	delete(f.faults, fault)
	return armed
}

func (f *ec2Fake) Machines() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, i := range f.insts {
		if i.state != "terminated" && (i.cluster == f.req.Cluster || !i.tagged) && i.allocation != "foreign" {
			n++
		}
	}
	return n
}

func (f *ec2Fake) AddForeign() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.insts["i-0aaaaaaaaaaaaaa01"] = &fakeInstance{id: "i-0aaaaaaaaaaaaaa01", state: "running", cluster: "cluster-b", allocation: "foreign", tagged: true}
	f.insts["i-0aaaaaaaaaaaaaa02"] = &fakeInstance{id: "i-0aaaaaaaaaaaaaa02", state: "running", allocation: "foreign"}
}

func (f *ec2Fake) Settle() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id := range f.slow {
		f.terminate(id)
	}
	f.slow = map[string]bool{}
}

func (f *ec2Fake) terminate(id string) {
	f.insts[id].state = "terminated"
	for _, v := range f.volumes {
		if v.instance == id {
			v.instance = "" // detached: available for deletion
		}
	}
}

func (f *ec2Fake) reply(form url.Values) (int, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch form.Get("Action") {
	case "RunInstances":
		return f.runInstances(form)
	case "DescribeInstances":
		return f.describeInstances(form)
	case "TerminateInstances":
		id := form.Get("InstanceId.1")
		i, ok := f.insts[id]
		if !ok {
			return http.StatusBadRequest, errXML("InvalidInstanceID.NotFound"), nil
		}
		if i.state != "terminated" {
			if f.take(conformance.SlowTermination) || f.slow[id] {
				i.state, f.slow[id] = "shutting-down", true
			} else {
				f.terminate(id)
			}
		}
		return http.StatusOK, "<TerminateInstancesResponse/>", nil
	case "DescribeVolumes":
		var items []string
		for _, v := range f.sortedVolumes() {
			if v.cluster == form.Get("Filter.1.Value.1") && v.allocation == form.Get("Filter.2.Value.1") {
				status := "in-use"
				if v.instance == "" {
					status = "available"
				}
				items = append(items, "<item><volumeId>"+v.id+"</volumeId><status>"+status+"</status></item>")
			}
		}
		return http.StatusOK, "<DescribeVolumesResponse><volumeSet>" + strings.Join(items, "") + "</volumeSet></DescribeVolumesResponse>", nil
	case "DescribeNetworkInterfaces", "DescribeAddresses":
		return http.StatusOK, "<EmptyResponse/>", nil
	case "DeleteVolume":
		v, ok := f.volumes[form.Get("VolumeId")]
		switch {
		case !ok:
			return http.StatusBadRequest, errXML("InvalidVolume.NotFound"), nil
		case v.instance != "":
			return http.StatusBadRequest, errXML("VolumeInUse"), nil
		case f.take(conformance.ChildDeleteFailsOnce):
			return http.StatusServiceUnavailable, errXML("RequestLimitExceeded"), nil
		}
		delete(f.volumes, v.id)
		return http.StatusOK, "<DeleteVolumeResponse/>", nil
	}
	return http.StatusBadRequest, errXML("InvalidAction"), nil
}

func (f *ec2Fake) runInstances(form url.Values) (int, string, error) {
	for fault, code := range map[conformance.Fault]string{
		conformance.RefuseCapacity: "InsufficientInstanceCapacity", conformance.RefuseQuota: "VcpuLimitExceeded",
		conformance.RefuseInvalidProfile: "InvalidParameterValue",
	} {
		if f.take(fault) {
			return http.StatusBadRequest, errXML(code), nil
		}
	}
	token := form.Get("ClientToken")
	id, seen := f.tokens[token]
	if !seen {
		f.seq++
		id = fmt.Sprintf("i-0%016x", f.seq)
		allocation, cluster := form.Get("TagSpecification.1.Tag.1.Value"), form.Get("TagSpecification.1.Tag.2.Value")
		f.tokens[token] = id
		f.insts[id] = &fakeInstance{id: id, state: "running", cluster: cluster, allocation: allocation, tagged: true}
		vol := fmt.Sprintf("vol-0%016x", f.seq)
		f.volumes[vol] = &fakeVolume{id: vol, cluster: cluster, allocation: allocation, instance: id}
	}
	if f.take(conformance.LostCreateReply) {
		return 0, "", errors.New("connection reset after the provider accepted the create")
	}
	return http.StatusOK, "<RunInstancesResponse><instancesSet><item><instanceId>" + id + "</instanceId></item></instancesSet></RunInstancesResponse>", nil
}

func (f *ec2Fake) sortedVolumes() []*fakeVolume {
	out := make([]*fakeVolume, 0, len(f.volumes))
	for _, v := range f.volumes {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out
}

func (f *ec2Fake) describeInstances(form url.Values) (int, string, error) {
	var match []*fakeInstance
	if id := form.Get("InstanceId.1"); id != "" {
		i, ok := f.insts[id]
		if !ok {
			return http.StatusBadRequest, errXML("InvalidInstanceID.NotFound"), nil
		}
		match = append(match, i)
	} else {
		cluster, allocation := form.Get("Filter.1.Value.1"), form.Get("Filter.2.Value.1")
		ids := make([]string, 0, len(f.insts))
		for id := range f.insts {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			i := f.insts[id]
			if i.tagged && i.cluster == cluster && (allocation == "" || i.allocation == allocation) {
				match = append(match, i)
			}
		}
	}
	items := make([]string, len(match))
	for n, i := range match {
		items[n] = fakeInstanceXML(i)
	}
	if !f.paged || form.Get("InstanceId.1") != "" {
		return http.StatusOK, describeXML("", items...), nil
	}
	// Paged: an empty first page, then one instance per page.
	page := 0
	if token := form.Get("NextToken"); token != "" {
		_, _ = fmt.Sscanf(token, "page-%d", &page)
	}
	if page == 0 {
		return http.StatusOK, describeXML(nextPage(1, len(items))), nil
	}
	if page > len(items) {
		return http.StatusOK, describeXML(""), nil
	}
	return http.StatusOK, describeXML(nextPage(page+1, len(items)), items[page-1]), nil
}

func nextPage(n, total int) string {
	if n > total {
		return ""
	}
	return fmt.Sprintf("page-%d", n)
}

func fakeInstanceXML(i *fakeInstance) string {
	tags := ""
	if i.tagged {
		tags = `<tagSet><item><key>semaphore:cluster</key><value>` + i.cluster + `</value></item><item><key>semaphore:allocation</key><value>` + i.allocation + `</value></item></tagSet>`
	}
	return `<item><instanceId>` + i.id + `</instanceId><instanceState><name>` + i.state + `</name></instanceState>
<imageId>ami-0abc</imageId><instanceType>t3.small</instanceType><subnetId>subnet-private</subnetId>
<groupSet><item><groupId>sg-worker</groupId></item></groupSet>
<iamInstanceProfile><arn>arn:aws:iam::012345678901:instance-profile/worker</arn></iamInstanceProfile>` + tags + `</item>`
}

// The EC2 adapter, unchanged, against the provider conformance kit.
func TestEC2PassesTheConformanceKit(t *testing.T) {
	conformance.Run(t, newEC2Fake)
}

// ec2Identity is the identity half of EC2's recorded fake: STS answers for whichever
// instance role signed the proof, and EC2 describes the allocated instance.
type ec2Identity struct {
	t        *testing.T
	verifier *IdentityVerifier
	profile  Profile
	q        appdir.WorkerChallenge
}

var (
	allocatedCreds = aws.Credentials{AccessKeyID: "ASIAALLOCATED", SecretAccessKey: "allocated-secret", SessionToken: "allocated-session"}
	otherCreds     = aws.Credentials{AccessKeyID: "ASIAOTHERWORKER", SecretAccessKey: "other-secret", SessionToken: "other-session"}
)

func newEC2Identity(t *testing.T) *ec2Identity {
	profile := Profile{
		Region: "us-east-1", Account: "012345678901", Image: "ami-1", InstanceType: "g6.xlarge",
		Subnet: "subnet-1", VPC: "vpc-1", InstanceProfile: "arn:aws:iam::012345678901:instance-profile/worker", SecurityGroup: "sg-worker",
	}
	v, err := NewIdentityVerifier(profile, aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{AccessKeyID: "ASIAOBSERVER", SecretAccessKey: "observer", SessionToken: "observer"}, nil
	}), 18443, 18500)
	if err != nil {
		t.Fatal(err)
	}
	id := &ec2Identity{t: t, verifier: v, profile: profile, q: appdir.WorkerChallenge{
		Allocation: "allocation-one", ProviderRef: "i-0123456789abcdef0", Nonce: "challenge", PublicKey: "fixture-key",
		ExpiresAt: time.Now().Add(time.Minute),
		ProfileID: profileID(profile.Image, profile.InstanceType, profile.Subnet, profile.SecurityGroup, profile.InstanceProfile),
	}}
	v.http.Transport = identityTransport(id.roundTrip)
	return id
}

func (id *ec2Identity) roundTrip(req *http.Request) (*http.Response, error) {
	var raw string
	switch req.URL.Hostname() {
	case "sts.us-east-1.amazonaws.com":
		// Like STS: recompute the presigned signature over the binding header the verifier
		// sent, with the credentials the URL names, and answer for that role's instance.
		instance, ok := id.stsCheck(req)
		if !ok {
			return &http.Response{StatusCode: 403, Body: io.NopCloser(strings.NewReader("<Error><Code>SignatureDoesNotMatch</Code></Error>"))}, nil
		}
		raw = fmt.Sprintf("<GetCallerIdentityResponse><GetCallerIdentityResult><Account>%s</Account><Arn>arn:aws:sts::%s:assumed-role/aws:ec2-instance/%s</Arn></GetCallerIdentityResult></GetCallerIdentityResponse>",
			id.profile.Account, id.profile.Account, instance)
	case "ec2.us-east-1.amazonaws.com":
		p := id.profile
		raw = fmt.Sprintf("<DescribeInstancesResponse><reservationSet><item><ownerId>%s</ownerId><instancesSet><item><instanceId>%s</instanceId><imageId>%s</imageId><instanceType>%s</instanceType><subnetId>%s</subnetId><vpcId>%s</vpcId><privateIpAddress>10.1.2.3</privateIpAddress><instanceState><name>running</name></instanceState><iamInstanceProfile><arn>%s</arn></iamInstanceProfile>"+pinnedNetworkXML+"</item></instancesSet></item></reservationSet></DescribeInstancesResponse>",
			p.Account, req.URL.Query().Get("InstanceId.1"), p.Image, p.InstanceType, p.Subnet, p.VPC, p.InstanceProfile)
	default:
		return nil, errors.New("unapproved provider endpoint")
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(raw))}, nil
}

func (id *ec2Identity) stsCheck(req *http.Request) (string, bool) {
	q := req.URL.Query()
	creds, instance := allocatedCreds, id.q.ProviderRef
	switch {
	case strings.HasPrefix(q.Get("X-Amz-Credential"), otherCreds.AccessKeyID+"/"):
		creds, instance = otherCreds, "i-0fedcba9876543210" // another machine's instance role
	case !strings.HasPrefix(q.Get("X-Amz-Credential"), allocatedCreds.AccessKeyID+"/"):
		return "", false
	}
	when, err := time.Parse("20060102T150405Z", q.Get("X-Amz-Date"))
	if err != nil {
		return "", false
	}
	again, err := http.NewRequestWithContext(req.Context(), http.MethodGet, stsOrigin(id.profile.Region)+"/?Action=GetCallerIdentity&Version=2011-06-15&X-Amz-Expires=60", nil)
	if err != nil {
		return "", false
	}
	again.Header.Set(bindingHeader, req.Header.Get(bindingHeader))
	signed, _, err := v4.NewSigner().PresignHTTP(req.Context(), creds, again, emptyPayload, "sts", id.profile.Region, when)
	if err != nil {
		return "", false
	}
	u, err := url.Parse(signed)
	if err != nil || u.Query().Get("X-Amz-Signature") != q.Get("X-Amz-Signature") {
		return "", false
	}
	return instance, true
}

func (id *ec2Identity) Verifier() interface {
	VerifyWorker(context.Context, appdir.WorkerChallenge, string) (appdir.WorkerRoute, error)
} {
	return id.verifier
}
func (id *ec2Identity) Challenge() appdir.WorkerChallenge { return id.q }
func (id *ec2Identity) Route() appdir.WorkerRoute {
	return appdir.WorkerRoute{Host: "10.1.2.3", IngressPort: 18443, ICEUDPPort: 18500}
}

func (id *ec2Identity) Prove(q appdir.WorkerChallenge) string      { return id.sign(q, allocatedCreds) }
func (id *ec2Identity) ProveOther(q appdir.WorkerChallenge) string { return id.sign(q, otherCreds) }

func (id *ec2Identity) sign(q appdir.WorkerChallenge, creds aws.Credentials) string {
	proof, err := SignWorkerProof(id.t.Context(), id.profile.Region, q, creds)
	if err != nil {
		id.t.Fatal(err)
	}
	return proof
}

func TestEC2IdentityPassesTheConformanceKit(t *testing.T) {
	conformance.CheckIdentity(t, newEC2Identity(t))
}
