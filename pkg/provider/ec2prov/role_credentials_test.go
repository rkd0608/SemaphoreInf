package ec2prov

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestInstanceRoleCredentialsComeFromIMDSv2AndRefresh(t *testing.T) {
	var fetches atomic.Int32
	expires := time.Now().Add(time.Hour)
	role := "semaphore-control"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/latest/api/token" {
			_, _ = io.WriteString(w, "imds-session")
			return
		}
		if r.Header.Get("X-aws-ec2-metadata-token") != "imds-session" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/latest/meta-data/iam/security-credentials/":
			_, _ = io.WriteString(w, role)
		case "/latest/meta-data/iam/security-credentials/semaphore-control":
			fetches.Add(1)
			_, _ = fmt.Fprintf(w, `{"Code":"Success","AccessKeyId":"ASIAROLE%d","SecretAccessKey":"role-secret","Token":"role-session","Expiration":%q}`,
				fetches.Load(), expires.UTC().Format(time.RFC3339))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	identity, err := newInstanceIdentity(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	provider := identity.RoleCredentials()
	first, err := provider.Retrieve(t.Context())
	if err != nil || first.AccessKeyID != "ASIAROLE1" || first.SessionToken != "role-session" || !first.CanExpire {
		t.Fatalf("role credentials: %+v %v", first, err)
	}
	if again, err := provider.Retrieve(t.Context()); err != nil || again.AccessKeyID != "ASIAROLE1" || fetches.Load() != 1 {
		t.Fatal("unexpired role credentials were refetched")
	}
	// Credentials inside the five-minute window are refreshed.
	expires = time.Now().Add(2 * time.Minute)
	refreshing := identity.RoleCredentials()
	if _, err := refreshing.Retrieve(t.Context()); err != nil {
		t.Fatal(err)
	}
	expires = time.Now().Add(time.Hour)
	if next, err := refreshing.Retrieve(t.Context()); err != nil || next.AccessKeyID == "ASIAROLE2" {
		t.Fatalf("near-expiry role credentials were not refreshed: %+v %v", next, err)
	}
	role = "../../escape"
	if _, err := identity.RoleCredentials().Retrieve(t.Context()); err == nil {
		t.Fatal("an invalid role name was followed")
	}
}
