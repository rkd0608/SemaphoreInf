package appapi

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5" //nolint:depguard // test fixture opens a private schema
)

func TestPgOrganizationInvitationLifecycle(t *testing.T) {
	store, dsn := pilotTestStoreWithDSN(t)
	const migrations = "../../infra/migrations/"
	if err := store.Migrate(t.Context(), migrations+"0010_app_organizations.sql", migrations+"0019_app_organization_archive.sql", migrations+"0021_app_service_key_rotation_audit.sql", migrations+"0022_app_service_key_permissions.sql"); err != nil {
		t.Fatal(err)
	}
	api, err := New(store, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.EnableLocalOrganizations(bytes.Repeat([]byte{17}, 32)); err != nil {
		t.Fatal(err)
	}
	handler := api.Handler()
	request := func(method, path, credential string, body any, want int) (envelope, string) {
		t.Helper()
		code, data, raw := call(t, handler, method, path, credential, body)
		if code != want {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, code, want, raw)
		}
		return data, raw
	}
	identity := func(subject string) string {
		t.Helper()
		credential, _, err := store.IssueLocalIdentity(t.Context(), subject, subject+"@example.test")
		if err != nil {
			t.Fatal(err)
		}
		return credential
	}
	owner, other, manager := identity("invite-owner"), identity("other-owner"), identity("manager")
	recipient, racer := identity("recipient"), identity("racer")
	org, err := store.CreateOrganization(t.Context(), owner, "Invitation team")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := store.CreateOrganization(t.Context(), other, "Other team")
	if err != nil {
		t.Fatal(err)
	}
	root := "/v1/orgs/" + org.ID + "/invitations"
	create := func(email, role string) (id, token string) {
		t.Helper()
		data, _ := request(http.MethodPost, root, owner, map[string]string{"email": email, "role": role}, http.StatusCreated)
		obj := data.Data.(map[string]any)
		return obj["id"].(string), obj["token"].(string)
	}
	_, managerInvite := create("manager@example.test", "admin")
	if err := store.Migrate(t.Context(), migrations+"0020_app_invitation_lifecycle.sql", migrations+"0020_app_invitation_lifecycle.sql"); err != nil {
		t.Fatal(err)
	}
	redeem := func(credential, invitation string, want int) {
		t.Helper()
		request(http.MethodPost, root+"/redeem", credential, map[string]string{"token": invitation}, want)
	}
	redeem(manager, managerInvite, http.StatusOK)
	adminID, _ := create("future-admin@example.test", "admin")
	request(http.MethodPost, root+"/"+adminID+"/resend", manager, nil, http.StatusForbidden)
	request(http.MethodDelete, root+"/"+adminID, manager, nil, http.StatusForbidden)
	request(http.MethodGet, root, other, nil, http.StatusNotFound)
	request(http.MethodDelete, "/v1/orgs/"+foreign.ID+"/invitations/"+adminID, other, nil, http.StatusNotFound)
	request(http.MethodGet, root+"?after=invalid", manager, nil, http.StatusBadRequest)

	cancelID, cancelledToken := create("recipient@example.test", "viewer")
	for range 2 {
		request(http.MethodDelete, root+"/"+cancelID, manager, nil, http.StatusOK)
	}
	redeem(recipient, cancelledToken, http.StatusNotFound)
	request(http.MethodPost, root+"/"+cancelID+"/resend", manager, nil, http.StatusConflict)

	oldID, oldToken := create("recipient@example.test", "viewer")
	db, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(t.Context()) }()
	if _, err := db.Exec(t.Context(), `UPDATE app_org_invites SET expires_at=clock_timestamp()-interval '1 second' WHERE invite_id=$1`, oldID); err != nil {
		t.Fatal(err)
	}
	redeem(recipient, oldToken, http.StatusNotFound)
	resend, _ := request(http.MethodPost, root+"/"+oldID+"/resend", manager, nil, http.StatusCreated)
	replacement := resend.Data.(map[string]any)
	newID, newToken := replacement["id"].(string), replacement["token"].(string)
	if oldID == newID || oldToken == newToken {
		t.Fatal("resend did not issue a new invitation")
	}
	request(http.MethodPost, root+"/"+oldID+"/resend", manager, nil, http.StatusConflict)
	redeem(recipient, oldToken, http.StatusNotFound)
	redeem(racer, newToken, http.StatusNotFound)
	redeem(recipient, newToken, http.StatusOK)
	redeem(recipient, newToken, http.StatusNotFound)
	request(http.MethodDelete, root+"/"+newID, owner, nil, http.StatusConflict)
	request(http.MethodPost, root+"/"+newID+"/resend", owner, nil, http.StatusConflict)
	request(http.MethodGet, root, recipient, nil, http.StatusForbidden)
	liveID, liveToken := create("racer@example.test", "developer")
	liveResend, _ := request(http.MethodPost, root+"/"+liveID+"/resend", owner, nil, http.StatusCreated)
	liveReplacement := liveResend.Data.(map[string]any)
	redeem(racer, liveToken, http.StatusNotFound)
	request(http.MethodDelete, root+"/"+liveReplacement["id"].(string), owner, nil, http.StatusOK)

	raceID, raceToken := create("racer@example.test", "developer")
	start := make(chan struct{})
	cancelled, redeemed := make(chan int, 1), make(chan int, 1)
	go func() {
		<-start
		code, _, _ := call(t, handler, http.MethodDelete, root+"/"+raceID, owner, nil)
		cancelled <- code
	}()
	go func() {
		<-start
		code, _, _ := call(t, handler, http.MethodPost, root+"/redeem", racer, map[string]string{"token": raceToken})
		redeemed <- code
	}()
	close(start)
	cancelCode, redeemCode := <-cancelled, <-redeemed
	if (cancelCode != http.StatusOK || redeemCode != http.StatusNotFound) &&
		(cancelCode != http.StatusConflict || redeemCode != http.StatusOK) {
		t.Fatalf("cancel/redeem race: %d, %d", cancelCode, redeemCode)
	}

	page, listBody := request(http.MethodGet, root, manager, nil, http.StatusOK)
	metadata := make(map[string]map[string]any)
	for _, item := range page.Data.(map[string]any)["invitations"].([]any) {
		obj := item.(map[string]any)
		metadata[obj["id"].(string)] = obj
	}
	if metadata[cancelID]["state"] != "cancelled" || metadata[oldID]["state"] != "cancelled" ||
		metadata[oldID]["replaced_by"] != newID || metadata[newID]["state"] != "redeemed" ||
		metadata[newID]["role"] != "viewer" || metadata[newID]["email"] != "recipient@example.test" ||
		metadata[newID]["invited_by"] != "manager" || metadata[adminID]["state"] != "pending" {
		t.Fatal("invitation states, replacement link or fixed role were incorrect")
	}
	_, audit := request(http.MethodGet, "/v1/orgs/"+org.ID+"/audit", owner, nil, http.StatusOK)
	for _, token := range []string{managerInvite, cancelledToken, oldToken, newToken, liveToken, liveReplacement["token"].(string), raceToken} {
		digest := fmt.Sprintf("%x", sha256.Sum256([]byte(token)))
		if strings.Contains(listBody+audit, token) || strings.Contains(listBody+audit, digest) {
			t.Fatal("invitation metadata or audit exposed a credential")
		}
	}
	if strings.Count(audit, `"action":"invitation.resend"`) != 2 || !strings.Contains(audit, `"action":"invitation.cancel","target":"`+cancelID+`"`) {
		t.Fatal("invitation cancellation and replacement audit were incomplete")
	}

	if _, err := db.Exec(t.Context(), `
INSERT INTO app_org_invites (invite_id,org_id,token_hash,email,role,invited_by,expires_at)
SELECT 'iv_'||lpad(to_hex(n),64,'0'),$1,'fixture-page-'||n,'page@example.test','viewer','invite-owner',now()-interval '1 day'
FROM generate_series(1,101) n`, org.ID); err != nil {
		t.Fatal(err)
	}
	page, _ = request(http.MethodGet, root, owner, nil, http.StatusOK)
	first := page.Data.(map[string]any)
	rows := first["invitations"].([]any)
	if len(rows) != 100 || first["next"] != rows[99].(map[string]any)["id"] || rows[0].(map[string]any)["state"] != "expired" {
		t.Fatal("first page did not expose a stable cursor and expired state")
	}
	page, _ = request(http.MethodGet, root+"?after="+first["next"].(string), owner, nil, http.StatusOK)
	last := page.Data.(map[string]any)
	if len(last["invitations"].([]any)) != len(metadata)+1 || last["next"] != nil {
		t.Fatal("second page repeated or omitted invitations")
	}
}
