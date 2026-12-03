package ec2prov

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type buildDispatchFixture struct{ state appdir.BuildVMDispatch }

func (j *buildDispatchFixture) AdmitBuildVMDispatch(context.Context, appdir.BuildJob, string) error {
	if j.state != appdir.BuildVMUndispatched {
		return appdir.ErrStateConflict
	}
	j.state = appdir.BuildVMDispatched
	return nil
}

func (j *buildDispatchFixture) ReadBuildVMDispatch(context.Context, string) (appdir.BuildVMDispatch, error) {
	return j.state, nil
}

func (j *buildDispatchFixture) FenceBuildVMDispatch(context.Context, string) (appdir.BuildVMDispatch, error) {
	if j.state == appdir.BuildVMUndispatched {
		j.state = appdir.BuildVMFenced
	}
	return j.state, nil
}

func (j *buildDispatchFixture) RejectBuildVMDispatch(context.Context, string) error {
	j.state = appdir.BuildVMRejected
	return nil
}

func TestBuildExecutorRecoversLostCreateAndConfirmsChildren(t *testing.T) {
	ctx := t.Context()
	profile := BuildVMProfile{Account: "012345678901", Region: "us-east-1", Image: "ami-fixture",
		Subnet: "subnet-builder", SecurityGroup: "sg-builder", RootDevice: "/dev/sda1", Namespace: "fixture"}
	journal := &buildDispatchFixture{}
	creds := aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{AccessKeyID: launcherKey, SecretAccessKey: launcherSecret, SessionToken: launcherToken}, nil
	})
	job := appdir.BuildJob{ID: "bld_" + strings.Repeat("a", 64), Fence: 1}
	attempt := job.ID + "-f1"
	cluster := "plan29-build-fixture"
	token := digest([]byte(cluster + "/" + attempt))
	const ref = "i-0123456789abcdef0"
	visible, volume := "", false
	starts, terminations, volumeDeletes := 0, 0, 0
	transport := &ec2Stub{reply: func(form url.Values) (int, string, error) {
		switch form.Get("Action") {
		case "RunInstances":
			starts++
			if journal.state != appdir.BuildVMDispatched {
				t.Fatal("request sent before durable admission")
			}
			for key, expected := range map[string]string{
				"ClientToken": token, "ImageId": profile.Image, "MinCount": "1", "MaxCount": "1",
				"InstanceType": buildVMInstanceType, "MetadataOptions.HttpEndpoint": "disabled",
				"NetworkInterface.1.SecurityGroupId.1": profile.SecurityGroup, "NetworkInterface.1.SubnetId": profile.Subnet,
				"NetworkInterface.1.AssociatePublicIpAddress": "false", "NetworkInterface.1.DeleteOnTermination": "true",
				"BlockDeviceMapping.1.Ebs.Encrypted": "true", "BlockDeviceMapping.1.Ebs.VolumeSize": "40",
				"BlockDeviceMapping.1.Ebs.DeleteOnTermination": "true", "TagSpecification.2.ResourceType": "volume",
				"TagSpecification.3.ResourceType": "network-interface",
			} {
				if form.Get(key) != expected {
					t.Fatalf("RunInstances %s = %q, want %q", key, form.Get(key), expected)
				}
			}
			for _, key := range []string{"IamInstanceProfile.Arn", "IamInstanceProfile.Name", "KeyName", "UserData"} {
				if form.Has(key) {
					t.Fatalf("build VM received %s", key)
				}
			}
			return 0, "", errors.New("fixture lost launch reply")
		case "DescribeInstances":
			if form.Get("Filter.3.Name") != "client-token" || form.Get("Filter.3.Value.1") != token ||
				form.Get("Filter.1.Value.1") != cluster || form.Get("Filter.2.Value.1") != token {
				t.Fatal("instance read was not bound to the exact build attempt")
			}
			if visible == "" {
				return 200, "<DescribeInstancesResponse/>", nil
			}
			if form.Get("NextToken") == "" {
				return 200, "<DescribeInstancesResponse><nextToken>second</nextToken></DescribeInstancesResponse>", nil
			}
			return 200, fmt.Sprintf(`<DescribeInstancesResponse><reservationSet><item><ownerId>%s</ownerId>
<instancesSet><item><instanceId>%s</instanceId><instanceState><name>%s</name></instanceState><imageId>%s</imageId>
<instanceType>%s</instanceType><subnetId>%s</subnetId><groupSet><item><groupId>%s</groupId></item></groupSet>
<tagSet><item><key>%s</key><value>%s</value></item><item><key>%s</key><value>%s</value></item></tagSet>
</item></instancesSet></item></reservationSet></DescribeInstancesResponse>`, profile.Account, ref, visible, profile.Image,
				buildVMInstanceType, profile.Subnet, profile.SecurityGroup, allocationTagKey, token, clusterTagKey, cluster), nil
		case "TerminateInstances":
			if form.Get("InstanceId.1") != ref {
				t.Fatal("unrelated instance was terminated")
			}
			terminations++
			return 200, "<TerminateInstancesResponse/>", nil
		case "DescribeVolumes":
			if volume {
				return 200, "<DescribeVolumesResponse><volumeSet><item><volumeId>vol-0123456789abcdef0</volumeId><status>available</status></item></volumeSet></DescribeVolumesResponse>", nil
			}
		case "DeleteVolume":
			volumeDeletes++
		case "DescribeNetworkInterfaces", "DescribeAddresses":
		default:
			t.Fatalf("unexpected EC2 operation %s", form.Get("Action"))
		}
		return 200, "<Response/>", nil
	}}
	newExecutor := func() *BuildExecutor {
		t.Helper()
		adapter, err := NewBuildExecutor(profile, journal, creds, transport)
		if err != nil {
			t.Fatal(err)
		}
		return adapter
	}
	adapter := newExecutor()
	if got, err := adapter.Start(ctx, job, attempt); err == nil || got.State != "unknown" {
		t.Fatal("lost create reply was treated as definitive", got, err)
	}
	adapter = newExecutor()
	if got, err := adapter.Stop(ctx, attempt); err != nil || got.State != "unknown" || terminations != 0 {
		t.Fatal("empty inventory released an outstanding dispatch", got, err)
	}
	visible = "running"
	if got, err := adapter.Inspect(ctx, attempt); err != nil || got.State != "running" || got.Handle != ref {
		t.Fatal("readback did not recover the original instance", got, err)
	}
	if got, err := adapter.Stop(ctx, attempt); err != nil || got.State != "unknown" || terminations != 1 {
		t.Fatal("terminate reply was treated as cleanup", got, err)
	}
	visible, volume = "terminated", true
	if got, err := adapter.Stop(ctx, attempt); err != nil || got.State != "unknown" || volumeDeletes != 1 {
		t.Fatal("remaining scratch did not hold cleanup", got, err)
	}
	volume = false
	if got, err := adapter.Stop(ctx, attempt); err != nil || got.State != "stopped" || got.Handle != ref || starts != 1 {
		t.Fatal("exact termination and cleanup were not confirmed", got, err)
	}
}

