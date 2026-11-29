package appapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
)

func TestPgOrganizationMembershipAndOwnership(t *testing.T) {
	store := pilotTestStore(t)
	if err := store.Migrate(t.Context(), "../../infra/migrations/0010_app_organizations.sql", "../../infra/migrations/0019_app_organization_archive.sql", "../../infra/migrations/0021_app_service_key_rotation_audit.sql", "../../infra/migrations/0022_app_service_key_permissions.sql", "../../infra/migrations/0020_app_invitation_lifecycle.sql"); err != nil {
		t.Fatal(err)
	}
	s, err := New(store, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnableLocalOrganizations(bytes.Repeat([]byte{17}, 32)); err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	request := func(method, path, token string, body any, want int) any {
		t.Helper()
		code, env, raw := call(t, h, method, path, token, body)
		if code != want {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, code, want, raw)
		}
		return env.Data
	}
	identity := func(subject string) string {
		t.Helper()
		data := request(http.MethodPost, "/v1/operator/local-identities", admin,
			map[string]string{"subject": subject, "email": subject + "@example.test"}, http.StatusCreated)
		return data.(map[string]any)["token"].(string)
	}
	owner, manager, developer, viewer, outsider := identity("owner"), identity("manager"), identity("developer"), identity("viewer"), identity("outsider")
	org := request(http.MethodPost, "/v1/orgs", owner, map[string]string{"name": "Initial team"}, http.StatusCreated).(map[string]any)
	root := "/v1/orgs/" + org["id"].(string)
	addMember := func(subject, role, token string) {
		t.Helper()
		invite := request(http.MethodPost, root+"/invitations", owner,
			map[string]string{"email": subject + "@example.test", "role": role}, http.StatusCreated).(map[string]any)
		request(http.MethodPost, root+"/invitations/redeem", token, map[string]any{"token": invite["token"]}, http.StatusOK)
	}
	addMember("manager", "admin", manager)
	addMember("developer", "developer", developer)
	addMember("viewer", "viewer", viewer)
	request(http.MethodPatch, root, outsider, map[string]string{"name": "Foreign rename"}, http.StatusNotFound)
	request(http.MethodPatch, root, manager, map[string]string{"name": "Admin rename"}, http.StatusForbidden)
	request(http.MethodPatch, root, owner, map[string]string{"name": "Renamed team"}, http.StatusOK)
	list := request(http.MethodGet, "/v1/orgs", owner, nil, http.StatusOK).([]any)
	if list[0].(map[string]any)["name"] != "Renamed team" {
		t.Fatalf("rename missing from organization list: %#v", list)
	}
	members := root + "/members"
	setRole := func(subject, role, token string, want int) {
		t.Helper()
		request(http.MethodPut, members+"/"+subject+"/role", token, map[string]string{"role": role}, want)
	}
	setRole("owner", "viewer", owner, http.StatusForbidden)
	setRole("manager", "viewer", manager, http.StatusForbidden)
	setRole("developer", "admin", manager, http.StatusForbidden)
	setRole("developer", "owner", owner, http.StatusBadRequest)
	setRole("developer", "viewer", manager, http.StatusOK)
	setRole("developer", "admin", owner, http.StatusOK)
	request(http.MethodDelete, members+"/owner", manager, nil, http.StatusForbidden)
	request(http.MethodDelete, members+"/viewer", manager, nil, http.StatusOK)
	if remaining := request(http.MethodGet, "/v1/orgs", viewer, nil, http.StatusOK).([]any); len(remaining) != 0 {
		t.Fatalf("removed viewer can still list the organization: %#v", remaining)
	}

	transfer := root + "/ownership-transfer"
	request(http.MethodPost, transfer, owner, map[string]string{"subject": "outsider"}, http.StatusNotFound)
	request(http.MethodPost, transfer, manager, map[string]string{"subject": "developer"}, http.StatusForbidden)
	type transferResult struct {
		subject string
		code    int
	}
	start := make(chan struct{})
	results := make(chan transferResult, 2)
	for _, subject := range []string{"manager", "developer"} {
		go func() {
			<-start
			code, _, _ := call(t, h, http.MethodPost, transfer, owner, map[string]string{"subject": subject})
			results <- transferResult{subject, code}
		}()
	}
	close(start)
	winner, loser := <-results, <-results
	if winner.code != http.StatusOK {
		winner, loser = loser, winner
	}
	if winner.code != http.StatusOK || loser.code != http.StatusForbidden {
		t.Fatalf("competing transfers: %+v %+v", winner, loser)
	}
	winnerToken := map[string]string{"manager": manager, "developer": developer}[winner.subject]
	actual := request(http.MethodGet, members, winnerToken, nil, http.StatusOK).([]any)
	roles := make(map[string]string, len(actual))
	for _, item := range actual {
		member := item.(map[string]any)
		roles[member["subject"].(string)] = member["role"].(string)
	}
	if len(roles) != 3 || roles[winner.subject] != "owner" || roles[loser.subject] != "admin" || roles["owner"] != "admin" {
		t.Fatalf("incorrect membership after competing transfers: %v", roles)
	}
	request(http.MethodDelete, members+"/"+winner.subject, owner, nil, http.StatusForbidden)
	request(http.MethodPatch, root, owner, map[string]string{"name": "Stale owner"}, http.StatusForbidden)
	request(http.MethodPatch, root, winnerToken, map[string]string{"name": "Transferred team"}, http.StatusOK)
	audit := request(http.MethodGet, root+"/audit", winnerToken, nil, http.StatusOK).([]any)
	actions := make(map[string]int)
	for _, item := range audit {
		actions[item.(map[string]any)["action"].(string)]++
	}
	if actions["organization.rename"] != 2 || actions["membership.role_change"] != 2 ||
		actions["membership.remove"] != 1 || actions["organization.transfer_ownership"] != 1 {
		t.Fatalf("incorrect membership audit: %v", actions)
	}
}

