package ec2prov

import (
	"context"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/provisioning"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

type supplyTransport func(*http.Request) (*http.Response, error)

func (f supplyTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSupplyReadsRegionalQuotaUsageImageAndZonalOffering(t *testing.T) {
	for _, tc := range []struct {
		name   string
		quota  int
		repeat bool
		image  string
		ready  bool
	}{{"room", 32, false, "ami-0abc", true}, {"one exact headroom", 32, false, "ami-0abc", true}, {"quota zero", 0, false, "ami-0abc", false}, {"quota used", 16, false, "ami-0abc", false}, {"wrong image", 32, false, "ami-other", false}, {"repeated cursor", 32, true, "ami-0abc", false}} {
		t.Run(tc.name, func(t *testing.T) {
			p := launchProfile()
			p.InstanceType = "p5.4xlarge"
			p.GPU = appspec.GPU{Type: "H100", Count: 1}
			p.GPUProfilePath = "/etc/semaphore/gpu-profile.json"
			p.GPUProfileSHA256 = strings.Repeat("b", 64)
			p.AvailabilityZone = "us-east-1a"
			pages := 0
			tr := supplyTransport(func(r *http.Request) (*http.Response, error) {
				if r.Header.Get("Authorization") == "" {
					t.Fatal("unsigned supply read")
				}
				raw, _ := io.ReadAll(r.Body)
				form, _ := url.ParseQuery(string(raw))
				body := ""
				switch {
				case strings.HasPrefix(r.URL.Host, "sts."):
					body = "<GetCallerIdentityResponse><GetCallerIdentityResult><Account>012345678901</Account></GetCallerIdentityResult></GetCallerIdentityResponse>"
				case strings.HasPrefix(r.URL.Host, "servicequotas."):
					if !strings.Contains(string(raw), "L-417A185B") {
						t.Fatal("wrong quota family")
					}
					body = `{"Quota":{"Value":` + strconv.Itoa(tc.quota) + `,"QuotaCode":"L-417A185B","ServiceCode":"ec2"}}`
				case form.Get("Action") == "DescribeImages":
					body = "<Response><imagesSet><item><imageId>" + tc.image + "</imageId><imageOwnerId>012345678901</imageOwnerId><imageState>available</imageState><isPublic>false</isPublic><architecture>x86_64</architecture></item></imagesSet></Response>"
				case form.Get("Action") == "DescribeInstanceTypeOfferings":
					body = "<Response><instanceTypeOfferingSet><item><instanceType>p5.4xlarge</instanceType><location>us-east-1a</location></item></instanceTypeOfferingSet></Response>"
				case form.Get("Action") == "DescribeInstances":
					pages++
					if pages == 1 {
						body = "<Response><nextToken>page-2</nextToken></Response>"
					} else if tc.repeat {
						body = "<Response><nextToken>page-2</nextToken></Response>"
					} else {
						body = "<Response><reservationSet><item><instancesSet><item><instanceId>i-other</instanceId><instanceType>p5.4xlarge</instanceType></item><item><instanceId>i-spot</instanceId><instanceType>p5.4xlarge</instanceType><instanceLifecycle>spot</instanceLifecycle></item></instancesSet></item></reservationSet></Response>"
					}
				case form.Get("Action") == "DescribeInstanceTypes":
					body = "<Response><instanceTypeSet><item><instanceType>p5.4xlarge</instanceType><vCpuInfo><defaultVCpus>16</defaultVCpus></vCpuInfo><gpuInfo><gpus><item><name>H100</name><count>1</count></item></gpus></gpuInfo></item></instanceTypeSet></Response>"
				default:
					t.Fatalf("unexpected read %s %v", r.URL, form)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			l, err := NewLauncherWithTransport(p, aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
				return aws.Credentials{AccessKeyID: "fixture", SecretAccessKey: "fixture"}, nil
			}), tr)
			if err != nil {
				t.Fatal(err)
			}
			facts, err := l.ObserveSupply(t.Context())
			now := time.Now()
			s := provisioning.Snapshot{Version: provisioning.Version, Scope: provisioning.Scope{Provider: "aws", Profile: "profile", Placement: "region", Epoch: 1}, ObservedAt: now, ExpiresAt: now.Add(time.Minute), Facts: facts, Failed: err != nil}
			if got := s.Reason(s.Scope, now) == ""; got != tc.ready {
				t.Fatalf("ready=%v facts=%+v err=%v", got, facts, err)
			}
			if tc.repeat && err == nil {
				t.Fatal("repeated cursor accepted")
			}
		})
	}
}

// Plan 38 M5: a whole p5.48xlarge is one 8-GPU worker. Quota is spent in its 192 vCPUs, so a
// 384-vCPU P quota with one machine running leaves exactly one more; a profile that declares
// a different set than the type's 8 GPUs is refused rather than half-used.
func TestSupplyCountsAWholeEightGPUMachine(t *testing.T) {
	for _, tc := range []struct {
		name     string
		declared int
		machines int64
		ok       bool
	}{{"eight of eight", 8, 1, true}, {"declares four of eight", 4, 0, false}} {
		t.Run(tc.name, func(t *testing.T) {
			p := launchProfile()
			p.InstanceType = "p5.48xlarge"
			p.GPU = appspec.GPU{Type: "H100", Count: tc.declared}
			p.GPUProfilePath = "/etc/semaphore/gpu-profile.json"
			p.GPUProfileSHA256 = strings.Repeat("b", 64)
			p.AvailabilityZone = "us-east-1a"
			tr := supplyTransport(func(r *http.Request) (*http.Response, error) {
				raw, _ := io.ReadAll(r.Body)
				form, _ := url.ParseQuery(string(raw))
				body := ""
				switch {
				case strings.HasPrefix(r.URL.Host, "sts."):
					body = "<GetCallerIdentityResponse><GetCallerIdentityResult><Account>012345678901</Account></GetCallerIdentityResult></GetCallerIdentityResponse>"
				case strings.HasPrefix(r.URL.Host, "servicequotas."):
					body = `{"Quota":{"Value":384,"QuotaCode":"L-417A185B","ServiceCode":"ec2"}}`
				case form.Get("Action") == "DescribeImages":
					body = "<Response><imagesSet><item><imageId>ami-0abc</imageId><imageOwnerId>012345678901</imageOwnerId><imageState>available</imageState><isPublic>false</isPublic><architecture>x86_64</architecture></item></imagesSet></Response>"
				case form.Get("Action") == "DescribeInstanceTypeOfferings":
					body = "<Response><instanceTypeOfferingSet><item><instanceType>p5.48xlarge</instanceType><location>us-east-1a</location></item></instanceTypeOfferingSet></Response>"
				case form.Get("Action") == "DescribeInstances":
					body = "<Response><reservationSet><item><instancesSet><item><instanceId>i-other</instanceId><instanceType>p5.48xlarge</instanceType></item></instancesSet></item></reservationSet></Response>"
				case form.Get("Action") == "DescribeInstanceTypes":
					body = "<Response><instanceTypeSet><item><instanceType>p5.48xlarge</instanceType><vCpuInfo><defaultVCpus>192</defaultVCpus></vCpuInfo><gpuInfo><gpus><item><name>H100</name><count>8</count></item></gpus></gpuInfo></item></instanceTypeSet></Response>"
				default:
					t.Fatalf("unexpected read %s %v", r.URL, form)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			l, err := NewLauncherWithTransport(p, aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
				return aws.Credentials{AccessKeyID: "fixture", SecretAccessKey: "fixture"}, nil
			}), tr)
			if err != nil {
				t.Fatal(err)
			}
			facts, err := l.ObserveSupply(t.Context())
			if (err == nil) != tc.ok || facts.AvailableMachines != tc.machines {
				t.Fatalf("facts=%+v err=%v", facts, err)
			}
			if tc.ok && facts.Quota != provisioning.Ready {
				t.Fatalf("quota %v", facts.Quota)
			}
		})
	}
}

func TestStockImagePublisher(t *testing.T) {
	p := launchProfile()
	const amazon = "137112412989"
	const name = "al2023-ami-2023.12.20261217.0-kernel-6.18-x86_64"
	if p.acceptsPublisher(amazon, name, true) || !p.acceptsPublisher(p.Account, "custom", false) {
		t.Fatal("baked image ownership")
	}
	p.AgentURL = "https://get.example.test/agent"
	if !p.acceptsPublisher(amazon, name, true) || p.acceptsPublisher(p.Account, name, true) || p.acceptsPublisher(amazon, "other", true) || p.acceptsPublisher(amazon, name, false) {
		t.Fatal("stock image ownership")
	}
	p.GPU.Count = 1
	if p.acceptsPublisher(amazon, name, true) {
		t.Fatal("GPU accepted stock image")
	}
}
