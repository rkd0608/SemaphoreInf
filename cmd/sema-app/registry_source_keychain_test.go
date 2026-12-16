package main

import (
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
)

func TestSourceKeychainSendsECRLoginOnlyToECR(t *testing.T) {
	ecr := &authn.Basic{Username: "AWS", Password: "token"}
	chain := sourceKeychain{ecr: ecr}
	cases := []struct {
		image string
		ecr   bool
	}{
		{"014498623375.dkr.ecr.eu-north-1.amazonaws.com/prod-fixtures@sha256:" + zeros, true},
		{"docker.io/vllm/vllm-openai@sha256:" + zeros, false},
		{"ghcr.io/org/app@sha256:" + zeros, false},
		{"dkr.ecr.eu-north-1.amazonaws.com.evil.example/x@sha256:" + zeros, false},
	}
	for _, c := range cases {
		ref, err := name.NewDigest(c.image)
		if err != nil {
			t.Fatal(err)
		}
		got, err := chain.Resolve(ref.Context())
		if err != nil {
			t.Fatal(err)
		}
		if (got == ecr) != c.ecr {
			t.Errorf("%s: ECR login used=%v, want %v", c.image, got == ecr, c.ecr)
		}
		if !c.ecr && got != authn.Anonymous {
			t.Errorf("%s: want anonymous pull", c.image)
		}
	}
}

func TestSourceKeychainWithoutECRIsAnonymous(t *testing.T) {
	ref, _ := name.NewDigest("014498623375.dkr.ecr.eu-north-1.amazonaws.com/x@sha256:" + zeros)
	if got, _ := (sourceKeychain{}).Resolve(ref.Context()); got != authn.Anonymous {
		t.Fatal("no ECR login configured must pull anonymously")
	}
}

const zeros = "0000000000000000000000000000000000000000000000000000000000000000"