func TestPgOrganizationOnboardingAndScopedDeployment(t *testing.T) {
	store := pilotTestStore(t)
	if err := store.Migrate(t.Context(), "../../infra/migrations/0010_app_organizations.sql", "../../infra/migrations/0019_app_organization_archive.sql", "../../infra/migrations/0021_app_service_key_rotation_audit.sql", "../../infra/migrations/0022_app_service_key_permissions.sql", "../../infra/migrations/0020_app_invitation_lifecycle.sql", "../../infra/migrations/0011_app_deployment_revisions.sql", "../../infra/migrations/0074_org_app_delete.sql", "../../infra/migrations/0075_service_key_creator.sql", "../../infra/migrations/0076_org_registry_limit.sql", "../../infra/migrations/0077_app_incarnations.sql", "../../infra/migrations/0024_app_revision_image_identity.sql",
		"../../infra/migrations/0012_local_rollout_workers.sql", "../../infra/migrations/0030_app_replica_ingress.sql", "../../infra/migrations/0056_session_reroute.sql", "../../infra/migrations/0059_event_outbox.sql", "../../infra/migrations/0060_console_reads.sql", "../../infra/migrations/0061_event_stream.sql", "../../infra/migrations/0062_app_log_batches.sql", "../../infra/migrations/0064_session_measures.sql", "../../infra/migrations/0025_local_startup_reports.sql", "../../infra/migrations/0013_local_rollback.sql",
		"../../infra/migrations/0014_local_traffic_controls.sql"); err != nil {
		t.Fatal(err)
	}
	s, err := New(store, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if code, _, _ := call(t, s.Handler(), http.MethodGet, "/v1/orgs", admin, nil); code != http.StatusNotFound {
		t.Fatalf("organization endpoints must be disabled by default: %d", code)
	}
	if err := s.EnableLocalOrganizations(bytes.Repeat([]byte{17}, 32)); err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	request := func(method, path, token string, body any, want int) envelope {
		t.Helper()
		code, env, raw := call(t, h, method, path, token, body)
		if code != want {
			t.Fatalf("%s %s returned %d, expected %d: %s", method, path, code, want, raw)
		}
		return env
	}
	object := func(method, path, token string, body any, want int) map[string]any {
		t.Helper()
		return request(method, path, token, body, want).Data.(map[string]any)
	}
	identity := func(subject string) string {
		t.Helper()
		return object(http.MethodPost, "/v1/operator/local-identities", admin,
			map[string]string{"subject": subject, "email": subject + "@example.test"}, http.StatusCreated)["token"].(string)
	}
	organization := func(token, name string) string {
		t.Helper()
		return object(http.MethodPost, "/v1/orgs", token, map[string]string{"name": name}, http.StatusCreated)["id"].(string)
	}
	request(http.MethodPost, "/v1/operator/local-identities", "", map[string]string{}, http.StatusUnauthorized)
	alice, bob, viewer := identity("alice"), identity("bob"), identity("viewer")
	orgA, orgB := organization(alice, "First team"), organization(bob, "Second team")
	rootA, rootB := "/v1/orgs/"+orgA, "/v1/orgs/"+orgB
	request(http.MethodPost, "/v1/tenants", admin, map[string]string{"tenant": orgA}, http.StatusBadRequest)
	request(http.MethodGet, rootA+"/members", bob, nil, http.StatusNotFound)

	invite := object(http.MethodPost, rootA+"/invitations", alice,
		map[string]string{"email": "viewer@example.test", "role": "viewer"}, http.StatusCreated)
	redeem := map[string]any{"token": invite["token"]}
	request(http.MethodPost, rootA+"/invitations/redeem", bob, redeem, http.StatusNotFound)
	request(http.MethodPost, rootB+"/invitations/redeem", viewer, redeem, http.StatusNotFound)
	// Two submissions for the same invite can produce only one successful redemption.
	codes := make(chan int, 2)
	var submissions sync.WaitGroup
	for range 2 {
		submissions.Go(func() {
			code, _, _ := call(t, h, http.MethodPost, rootA+"/invitations/redeem", viewer, redeem)
			codes <- code
		})
	}
	submissions.Wait()
	first, second := <-codes, <-codes
	if (first != http.StatusOK || second != http.StatusNotFound) && (second != http.StatusOK || first != http.StatusNotFound) {
		t.Fatalf("invite replay statuses: %d, %d", first, second)
	}
	members := request(http.MethodGet, rootA+"/members", alice, nil, http.StatusOK).Data.([]any)
	if len(members) != 2 {
		t.Fatalf("expected owner and viewer: %#v", members)
	}

	issue := func(scopes ...string) map[string]any {
		t.Helper()
		return object(http.MethodPost, rootA+"/keys", alice,
			map[string]any{"name": "CI", "scopes": scopes}, http.StatusCreated)
	}
	deployOnly := issue("deploy:write")["token"].(string)
	ci := issue("deploy:write", "secrets:bind", "apps:read")
	ciToken := ci["token"].(string)
	request(http.MethodGet, rootB+"/keys", alice, nil, http.StatusNotFound)
	request(http.MethodGet, rootA+"/keys", ciToken, nil, http.StatusForbidden)
	request(http.MethodGet, "/v1/apps", ciToken, nil, http.StatusUnauthorized)
	_, _, keys := call(t, h, http.MethodGet, rootA+"/keys", alice, nil)
	if strings.Contains(keys, ciToken) || strings.Contains(keys, deployOnly) {
		t.Fatal("listed keys exposed credentials")
	}

	const dummySecret = "dummy-value-for-local-organization-test"
	secretBody := map[string]string{"app": "echo", "value": dummySecret}
	secretPath := "/secrets/test-secret/versions"
	request(http.MethodPost, rootA+secretPath, viewer, secretBody, http.StatusForbidden)
	code, foreign, raw := call(t, h, http.MethodPost, rootB+secretPath, bob, secretBody)
	if code != http.StatusCreated || strings.Contains(raw, dummySecret) {
		t.Fatalf("secret creation must return only metadata: HTTP %d", code)
	}
	local := object(http.MethodPost, rootA+secretPath, alice, secretBody, http.StatusCreated)
	otherAppSecret := object(http.MethodPost, rootA+secretPath, alice,
		map[string]string{"app": "other-echo", "value": dummySecret}, http.StatusCreated)["id"].(string)
	foreignID := foreign.Data.(map[string]any)["id"].(string)
	localID := local["id"].(string)
	appPath := rootA + "/apps/echo"
	spec := echoSpec(t)
	deploy := func(token string, refs []string, want int) envelope {
		t.Helper()
		return request(http.MethodPut, appPath, token, map[string]any{"spec": spec, "secret_versions": refs}, want)
	}
	deploy(viewer, nil, http.StatusForbidden)
	deploy(bob, nil, http.StatusNotFound)
	deploy(deployOnly, []string{localID}, http.StatusForbidden)
	deploy(ciToken, []string{foreignID}, http.StatusNotFound)
	deploy(ciToken, []string{otherAppSecret}, http.StatusNotFound)
	request(http.MethodGet, appPath, alice, nil, http.StatusNotFound)
	deploy(ciToken, []string{localID}, http.StatusOK)
	deploy(deployOnly, nil, http.StatusForbidden)
	_, app, appBody := call(t, h, http.MethodGet, appPath, viewer, nil)
	if !app.OK || !strings.Contains(appBody, localID) || strings.Contains(appBody, "command") || strings.Contains(appBody, dummySecret) {
		t.Fatalf("wrong app metadata projection: %s", appBody)
	}
	request(http.MethodGet, rootB+"/apps/echo", bob, nil, http.StatusNotFound)
	request(http.MethodPut, rootB+"/apps/echo", bob, map[string]any{"spec": spec}, http.StatusConflict)
	request(http.MethodDelete, rootB+"/keys/"+ci["id"].(string), bob, nil, http.StatusNotFound)
	request(http.MethodDelete, rootA+"/keys/"+ci["id"].(string), alice, nil, http.StatusOK)
	deploy(ciToken, []string{localID}, http.StatusUnauthorized)

	_, audit, auditBody := call(t, h, http.MethodGet, rootA+"/audit", alice, nil)
	if !audit.OK || !strings.Contains(auditBody, "app.deploy") || !strings.Contains(auditBody, "service_key.revoke") ||
		strings.Contains(auditBody, dummySecret) || strings.Contains(auditBody, ciToken) {
		t.Fatalf("wrong audit output: %s", auditBody)
	}
	request(http.MethodGet, rootA+"/audit", viewer, nil, http.StatusForbidden)

	legacy := tenantKey(t, h, "legacy")
	legacySpec := json.RawMessage(bytes.Replace(spec, []byte(`"name": "echo"`), []byte(`"name": "legacy-echo"`), 1))
	for range 2 {
		result := object(http.MethodPut, "/v1/apps/legacy-echo", legacy, map[string]any{"spec": legacySpec}, http.StatusOK)
		if result["version"] != float64(1) {
			t.Fatalf("idempotent legacy deployment changed version: %v", result["version"])
		}
	}
	var updatedSpec map[string]any
	if err := json.Unmarshal(legacySpec, &updatedSpec); err != nil {
		t.Fatal(err)
	}
	health := updatedSpec["health"].(map[string]any)
	health["startup_timeout_s"] = health["startup_timeout_s"].(float64) + 1
	result := object(http.MethodPut, "/v1/apps/legacy-echo", legacy, map[string]any{"spec": updatedSpec}, http.StatusOK)
	if result["version"] != float64(2) {
		t.Fatalf("changed legacy deployment did not advance version: %v", result["version"])
	}
	request(http.MethodGet, "/v1/apps/echo", legacy, nil, http.StatusNotFound)
}
