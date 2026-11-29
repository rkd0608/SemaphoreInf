package main

import (
	"bytes"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appsecret"
)

func TestOrgSecretKMSSealerConfiguration(t *testing.T) {
	legacy := bytes.Repeat([]byte{7}, 32)
	t.Setenv("SEMA_APP_ORG_SECRET_KMS_KEY_ARN", "")
	if sealer, err := orgSecretKMSSealer(legacy); err != nil || sealer != nil {
		t.Fatalf("no ARN must keep the static key: %v, %v", sealer, err)
	}
	t.Setenv("SEMA_APP_ORG_SECRET_KMS_KEY_ARN", "arn:aws:kms:eu-north-1:111122223333:alias/sema")
	if _, err := orgSecretKMSSealer(legacy); err == nil {
		t.Fatal("an alias was accepted")
	}
	arn := "arn:aws:kms:eu-north-1:111122223333:key/0b7e1f3c-0000-4000-8000-000000000003"
	t.Setenv("SEMA_APP_ORG_SECRET_KMS_KEY_ARN", arn)
	t.Setenv("SEMA_SECRET_KMS_CREDENTIALS", "")
	t.Setenv("SEMA_SECRET_KMS_ACCESS_KEY", "")
	t.Setenv("SEMA_SECRET_KMS_SECRET_KEY", "")
	if _, err := orgSecretKMSSealer(legacy); err == nil {
		t.Fatal("started without KMS credentials")
	}
	t.Setenv("SEMA_SECRET_KMS_CREDENTIALS", "instance-role")
	sealer, err := orgSecretKMSSealer(legacy)
	if err != nil {
		t.Fatal(err)
	}
	k, ok := sealer.(appsecret.KMSSealer)
	if !ok || k.KeyARN != arn || !bytes.Equal(k.Legacy, legacy) || k.Client == nil {
		t.Fatalf("unexpected sealer: %#v", sealer)
	}
}
