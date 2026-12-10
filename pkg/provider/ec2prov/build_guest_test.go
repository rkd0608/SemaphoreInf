package ec2prov

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"golang.org/x/crypto/ssh"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func TestBuildGuestPinsPrivateVMAndConsoleHostKey(t *testing.T) {
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	for _, failure := range []string{"", "foreign-console", "duplicate-key", "public-interface", "metadata", "iam"} {
		t.Run(failure, func(t *testing.T) {
			profile := BuildVMProfile{Account: "012345678901", Region: "us-east-1", Image: "ami-fixture", Subnet: "subnet-fixture", SecurityGroup: "sg-fixture", RootDevice: "/dev/sda1", Namespace: "fixture"}
			const handle = "i-0123456789abcdef0"
			attempt := "bld_" + strings.Repeat("a", 64) + "-f1"
			cluster := "plan29-build-fixture"
			token := digest([]byte(cluster + "/" + attempt))
			transport := &ec2Stub{reply: func(form url.Values) (int, string, error) {
				switch form.Get("Action") {
				case "DescribeInstances":
					metadata, iam, network := "disabled", "", ""
					if failure == "metadata" {
						metadata = "enabled"
					}
					if failure == "iam" {
						iam = "<iamInstanceProfile><arn>foreign</arn></iamInstanceProfile>"
					}
					if failure == "public-interface" {
						network = "<networkInterfaceSet><item><association><publicIp>203.0.113.1</publicIp></association></item></networkInterfaceSet>"
					}
					return 200, fmt.Sprintf(`<DescribeInstancesResponse><reservationSet><item><ownerId>%s</ownerId><instancesSet><item>
<instanceId>%s</instanceId><imageId>%s</imageId><instanceType>c7i.xlarge</instanceType><subnetId>%s</subnetId><privateIpAddress>10.1.2.3</privateIpAddress>
<instanceState><name>running</name></instanceState><groupSet><item><groupId>%s</groupId></item></groupSet>
<tagSet><item><key>%s</key><value>%s</value></item><item><key>%s</key><value>%s</value></item></tagSet>
<metadataOptions><httpEndpoint>%s</httpEndpoint></metadataOptions>%s%s
</item></instancesSet></item></reservationSet></DescribeInstancesResponse>`, profile.Account, handle, profile.Image, profile.Subnet, profile.SecurityGroup, allocationTagKey, token, clusterTagKey, cluster, metadata, iam, network), nil
				case "GetConsoleOutput":
					if form.Get("InstanceId") != handle || form.Get("Latest") != "true" {
						t.Fatal("unscoped console read")
					}
					target := handle
					if failure == "foreign-console" {
						target = "i-fffffffffffffffff"
					}
					line := "SEMA_BUILD_HOST_KEY=" + string(ssh.MarshalAuthorizedKey(key))
					if failure == "duplicate-key" {
						line += line
					}
					return 200, fmt.Sprintf("<GetConsoleOutputResponse><instanceId>%s</instanceId><output>%s</output></GetConsoleOutputResponse>", target, base64.StdEncoding.EncodeToString([]byte(line))), nil
				default:
					t.Fatalf("unexpected operation %s", form.Get("Action"))
					return 0, "", nil
				}
			}}
			creds := aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
				return aws.Credentials{AccessKeyID: launcherKey, SecretAccessKey: launcherSecret, SessionToken: launcherToken}, nil
			})
			executor, err := NewBuildExecutor(profile, &buildDispatchFixture{state: appdir.BuildVMDispatched}, creds, transport)
			if err != nil {
				t.Fatal(err)
			}
			address, found, err := executor.guestEndpoint(t.Context(), appdir.BuildExecution{AttemptID: attempt, Handle: handle})
			if failure != "" {
				if err == nil {
					t.Fatal("unsafe guest endpoint accepted", failure)
				}
				return
			}
			if err != nil || address != "10.1.2.3" || string(found.Marshal()) != string(key.Marshal()) {
				t.Fatal("guest identity differs", address, err)
			}
		})
	}
}
