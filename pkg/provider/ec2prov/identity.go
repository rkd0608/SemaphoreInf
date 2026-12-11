// Package ec2prov verifies EC2 worker identity against the control plane's launch profile.
package ec2prov

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

const bindingHeader = "X-Semaphore-Worker-Binding"

var (
	regionName   = regexp.MustCompile(`^[a-z]{2}-[a-z]+-[0-9]+$`)
	accountID    = regexp.MustCompile(`^[0-9]{12}$`)
	instanceID   = regexp.MustCompile(`^i-[0-9a-f]{17}$`)
	emptyPayload = digest(nil)
)

// Profile is the pinned private worker launch profile. SecurityGroup is the only security group
// a worker may carry; it must allow no inbound except gateway ingress and default-deny egress
// except the control plane and artifact store. The instance must require IMDSv2 with a hop
// limit of 1, so containers behind a bridge cannot reach instance metadata.
type Profile struct {
	Region           string `json:"region"`
	AvailabilityZone string `json:"availability_zone,omitempty"`
	Account          string `json:"account"`
	Image            string `json:"image"`
	InstanceType     string `json:"instance_type"`
	Subnet           string `json:"subnet"`
	VPC              string `json:"vpc"`
	InstanceProfile  string `json:"instance_profile"`
	SecurityGroup    string `json:"security_group"`
}

func (p Profile) validate() error {
	if !regionName.MatchString(p.Region) || !accountID.MatchString(p.Account) || p.Image == "" ||
		p.InstanceType == "" || p.Subnet == "" || p.VPC == "" || p.InstanceProfile == "" ||
		!strings.HasPrefix(p.SecurityGroup, "sg-") {
		return errors.New("EC2 requires account, region, AMI, instance type, subnet, VPC, instance profile and security group")
	}
	if p.AvailabilityZone != "" && (p.AvailabilityZone == p.Region ||
		!strings.HasPrefix(p.AvailabilityZone, p.Region) || !safeID.MatchString(p.AvailabilityZone)) {
		return errors.New("EC2 availability zone must belong to the configured region")
	}
	return nil
}

type IdentityVerifier struct {
	profile     Profile
	ingressPort int
	iceUDPPort  int
	credentials aws.CredentialsProvider
	http        *http.Client
}

