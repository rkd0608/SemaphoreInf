package appsecret

import (
	"bytes"
	"testing"
)

func TestSealVersionBindsOrganizationAppAndVersion(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	sealed, err := SealVersion(key, "first", "echo", "example", "v1", "dummy")
	if err != nil || bytes.Contains(sealed, []byte("dummy")) {
		t.Fatalf("seal secret version: %v", err)
	}
	open := func(id [4]string) ([]byte, error) {
		return OpenVersion(key, id[0], id[1], id[2], id[3], sealed)
	}
	if value, err := open([4]string{"first", "echo", "example", "v1"}); err != nil || string(value) != "dummy" {
		t.Fatalf("original identity failed: %v", err)
	}
	for _, wrong := range [][4]string{
		{"other", "echo", "example", "v1"},
		{"first", "other", "example", "v1"},
		{"first", "echo", "other", "v1"},
		{"first", "echo", "example", "v2"},
	} {
		if _, err := open(wrong); err == nil {
			t.Fatalf("ciphertext accepted wrong identity %v", wrong)
		}
	}
}

func TestSealOpenRoundTripAndRefusals(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	auth := RegistryAuth{Server: "registry.example", Username: "u", Token: "secret-token"}
	sealed, err := Seal(key, auth)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("secret-token")) {
		t.Fatal("ciphertext contains the token")
	}
	got, err := Open(key, sealed)
	if err != nil || got != auth {
		t.Fatalf("round trip %+v %v", got, err)
	}
	if _, err := Open(bytes.Repeat([]byte{8}, 32), sealed); err == nil {
		t.Fatal("opened with the wrong operator key")
	}
	sealed[len(sealed)-1] ^= 1
	if _, err := Open(key, sealed); err == nil {
		t.Fatal("opened tampered ciphertext")
	}
	if _, err := Seal(key, RegistryAuth{Server: "x"}); err == nil {
		t.Fatal("sealed incomplete credentials")
	}
	if _, err := Key("abcd"); err == nil {
		t.Fatal("accepted a short operator key")
	}
}
