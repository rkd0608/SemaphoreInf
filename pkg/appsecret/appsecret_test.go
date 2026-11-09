package appsecret

import (
	"bytes"
	"testing"
)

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
