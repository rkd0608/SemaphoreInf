package ec2prov

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// fakeIMDS serves IMDSv2 only to requests carrying the session token it issued.
func fakeIMDS(t *testing.T, instance string, expires time.Time) (*httptest.Server, *int) {
	t.Helper()
	unauthenticated := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/latest/api/token" {
			if r.Method != http.MethodPut || r.Header.Get("X-aws-ec2-metadata-token-ttl-seconds") == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = io.WriteString(w, "imds-session")
			return
		}
		if r.Header.Get("X-aws-ec2-metadata-token") != "imds-session" {
			unauthenticated++
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/latest/meta-data/instance-id":
			_, _ = io.WriteString(w, instance)
		case "/latest/meta-data/placement/region":
			_, _ = io.WriteString(w, "us-east-1")
		case "/latest/meta-data/identity-credentials/ec2/security-credentials/ec2-instance":
			_, _ = fmt.Fprintf(w, `{"Code":"Success","AccessKeyId":"fixture","SecretAccessKey":"fixture-secret","Token":"fixture-session","Expiration":%q}`,
				expires.UTC().Format(time.RFC3339))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server, &unauthenticated
}

func TestInstanceIdentityProofVerifiesAndRefusesForeignChallenges(t *testing.T) {
	const instance = "i-0123456789abcdef0"
	server, unauthenticated := fakeIMDS(t, instance, time.Now().Add(time.Hour))
	identity, err := newInstanceIdentity(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if got, region, err := identity.Identity(t.Context()); err != nil || got != instance || region != "us-east-1" {
		t.Fatalf("identity: %q %q %v", got, region, err)
	}
	q := appdir.WorkerChallenge{
		Allocation: "allocation-one", ProviderRef: instance, Nonce: "challenge", PublicKey: "fixture-key",
		ExpiresAt: time.Now().Add(time.Minute),
	}
	proof, err := identity.Prove(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	if *unauthenticated != 0 {
		t.Fatal("metadata was requested without an IMDSv2 session")
	}
	profile := Profile{
		Region: "us-east-1", Account: "012345678901", Image: "ami-1", InstanceType: "p5.4xlarge",
		Subnet: "subnet-1", VPC: "vpc-1", InstanceProfile: "arn:aws:iam::012345678901:instance-profile/worker", SecurityGroup: "sg-worker",
	}
	verifier, err := NewIdentityVerifier(profile, aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{AccessKeyID: "observer", SecretAccessKey: "observer-secret"}, nil
	}), 18443, 18500)
	if err != nil {
		t.Fatal(err)
	}
	verifier.http.Transport = identityTransport(func(req *http.Request) (*http.Response, error) {
		var raw string
		switch req.URL.Hostname() {
		case "sts.us-east-1.amazonaws.com":
			// The signed session token must be the instance identity role's.
			if req.Header.Get(bindingHeader) != digest(q.Binding()) || req.URL.Query().Get("X-Amz-Security-Token") != "fixture-session" {
				return &http.Response{StatusCode: 403, Body: io.NopCloser(strings.NewReader(""))}, nil
			}
			raw = fmt.Sprintf("<GetCallerIdentityResponse><GetCallerIdentityResult><Account>%s</Account><Arn>arn:aws:sts::%s:assumed-role/aws:ec2-instance/%s</Arn></GetCallerIdentityResult></GetCallerIdentityResponse>", profile.Account, profile.Account, instance)
		case "ec2.us-east-1.amazonaws.com":
			raw = fmt.Sprintf("<DescribeInstancesResponse><reservationSet><item><ownerId>%s</ownerId><instancesSet><item><instanceId>%s</instanceId><imageId>%s</imageId><instanceType>%s</instanceType><subnetId>%s</subnetId><vpcId>%s</vpcId><privateIpAddress>10.1.2.3</privateIpAddress><instanceState><name>running</name></instanceState><iamInstanceProfile><arn>%s</arn></iamInstanceProfile>"+workerNetworkXML+"</item></instancesSet></item></reservationSet></DescribeInstancesResponse>",
				profile.Account, instance, profile.Image, profile.InstanceType, profile.Subnet, profile.VPC, profile.InstanceProfile)
		default:
			t.Fatal("unapproved provider endpoint")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(raw))}, nil
	})
	if _, err := verifier.VerifyWorker(t.Context(), q, proof); err != nil {
		t.Fatalf("worker-produced proof rejected: %v", err)
	}
	foreign := q
	foreign.ProviderRef = "i-00000000000000000"
	if _, err := identity.Prove(t.Context(), foreign); err == nil {
		t.Fatal("worker signed a challenge naming another instance")
	}
	stale, _ := fakeIMDS(t, instance, time.Now().Add(30*time.Second))
	expiring, err := newInstanceIdentity(stale.URL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := expiring.Prove(t.Context(), q); err == nil {
		t.Fatal("worker signed with nearly expired role credentials")
	}
	for _, base := range []string{"http://169.254.169.254.example.test", "https://127.0.0.1", "http://10.0.0.1"} {
		if _, err := newInstanceIdentity(base); err == nil {
			t.Fatalf("accepted metadata origin %s", base)
		}
	}
}
