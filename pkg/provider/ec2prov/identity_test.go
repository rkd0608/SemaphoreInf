package ec2prov

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type identityTransport func(*http.Request) (*http.Response, error)

// workerNetworkXML is the pinned network placement: one security group, IMDSv2 with hop limit
// 1, and a private interface. Tests replace it to model a drifted launch.
var workerNetworkXML = pinnedNetworkXML

const pinnedNetworkXML = "<groupSet><item><groupId>sg-worker</groupId></item></groupSet>" +
	"<metadataOptions><httpTokens>required</httpTokens><httpPutResponseHopLimit>1</httpPutResponseHopLimit><httpEndpoint>enabled</httpEndpoint></metadataOptions>" +
	"<networkInterfaceSet><item><privateIpAddress>10.1.2.3</privateIpAddress></item></networkInterfaceSet>"

func (f identityTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestEC2WorkerProofBindsChallengeAndChecksLaunchProfile(t *testing.T) {
	creds := aws.Credentials{AccessKeyID: "fixture", SecretAccessKey: "fixture-secret", SessionToken: "fixture-session"}
	profile := Profile{
		Region: "us-east-1", Account: "012345678901", Image: "ami-1", InstanceType: "p5.4xlarge",
		Subnet: "subnet-1", VPC: "vpc-1", InstanceProfile: "arn:aws:iam::012345678901:instance-profile/worker", SecurityGroup: "sg-worker",
	}
	verifier, err := NewIdentityVerifier(profile, aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return creds, nil
	}), 18443, 18500)
	if err != nil {
		t.Fatal(err)
	}
	q := appdir.WorkerChallenge{
		Allocation: "allocation-one", ProviderRef: "i-0123456789abcdef0", Nonce: "challenge", PublicKey: "fixture-key",
		ExpiresAt: time.Now().Add(time.Minute),
		ProfileID: profileID(profile.Image, profile.InstanceType, profile.Subnet, profile.SecurityGroup, profile.InstanceProfile),
	}
	proof, err := SignWorkerProof(t.Context(), profile.Region, q, creds)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	wrongIdentity, wrongProfile := false, false
	verifier.http.Transport = identityTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		var raw string
		switch req.URL.Hostname() {
		case "sts.us-east-1.amazonaws.com":
			if req.Header.Get(bindingHeader) != digest(q.Binding()) {
				return &http.Response{StatusCode: 403, Body: io.NopCloser(strings.NewReader(""))}, nil
			}
			instance := q.ProviderRef
			if wrongIdentity {
				instance = "i-00000000000000000"
			}
			raw = fmt.Sprintf("<GetCallerIdentityResponse><GetCallerIdentityResult><Account>%s</Account><Arn>arn:aws:sts::%s:assumed-role/aws:ec2-instance/%s</Arn></GetCallerIdentityResult></GetCallerIdentityResponse>", profile.Account, profile.Account, instance)
		case "ec2.us-east-1.amazonaws.com":
			if req.URL.Query().Get("InstanceId.1") != q.ProviderRef || req.Header.Get("Authorization") == "" {
				t.Fatal("independent EC2 lookup was not signed for the allocated instance")
			}
			kind := profile.InstanceType
			if wrongProfile {
				kind = "p5.48xlarge"
			}
			raw = fmt.Sprintf("<DescribeInstancesResponse><reservationSet><item><ownerId>%s</ownerId><instancesSet><item><instanceId>%s</instanceId><imageId>%s</imageId><instanceType>%s</instanceType><subnetId>%s</subnetId><vpcId>%s</vpcId><privateIpAddress>10.1.2.3</privateIpAddress><instanceState><name>running</name></instanceState><iamInstanceProfile><arn>%s</arn></iamInstanceProfile>"+workerNetworkXML+"</item></instancesSet></item></reservationSet></DescribeInstancesResponse>",
				profile.Account, q.ProviderRef, profile.Image, kind, profile.Subnet, profile.VPC, profile.InstanceProfile)
		default:
			t.Fatal("unapproved provider endpoint")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(raw))}, nil
	})
	wantRoute := appdir.WorkerPrivateRoute{Host: "10.1.2.3", IngressPort: 18443, ICEUDPPort: 18500}
	if route, err := verifier.VerifyWorker(t.Context(), q, proof); err != nil || calls != 2 || route != wantRoute {
		t.Fatalf("exact worker profile or route rejected: %+v %v", route, err)
	}
	wrongAllocationProfile := q
	wrongAllocationProfile.ProfileID = "ec2:another-profile"
	if _, err := verifier.VerifyWorker(t.Context(), wrongAllocationProfile, proof); err == nil || calls != 2 {
		t.Fatal("an allocation for another launch profile reached AWS")
	}
	wrongIdentity = true
	if _, err := verifier.VerifyWorker(t.Context(), q, proof); err == nil || calls != 3 {
		t.Fatal("foreign worker identity reached the EC2 observer")
	}
	wrongIdentity, wrongProfile = false, true
	if _, err := verifier.VerifyWorker(t.Context(), q, proof); err == nil || calls != 5 {
		t.Fatal("wrong EC2 launch profile accepted")
	}
	wrongProfile = false
	drifted := map[string]string{
		"another security group":    strings.Replace(pinnedNetworkXML, "sg-worker", "sg-open", 1),
		"an extra security group":   strings.Replace(pinnedNetworkXML, "</groupSet>", "<item><groupId>sg-extra</groupId></item></groupSet>", 1),
		"optional IMDS tokens":      strings.Replace(pinnedNetworkXML, ">required<", ">optional<", 1),
		"a metadata hop limit of 2": strings.Replace(pinnedNetworkXML, "Limit>1<", "Limit>2<", 1),
		"a public interface address": strings.Replace(pinnedNetworkXML, "</privateIpAddress>",
			"</privateIpAddress><association><publicIp>203.0.113.9</publicIp></association>", 1),
	}
	for name, xml := range drifted {
		workerNetworkXML = xml
		if _, err := verifier.VerifyWorker(t.Context(), q, proof); err == nil {
			t.Fatalf("worker with %s accepted", name)
		}
	}
	workerNetworkXML = pinnedNetworkXML
	calls = 5
	changed := q
	changed.Nonce = "another-challenge"
	if _, err := verifier.VerifyWorker(t.Context(), changed, proof); err == nil || calls != 6 {
		t.Fatal("different challenge accepted")
	}
	// ADR-091: a challenge proof cannot stand in for a claim (no nonce), nor the reverse.
	claim := q
	claim.Nonce = ""
	if _, err := verifier.VerifyWorker(t.Context(), claim, proof); err == nil || calls != 7 {
		t.Fatal("a challenge proof was accepted as a claim")
	}
	calls = 6
	u, err := url.Parse(proof)
	if err != nil {
		t.Fatal("invalid fixture proof URL")
	}
	u.Host = "sts.us-east-1.amazonaws.com.example.test"
	if _, err := verifier.VerifyWorker(t.Context(), q, u.String()); err == nil || calls != 6 {
		t.Fatal("forwarded proof to a foreign endpoint")
	}
}
