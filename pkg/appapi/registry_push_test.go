package appapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appregistry"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func allAppMigrations(t *testing.T) []string {
	t.Helper()
	paths, err := filepath.Glob("../../infra/migrations/[0-9][0-9][0-9][0-9]_*.sql")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(paths)
	var app []string
	for _, p := range paths {
		if filepath.Base(p) >= "0004" {
			app = append(app, p)
		}
	}
	return app
}

// TestPgRegistryPushCredentialAndOwnership drives ADR-118 through the HTTP API on PostgreSQL:
// the owner gets a credential for its app's repository, an outsider and a read-only key get
// none, the reply is not cacheable, and a deploy naming another organization's platform
// repository is refused while the organization's own repository and public images deploy.
func TestPgRegistryPushCredentialAndOwnership(t *testing.T) {
	store, _ := pilotTestStoreWithDSN(t)
	ctx := t.Context()
	if err := store.Migrate(ctx, allAppMigrations(t)...); err != nil {
		t.Fatal(err)
	}
	owner, _, err := store.IssueLocalIdentity(ctx, "reg-owner", "reg-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	outsider, _, err := store.IssueLocalIdentity(ctx, "reg-outsider", "reg-outsider@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, owner, "registry")
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.CreateOrganization(ctx, outsider, "other")
	if err != nil {
		t.Fatal(err)
	}
	reader, err := store.IssueOrgServiceKey(ctx, owner, org.ID, "reader", []string{appdir.OrgReadUsage}, 3600)
	if err != nil {
		t.Fatal(err)
	}
	api, err := New(store, strings.Repeat("a", 32), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.EnableLocalOrganizations(bytes.Repeat([]byte{7}, 32)); err != nil {
		t.Fatal(err)
	}
	layout := appregistry.Layout{Registry: "127.0.0.1:5000", Prefix: "sema"}
	issuer, err := appregistry.NewStaticIssuer(layout, "push-user", "push-pass")
	if err != nil {
		t.Fatal(err)
	}
	if err := api.EnableRegistryPush(issuer, layout); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api.Handler())
	defer server.Close()
	call := func(method, path, token string, body any) (*http.Response, []byte) {
		t.Helper()
		var reader *bytes.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			reader = bytes.NewReader(raw)
		} else {
			reader = bytes.NewReader(nil)
		}
		req, _ := http.NewRequestWithContext(ctx, method, server.URL+path, reader)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		return resp, buf.Bytes()
	}
	credPath := "/v1/orgs/" + org.ID + "/apps/my-app/registry-credentials"
	resp, body := call(http.MethodPost, credPath, owner, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("owner: %d %q %s", resp.StatusCode, resp.Header.Get("Cache-Control"), body)
	}
	var issued struct {
		Data appregistry.Credential `json:"data"`
	}
	if err := json.Unmarshal(body, &issued); err != nil {
		t.Fatal(err)
	}
	if issued.Data.Repository != "sema/"+org.ID+"/my-app" || issued.Data.Password != "push-pass" || time.Until(issued.Data.ExpiresAt) <= 0 {
		t.Fatalf("credential = %+v", issued.Data)
	}
	if resp, _ := call(http.MethodPost, credPath, outsider, nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("outsider got HTTP %d", resp.StatusCode)
	}
	if resp, _ := call(http.MethodPost, credPath, reader.Token, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("read-only key got HTTP %d", resp.StatusCode)
	}

	raw, err := os.ReadFile("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	proofRaw, err := os.ReadFile("../../apps/starters/websocket/image-proof.json")
	if err != nil {
		t.Fatal(err)
	}
	var proof appspec.ImageProof
	if err := json.Unmarshal(proofRaw, &proof); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(proof.Root))
	deployWith := func(app, image string) int {
		t.Helper()
		spec, err := appspec.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		spec.Name, spec.Image = app, image
		data, _ := json.Marshal(spec)
		resp, body := call(http.MethodPut, "/v1/orgs/"+org.ID+"/apps/"+app, owner, map[string]any{"spec": json.RawMessage(data)})
		if resp.StatusCode == http.StatusForbidden && !strings.Contains(string(body), "another organization") {
			t.Fatalf("refusal does not explain itself: %s", body)
		}
		return resp.StatusCode
	}
	if code := deployWith("my-app", "127.0.0.1:5000/sema/"+other.ID+"/my-app@"+digest); code != http.StatusForbidden {
		t.Fatalf("deploying another organization's image got HTTP %d", code)
	}
	if code := deployWith("my-app", "127.0.0.1:5000/sema/"+org.ID+"/my-app@"+digest); code != http.StatusOK {
		t.Fatalf("deploying the organization's own image got HTTP %d", code)
	}
	if code := deployWith("public-app", "python@"+digest); code != http.StatusOK {
		t.Fatalf("deploying a public image got HTTP %d", code)
	}
}