func TestBuildExecutorFencedAndDefinitiveRejection(t *testing.T) {
	profile := BuildVMProfile{Account: "012345678901", Region: "us-east-1", Image: "ami-fixture",
		Subnet: "subnet-builder", SecurityGroup: "sg-builder", RootDevice: "/dev/sda1", Namespace: "fixture"}
	journal := &buildDispatchFixture{}
	creds := aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{AccessKeyID: launcherKey, SecretAccessKey: launcherSecret, SessionToken: launcherToken}, nil
	})
	transport := &ec2Stub{reply: func(form url.Values) (int, string, error) {
		if form.Get("Action") != "RunInstances" {
			t.Fatalf("unexpected EC2 operation %s", form.Get("Action"))
		}
		return http.StatusBadRequest, "<Response><Errors><Error><Code>InsufficientInstanceCapacity</Code></Error></Errors></Response>", nil
	}}
	adapter, err := NewBuildExecutor(profile, journal, creds, transport)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	job := appdir.BuildJob{ID: "bld_" + strings.Repeat("a", 64), Fence: 1}
	attempt := job.ID + "-f1"
	if got, err := adapter.Stop(ctx, attempt); err != nil || got.State != "stopped" {
		t.Fatal(got, err)
	}
	if _, err := adapter.Start(ctx, job, attempt); !errors.Is(err, appdir.ErrStateConflict) || len(transport.requests) != 0 {
		t.Fatal("fenced build sent a create request", err)
	}
	journal.state = appdir.BuildVMUndispatched
	if got, err := adapter.Start(ctx, job, attempt); err != nil || got.State != "stopped" || journal.state != appdir.BuildVMRejected {
		t.Fatal("explicit capacity refusal did not settle", got, err)
	}
}
