package main

import (
	"context"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/aws/aws-sdk-go-v2/service/ecr/types"
)

type fakeECR struct {
	calls int
	out   *ecr.GetAuthorizationTokenOutput
	err   error
}

func (f *fakeECR) GetAuthorizationToken(context.Context, *ecr.GetAuthorizationTokenInput, ...func(*ecr.Options)) (*ecr.GetAuthorizationTokenOutput, error) {
	f.calls++
	return f.out, f.err
}

func TestECRAuthUsesOneInstanceRoleTokenUntilItExpires(t *testing.T) {
	expires := time.Date(2026, 11, 22, 20, 0, 0, 0, time.UTC)
	token := base64.StdEncoding.EncodeToString([]byte("AWS:instance-role-password"))
	client := &fakeECR{out: &ecr.GetAuthorizationTokenOutput{AuthorizationData: []types.AuthorizationData{{
		AuthorizationToken: aws.String(token), ExpiresAt: aws.Time(expires),
	}}}}
	auth := newECRAuth(client)
	auth.now = func() time.Time { return expires.Add(-time.Hour) }
	first, err := auth.Authorization()
	if err != nil {
		t.Fatal(err)
	}
	second, err := auth.Authorization()
	if err != nil || first.Username != "AWS" || first.Password != "instance-role-password" || second != first {
		t.Fatalf("auth: %+v %+v %v", first, second, err)
	}
	if client.calls != 1 {
		t.Fatalf("ECR token calls = %d, want one cached call", client.calls)
	}
	// Inside the five-minute renewal window the token is fetched again.
	auth.now = func() time.Time { return expires.Add(-time.Minute) }
	if _, err := auth.Authorization(); err != nil {
		t.Fatal(err)
	}
	if client.calls != 2 {
		t.Fatalf("ECR token calls = %d, want a renewal", client.calls)
	}
}

func TestECRAuthRefusesAnEmptyOrMalformedToken(t *testing.T) {
	empty := &fakeECR{out: &ecr.GetAuthorizationTokenOutput{}}
	if _, err := newECRAuth(empty).Authorization(); err == nil {
		t.Fatal("an empty ECR answer was accepted")
	}
	bad := &fakeECR{out: &ecr.GetAuthorizationTokenOutput{AuthorizationData: []types.AuthorizationData{{
		AuthorizationToken: aws.String(base64.StdEncoding.EncodeToString([]byte("no-separator"))),
	}}}}
	if _, err := newECRAuth(bad).Authorization(); err == nil {
		t.Fatal("a malformed ECR token was accepted")
	}
	failed := &fakeECR{err: errors.New("denied")}
	if _, err := newECRAuth(failed).Authorization(); err == nil {
		t.Fatal("an ECR error was ignored")
	}
}