func NewIdentityVerifier(profile Profile, credentials aws.CredentialsProvider, ingressPort, iceUDPPort int) (*IdentityVerifier, error) {
	if err := profile.validate(); err != nil {
		return nil, err
	}
	if credentials == nil {
		return nil, errors.New("EC2 enrollment requires observer credentials")
	}
	if ingressPort < 1 || ingressPort > 65535 || iceUDPPort < 0 || iceUDPPort > 65535 || iceUDPPort == ingressPort {
		return nil, errors.New("EC2 enrollment requires valid ingress and optional ICE UDP ports")
	}
	return &IdentityVerifier{profile: profile, ingressPort: ingressPort, iceUDPPort: iceUDPPort, credentials: credentials, http: &http.Client{
		Timeout:       12 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// SignWorkerProof is run on the host agent with the EC2 instance identity role credentials.
func SignWorkerProof(ctx context.Context, region string, q appdir.WorkerChallenge, credentials aws.Credentials) (string, error) {
	if !regionName.MatchString(region) || credentials.SessionToken == "" {
		return "", errors.New("EC2 worker proof requires a region and temporary instance identity credentials")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		stsOrigin(region)+"/?Action=GetCallerIdentity&Version=2011-06-15&X-Amz-Expires=60", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set(bindingHeader, digest(q.Binding()))
	signed, _, err := v4.NewSigner().PresignHTTP(ctx, credentials, req, emptyPayload, "sts", region, time.Now())
	if err != nil {
		return "", errors.New("could not sign worker proof")
	}
	return signed, nil
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func stsOrigin(region string) string { return "https://sts." + region + ".amazonaws.com" }

func (v *IdentityVerifier) VerifyWorker(ctx context.Context, q appdir.WorkerChallenge, proof string) (appdir.WorkerRoute, error) {
	if !instanceID.MatchString(q.ProviderRef) || !time.Now().Before(q.ExpiresAt) {
		return appdir.WorkerRoute{}, errors.New("invalid EC2 allocation or expired challenge")
	}
	p := v.profile
	if q.ProfileID != "" && q.ProfileID != profileID(p.Image, p.InstanceType, p.Subnet, p.SecurityGroup, p.InstanceProfile) {
		return appdir.WorkerRoute{}, errors.New("worker allocation does not match the registered EC2 identity profile")
	}
	req, err := workerSTSRequest(ctx, v.profile.Region, q, proof, time.Now())
	if err != nil {
		return appdir.WorkerRoute{}, err
	}
	var caller struct {
		Result struct{ Account, Arn string } `xml:"GetCallerIdentityResult"`
	}
	if err := v.fetchXML(req, &caller); err != nil {
		return appdir.WorkerRoute{}, err
	}
	expected := "arn:aws:sts::" + v.profile.Account + ":assumed-role/aws:ec2-instance/" + q.ProviderRef
	if caller.Result.Account != v.profile.Account || caller.Result.Arn != expected {
		return appdir.WorkerRoute{}, errors.New("STS principal does not match the allocated instance identity")
	}
	host, err := v.describe(ctx, q.ProviderRef)
	if err != nil {
		return appdir.WorkerRoute{}, err
	}
	return appdir.WorkerRoute{Host: host, IngressPort: v.ingressPort, ICEUDPPort: v.iceUDPPort}, nil
}

func workerSTSRequest(ctx context.Context, region string, q appdir.WorkerChallenge, proof string, now time.Time) (*http.Request, error) {
	u, err := url.Parse(proof)
	if err != nil || u.Scheme != "https" || "https://"+u.Host != stsOrigin(region) || u.Path != "/" ||
		u.RawPath != "" || u.User != nil || u.Fragment != "" {
		return nil, errors.New("invalid worker STS origin")
	}
	params, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(params) != 9 {
		return nil, errors.New("invalid worker STS parameters")
	}
	for _, name := range []string{"Action", "Version", "X-Amz-Algorithm", "X-Amz-Credential", "X-Amz-Date", "X-Amz-Expires", "X-Amz-Security-Token", "X-Amz-Signature", "X-Amz-SignedHeaders"} {
		if len(params[name]) != 1 || params.Get(name) == "" {
			return nil, errors.New("invalid worker STS parameters")
		}
	}
	when, err := time.Parse("20060102T150405Z", params.Get("X-Amz-Date"))
	expires, ttlErr := strconv.Atoi(params.Get("X-Amz-Expires"))
	if err != nil || ttlErr != nil || expires != 60 || when.After(now.Add(5*time.Second)) ||
		!now.Before(when.Add(time.Minute)) || params.Get("Action") != "GetCallerIdentity" ||
		params.Get("Version") != "2011-06-15" || params.Get("X-Amz-Algorithm") != "AWS4-HMAC-SHA256" ||
		params.Get("X-Amz-SignedHeaders") != "host;"+strings.ToLower(bindingHeader) {
		return nil, errors.New("invalid or expired worker STS proof")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, proof, nil)
	if err != nil {
		return nil, errors.New("invalid worker STS request")
	}
	req.Header.Set(bindingHeader, digest(q.Binding()))
	return req, nil
}

func (v *IdentityVerifier) describe(ctx context.Context, id string) (string, error) {
	query := url.Values{"Action": {"DescribeInstances"}, "Version": {"2016-11-15"}, "InstanceId.1": {id}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://ec2."+v.profile.Region+".amazonaws.com/?"+query.Encode(), nil)
	if err != nil {
		return "", errors.New("invalid EC2 observer request")
	}
	credentials, err := v.credentials.Retrieve(ctx)
	if err != nil {
		return "", errors.New("EC2 observer credentials unavailable")
	}
	if err := v4.NewSigner().SignHTTP(ctx, credentials, req, emptyPayload, "ec2", v.profile.Region, time.Now()); err != nil {
		return "", errors.New("could not sign EC2 observer request")
	}
	var out struct {
		Reservations []struct {
			Owner     string `xml:"ownerId"`
			Instances []struct {
				ID        string `xml:"instanceId"`
				Image     string `xml:"imageId"`
				Type      string `xml:"instanceType"`
				Subnet    string `xml:"subnetId"`
				Zone      string `xml:"placement>availabilityZone"`
				VPC       string `xml:"vpcId"`
				PrivateIP string `xml:"privateIpAddress"`
				PublicIP  string `xml:"ipAddress"`
				State     string `xml:"instanceState>name"`
				Profile   string `xml:"iamInstanceProfile>arn"`
				Groups    []struct {
					ID string `xml:"groupId"`
				} `xml:"groupSet>item"`
				Metadata struct {
					Tokens   string `xml:"httpTokens"`
					HopLimit int    `xml:"httpPutResponseHopLimit"`
					Endpoint string `xml:"httpEndpoint"`
				} `xml:"metadataOptions"`
				Interfaces []struct {
					PublicIP string `xml:"association>publicIp"`
				} `xml:"networkInterfaceSet>item"`
			} `xml:"instancesSet>item"`
		} `xml:"reservationSet>item"`
	}
	if err := v.fetchXML(req, &out); err != nil {
		return "", err
	}
	if len(out.Reservations) != 1 || out.Reservations[0].Owner != v.profile.Account || len(out.Reservations[0].Instances) != 1 {
		return "", errors.New("EC2 observer returned no unique instance in the expected account")
	}
	i := out.Reservations[0].Instances[0]
	ip, ipErr := netip.ParseAddr(i.PrivateIP)
	if i.ID != id || i.Image != v.profile.Image || i.Type != v.profile.InstanceType || i.Subnet != v.profile.Subnet ||
		i.VPC != v.profile.VPC || i.Profile != v.profile.InstanceProfile || i.State != "running" ||
		(v.profile.AvailabilityZone != "" && i.Zone != v.profile.AvailabilityZone) ||
		i.PublicIP != "" || ipErr != nil || !ip.Is4() || !ip.IsPrivate() {
		return "", errors.New("EC2 instance does not match the private worker launch profile")
	}
	if len(i.Groups) != 1 || i.Groups[0].ID != v.profile.SecurityGroup {
		return "", errors.New("EC2 instance is not in exactly the pinned worker security group")
	}
	if i.Metadata.Tokens != "required" || i.Metadata.HopLimit != 1 || i.Metadata.Endpoint != "enabled" {
		return "", errors.New("EC2 instance metadata must require IMDSv2 with a hop limit of 1")
	}
	for _, nic := range i.Interfaces {
		if nic.PublicIP != "" {
			return "", errors.New("EC2 worker network interface has a public address")
		}
	}
	return ip.String(), nil
}

func (v *IdentityVerifier) fetchXML(req *http.Request, out any) error {
	resp, err := v.http.Do(req)
	if err != nil {
		return errors.New("provider identity request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	const limit = 256 << 10
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if resp.StatusCode != http.StatusOK || err != nil || len(raw) > limit || xml.Unmarshal(raw, out) != nil {
		return errors.New("invalid provider identity response")
	}
	return nil
}

// LaunchProfile identifies the exact profile this read-only verifier observes.
func (v *IdentityVerifier) LaunchProfile() (string, string) {
	p := v.profile
	return profileID(p.Image, p.InstanceType, p.Subnet, p.SecurityGroup, p.InstanceProfile), p.Account + "/" + p.Region + "/" + p.Subnet
}
