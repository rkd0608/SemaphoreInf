package ec2prov

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
)

var roleName = regexp.MustCompile(`^[\w+=,.@-]{1,64}$`)

// InstanceRoleCredentials reads the instance's IAM role credentials from IMDSv2, so a control
// plane on EC2 never needs an access key copied to the instance. The cache refreshes them
// five minutes before they expire.
func InstanceRoleCredentials() aws.CredentialsProvider {
	identity, _ := newInstanceIdentity(imdsOrigin)
	return identity.RoleCredentials()
}

func (m *InstanceIdentity) RoleCredentials() aws.CredentialsProvider {
	return aws.NewCredentialsCache(aws.CredentialsProviderFunc(m.retrieveRole), func(o *aws.CredentialsCacheOptions) {
		o.ExpiryWindow = 5 * time.Minute
	})
}

func (m *InstanceIdentity) retrieveRole(ctx context.Context) (aws.Credentials, error) {
	token, err := m.session(ctx)
	if err != nil {
		return aws.Credentials{}, err
	}
	role, err := m.request(ctx, http.MethodGet, "/latest/meta-data/iam/security-credentials/", token)
	if err != nil || !roleName.MatchString(role) {
		return aws.Credentials{}, errors.New("instance role is not available")
	}
	raw, err := m.request(ctx, http.MethodGet, "/latest/meta-data/iam/security-credentials/"+role, token)
	if err != nil {
		return aws.Credentials{}, err
	}
	var creds struct {
		Code            string    `json:"Code"`
		AccessKeyID     string    `json:"AccessKeyId"`
		SecretAccessKey string    `json:"SecretAccessKey"`
		Token           string    `json:"Token"`
		Expiration      time.Time `json:"Expiration"`
	}
	if err := json.Unmarshal([]byte(raw), &creds); err != nil || creds.Code != "Success" || creds.AccessKeyID == "" ||
		creds.SecretAccessKey == "" || creds.Token == "" || !time.Now().Before(creds.Expiration) {
		return aws.Credentials{}, errors.New("instance role credentials are unavailable")
	}
	return aws.Credentials{
		AccessKeyID: creds.AccessKeyID, SecretAccessKey: creds.SecretAccessKey, SessionToken: creds.Token,
		Source: "EC2InstanceRole", CanExpire: true, Expires: creds.Expiration,
	}, nil
}
