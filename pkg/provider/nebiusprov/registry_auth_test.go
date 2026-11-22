package nebiusprov

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nebius/gosdk/auth"
)

type tokens struct {
	issued []string
	err    error
}

func (t *tokens) BearerToken(context.Context) (auth.BearerToken, error) {
	if t.err != nil {
		return auth.BearerToken{}, t.err
	}
	tok := "token-" + string(rune('a'+len(t.issued)))
	t.issued = append(t.issued, tok)
	return auth.BearerToken{Token: tok, ExpiresAt: time.Now().Add(time.Hour)}, nil
}

// R6 per-run credentials (user decision 2026-11-22): the controller mirrors images into the
// Nebius registry as its service account, with a fresh short-lived IAM token per registry
// session (username "iam", per Nebius's registry docs), so no static push key exists.
func TestRegistryTokenAuthAsksForAFreshTokenEachTime(t *testing.T) {
	src := &tokens{}
	a := RegistryTokenAuth{Source: src}
	first, err := a.Authorization()
	if err != nil || first.Username != "iam" || first.Password != "token-a" {
		t.Fatalf("first %+v %v", first, err)
	}
	second, err := a.Authorization()
	if err != nil || second.Password != "token-b" {
		t.Fatalf("second %+v %v", second, err)
	}
	if _, err := (RegistryTokenAuth{Source: &tokens{err: errors.New("denied")}}).Authorization(); err == nil {
		t.Fatal("a failed token mint authenticated")
	}
	if _, err := (RegistryTokenAuth{}).Authorization(); err == nil {
		t.Fatal("no token source authenticated")
	}
}
