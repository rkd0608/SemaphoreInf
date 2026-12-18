package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/gateway"
	"github.com/semaphoreinf/platform/pkg/realtime"
)

const realtimeMigrations = "../../../infra/migrations/"

// realtimeGrantFixture is a websocket app with a models:invoke key, a realtime:mint key and the
// fixture's own app-bound sessions:mint key, in one org, with realtime grants migrated.
type realtimeGrantFixture struct {
	*webrtcFixture
	invoke, mint string
}

func newRealtimeGrantFixture(t *testing.T, function bool) *realtimeGrantFixture {
	t.Helper()
	ctx := t.Context()
	f := newWebRTCFixture(t, ctx, "websocket", nil)
	if err := f.s.Migrate(ctx, realtimeMigrations+"0108_realtime_grants.sql"); err != nil {
		t.Fatal(err)
	}
	if function {
		if err := f.s.Migrate(ctx, realtimeMigrations+"0097_function_admission.sql", realtimeMigrations+"0109_admit_v2_realtime_grants.sql"); err != nil {
			t.Fatal(err)
		}
		if err := f.s.SetAdmissionMode("function"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.s.pool.Exec(ctx, `UPDATE app_replicas SET capacity=8 WHERE replica_id=$1`, f.replica); err != nil {
		t.Fatal(err)
	}
	invoke, err := f.s.IssueOrgServiceKey(ctx, f.owner, f.org, "invoke", []string{OrgInvokeModels}, 600)
	if err != nil {
		t.Fatal(err)
	}
	mint, err := f.s.IssueOrgServiceKey(ctx, f.owner, f.org, "mint", []string{OrgRealtimeMint}, 600)
	if err != nil {
		t.Fatal(err)
	}
	return &realtimeGrantFixture{webrtcFixture: f, invoke: invoke.Token, mint: mint.Token}
}

func (f *realtimeGrantFixture) request() RealtimeGrantRequest {
	return RealtimeGrantRequest{
		OwnerOrgID: f.org, App: f.app, ModelRef: f.app, Purpose: realtime.PurposeAPI,
		ConnectSeconds: 60, MaxSessionSeconds: 300, EndUserID: "user-1",
		Preset: json.RawMessage(`{"instructions":"hi"}`), Locked: []string{"instructions"},
	}
}

func TestPgRealtimeGrantMintScopes(t *testing.T) {
	f := newRealtimeGrantFixture(t, false)
	ctx := t.Context()
	read, err := f.s.IssueOrgServiceKey(ctx, f.owner, f.org, "read", []string{OrgReadApps}, 600)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, token string
		want        error
	}{
		{"models:invoke", f.invoke, nil},
		{"realtime:mint", f.mint, nil},
		{"app-bound sessions:mint", f.issuer, nil},
		{"apps:read", read.Token, ErrForbidden},
		{"human", f.owner, ErrUnauthorized},
		{"unknown", "svc_" + "00", ErrUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			grant, err := f.s.IssueRealtimeGrant(ctx, tc.token, f.request())
			if tc.want != nil {
				if !errors.Is(err, tc.want) {
					t.Fatalf("err = %v, want %v", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			terms, err := f.s.RealtimeGrantTerms(ctx, grant.Token)
			if err != nil {
				t.Fatal(err)
			}
			if terms.PayerOrgID != f.org || terms.OwnerOrgID != f.org || terms.App != f.app || terms.ModelRef != f.app ||
				terms.MaxSessionSeconds != 300 || terms.EndUserID != "user-1" || string(terms.Preset) != `{"instructions": "hi"}` ||
				len(terms.Locked) != 1 || terms.Purpose != realtime.PurposeAPI {
				t.Fatalf("terms = %+v", terms)
			}
			if left := time.Until(terms.ExpiresAt); left <= 50*time.Second || left > 61*time.Second {
				t.Fatalf("expires in %v, want about 60s", left)
			}
		})
	}
}

func TestPgRealtimeGrantRefusesOtherAppForBoundKey(t *testing.T) {
	f := newRealtimeGrantFixture(t, false)
	req := f.request()
	req.App = "other"
	if _, err := f.s.IssueRealtimeGrant(t.Context(), f.issuer, req); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	// An org-wide key names an app that does not exist: not found, nothing minted.
	if _, err := f.s.IssueRealtimeGrant(t.Context(), f.invoke, req); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	req = f.request()
	req.ConnectSeconds = 5
	if _, err := f.s.IssueRealtimeGrant(t.Context(), f.invoke, req); !errors.Is(err, ErrOrgConflict) {
		t.Fatalf("err = %v, want ErrOrgConflict", err)
	}
}

// A realtime client secret redeems only on /v1/realtime admissions, and an ordinary grant
// never does, under both admission paths.
func TestPgRealtimeGrantRedemptionIsolated(t *testing.T) {
	for _, function := range []bool{false, true} {
		name := "batch"
		if function {
			name = "function"
		}
		t.Run(name, func(t *testing.T) {
			f := newRealtimeGrantFixture(t, function)
			ctx := t.Context()
			rt := realtime.WithGrantRedemption(ctx)

			secret, err := f.s.IssueRealtimeGrant(ctx, f.mint, f.request())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.a.AcquireGrant(ctx, secret.Token, f.app); !errors.Is(err, appcontrol.ErrSessionGrant) {
				t.Fatalf("native redemption of a client secret: err = %v", err)
			}
			native := f.grant(t, ctx)
			if _, err := f.a.AcquireGrant(rt, native, f.app); !errors.Is(err, appcontrol.ErrSessionGrant) {
				t.Fatalf("realtime redemption of an ordinary grant: err = %v", err)
			}
			lease, err := f.a.AcquireGrant(rt, secret.Token, f.app)
			if err != nil {
				t.Fatalf("realtime redemption: %v", err)
			}
			if lease.SessionID == "" {
				t.Fatal("no session")
			}
			if _, err := f.a.AcquireGrant(rt, secret.Token, f.app); !errors.Is(err, appcontrol.ErrSessionGrant) {
				t.Fatalf("second redemption: err = %v", err)
			}
			if _, err := f.s.RealtimeGrantTerms(ctx, secret.Token); !errors.Is(err, appcontrol.ErrSessionGrant) {
				t.Fatalf("terms after use: err = %v", err)
			}
			if _, err := f.a.AcquireGrant(ctx, native, f.app); err != nil {
				t.Fatalf("ordinary grant natively: %v", err)
			}
		})
	}
}

func TestPgRealtimeGrantRevoke(t *testing.T) {
	f := newRealtimeGrantFixture(t, false)
	ctx := t.Context()
	rt := realtime.WithGrantRedemption(ctx)
	secret, err := f.s.IssueRealtimeGrant(ctx, f.mint, f.request())
	if err != nil {
		t.Fatal(err)
	}
	// Another key cannot revoke it, and is not told so.
	if err := f.s.RevokeRealtimeGrant(ctx, f.invoke, secret.Token); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.RealtimeGrantTerms(ctx, secret.Token); err != nil {
		t.Fatalf("revoked by another key: %v", err)
	}
	if err := f.s.RevokeRealtimeGrant(ctx, f.mint, secret.Token); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.RealtimeGrantTerms(ctx, secret.Token); !errors.Is(err, appcontrol.ErrSessionGrant) {
		t.Fatalf("terms after revoke: err = %v", err)
	}
	if _, err := f.a.AcquireGrant(rt, secret.Token, f.app); !errors.Is(err, appcontrol.ErrSessionGrant) {
		t.Fatalf("redeem after revoke: err = %v", err)
	}
	// Unknown and malformed grants answer the same.
	for _, g := range []string{"sg_nope", newOrgID(appcontrol.SessionGrantPrefix)} {
		if err := f.s.RevokeRealtimeGrant(ctx, f.mint, g); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPgRealtimeGrantDiesWithItsKey(t *testing.T) {
	f := newRealtimeGrantFixture(t, false)
	ctx := t.Context()
	secret, err := f.s.IssueRealtimeGrant(ctx, f.mint, f.request())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.pool.Exec(ctx, `UPDATE app_org_service_keys SET revoked_at=now() WHERE key_id=(
		SELECT issuer_key_id FROM app_session_grants WHERE token_hash=$1)`, hashKey(secret.Token)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.RealtimeGrantTerms(ctx, secret.Token); !errors.Is(err, appcontrol.ErrSessionGrant) {
		t.Fatalf("terms after key revoke: err = %v", err)
	}
	if _, err := f.a.AcquireGrant(realtime.WithGrantRedemption(ctx), secret.Token, f.app); !errors.Is(err, appcontrol.ErrSessionGrant) {
		t.Fatalf("redeem after key revoke: err = %v", err)
	}
}

func TestPgRealtimeInvokeKey(t *testing.T) {
	f := newRealtimeGrantFixture(t, false)
	ctx := t.Context()
	creds := RealtimeCredentials{Store: f.s}
	if org, test, err := creds.InvokeKey(ctx, f.invoke); err != nil || org != f.org || test {
		t.Fatalf("invoke key: %q %v %v", org, test, err)
	}
	for _, token := range []string{f.mint, f.issuer, f.owner, "svc_x"} {
		if _, _, err := creds.InvokeKey(ctx, token); !errors.Is(err, realtime.ErrInvalidAPIKey) {
			t.Fatalf("InvokeKey(%.8s): err = %v", token, err)
		}
	}
	if _, err := creds.GrantTerms(ctx, "sg_x"); !errors.Is(err, realtime.ErrInvalidGrant) {
		t.Fatalf("GrantTerms: err = %v", err)
	}
}

var (
	_ gateway.RealtimeCredentials = RealtimeCredentials{}
	_ gateway.RealtimeGrants      = RealtimeCredentials{}
)

func TestPgRealtimeCredentialsAdapter(t *testing.T) {
	f := newRealtimeGrantFixture(t, false)
	ctx := t.Context()
	creds := RealtimeCredentials{Store: f.s}
	if m, err := creds.Minter(ctx, f.issuer); err != nil || m.OrgID != f.org || m.App != f.app {
		t.Fatalf("bound minter %+v %v", m, err)
	}
	if m, err := creds.Minter(ctx, f.mint); err != nil || m.OrgID != f.org || m.App != "" {
		t.Fatalf("org minter %+v %v", m, err)
	}
	if _, err := creds.Minter(ctx, f.owner); !errors.Is(err, realtime.ErrInvalidAPIKey) {
		t.Fatalf("human minter: %v", err)
	}
	req := f.request()
	terms := realtime.GrantTerms{OwnerOrgID: req.OwnerOrgID, App: req.App, ModelRef: req.ModelRef, Purpose: req.Purpose,
		MaxSessionSeconds: 120, Preset: req.Preset, Locked: realtime.AlwaysLocked}
	value, expires, err := creds.Issue(ctx, f.invoke, terms, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if left := time.Until(expires); left < 20*time.Second || left > 31*time.Second {
		t.Fatalf("expires in %v", left)
	}
	got, err := creds.GrantTerms(ctx, value)
	if err != nil || got.PayerOrgID != f.org || got.MaxSessionSeconds != 120 {
		t.Fatalf("terms %+v %v", got, err)
	}
	terms.App = "gone"
	if _, _, err := creds.Issue(ctx, f.invoke, terms, 30*time.Second); !errors.Is(err, realtime.ErrModelNotFound) {
		t.Fatalf("missing app: %v", err)
	}
	if err := creds.Revoke(ctx, f.invoke, value); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.GrantTerms(ctx, value); !errors.Is(err, realtime.ErrInvalidGrant) {
		t.Fatalf("after revoke: %v", err)
	}
}

// Every boot re-runs the migrations in order (defaultAppMigrations). Keys with the newer
// scopes and issuer-key grants must not make an earlier migration fail.
func TestPgRealtimeGrantsSurviveMigrationRerun(t *testing.T) {
	f := newRealtimeGrantFixture(t, true)
	ctx := t.Context()
	if _, err := f.s.IssueRealtimeGrant(ctx, f.mint, f.request()); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, name := range []string{"0017_app_session_grants", "0022_app_service_key_permissions", "0023_app_session_duration_policy",
		"0096_model_api_credit", "0097_function_admission", "0108_realtime_grants", "0109_admit_v2_realtime_grants"} {
		paths = append(paths, realtimeMigrations+name+".sql")
	}
	if err := f.s.Migrate(ctx, paths...); err != nil {
		t.Fatalf("re-running the migrations: %v", err)
	}
	// The scope check that ends up in force is 0108's: realtime:mint stands alone.
	if _, err := f.s.IssueOrgServiceKey(ctx, f.owner, f.org, "mixed", []string{OrgRealtimeMint, OrgReadApps}, 600); err == nil {
		t.Fatal("realtime:mint was accepted with another scope")
	}
}

// A client secret minted by an app-bound sessions:mint key (issuer_id set) never redeems on a
// native route, revoked or not, including the warm function-admission path that skips the Go
// grant resolution.
func TestPgRealtimeGrantFromBoundKeyNeverRedeemsNatively(t *testing.T) {
	for _, function := range []bool{false, true} {
		t.Run(fmt.Sprint("function=", function), func(t *testing.T) {
			f := newRealtimeGrantFixture(t, function)
			ctx := t.Context()
			// Warm the gateway's serving cache with an ordinary admission.
			if _, err := f.a.AcquireGrant(ctx, f.grant(t, ctx), f.app); err != nil {
				t.Fatal(err)
			}
			secret, err := f.s.IssueRealtimeGrant(ctx, f.issuer, f.request())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.a.AcquireGrant(ctx, secret.Token, f.app); !errors.Is(err, appcontrol.ErrSessionGrant) {
				t.Fatalf("native redemption of a bound-key secret: err = %v", err)
			}
			revoked, err := f.s.IssueRealtimeGrant(ctx, f.issuer, f.request())
			if err != nil {
				t.Fatal(err)
			}
			if err := f.s.RevokeRealtimeGrant(ctx, f.issuer, revoked.Token); err != nil {
				t.Fatal(err)
			}
			if _, err := f.a.AcquireGrant(ctx, revoked.Token, f.app); !errors.Is(err, appcontrol.ErrSessionGrant) {
				t.Fatalf("native redemption of a revoked secret: err = %v", err)
			}
			if _, err := f.a.AcquireGrant(realtime.WithGrantRedemption(ctx), revoked.Token, f.app); !errors.Is(err, appcontrol.ErrSessionGrant) {
				t.Fatalf("realtime redemption of a revoked secret: err = %v", err)
			}
			if _, err := f.a.AcquireGrant(realtime.WithGrantRedemption(ctx), secret.Token, f.app); err != nil {
				t.Fatalf("realtime redemption of a bound-key secret: %v", err)
			}
		})
	}
}

var _ gateway.RealtimeReadiness = RealtimeCredentials{}

// A realtime:test key is prefixed svc_test_, opens sessions as a test key, and mints test
// grants only: they carry simulate, and an ordinary grant never does.
func TestPgRealtimeTestKey(t *testing.T) {
	f := newRealtimeGrantFixture(t, false)
	ctx := t.Context()
	key, err := f.s.IssueOrgServiceKey(ctx, f.owner, f.org, "test", []string{OrgRealtimeTest}, 600)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(key.Token, realtime.TestKeyPrefix) || len(key.Token) != 73 {
		t.Fatalf("test key %.12s… (%d)", key.Token, len(key.Token))
	}
	creds := RealtimeCredentials{Store: f.s}
	if org, test, err := creds.InvokeKey(ctx, key.Token); err != nil || org != f.org || !test {
		t.Fatalf("test key opens: %q %v %v", org, test, err)
	}
	minter, err := creds.Minter(ctx, key.Token)
	if err != nil || !minter.Test {
		t.Fatalf("minter %+v %v", minter, err)
	}
	live := f.request()
	if _, err := f.s.IssueRealtimeGrant(ctx, key.Token, live); !errors.Is(err, ErrForbidden) {
		t.Fatalf("test key minted a live grant: %v", err)
	}
	req := f.request()
	req.Test, req.Simulate = true, json.RawMessage(`{"outcome":"model_error"}`)
	if _, err := f.s.IssueRealtimeGrant(ctx, f.mint, req); !errors.Is(err, ErrForbidden) {
		t.Fatalf("live key minted a test grant: %v", err)
	}
	grant, err := f.s.IssueRealtimeGrant(ctx, key.Token, req)
	if err != nil {
		t.Fatal(err)
	}
	terms, err := f.s.RealtimeGrantTerms(ctx, grant.Token)
	if err != nil || !terms.Test || string(terms.Simulate) != `{"outcome": "model_error"}` {
		t.Fatalf("terms %+v %v", terms, err)
	}
	plain, err := f.s.IssueRealtimeGrant(ctx, f.mint, f.request())
	if err != nil {
		t.Fatal(err)
	}
	if terms, err := f.s.RealtimeGrantTerms(ctx, plain.Token); err != nil || terms.Test || terms.Simulate != nil {
		t.Fatalf("live terms %+v %v", terms, err)
	}
	if _, err := f.s.pool.Exec(ctx, `UPDATE app_session_grants SET simulate='{}' WHERE test=false AND payer_org_id IS NOT NULL`); err == nil {
		t.Fatal("a live grant accepted simulate")
	}
}

// A console user mints a playground secret: strict 300 s, attributed to the user, issued by a
// short-lived key the user owns, and redeemed only on /v1/realtime.
func TestPgRealtimePlaygroundGrant(t *testing.T) {
	f := newRealtimeGrantFixture(t, false)
	ctx := t.Context()
	req := f.request()
	req.EndUserID = ""
	resolve := func(context.Context) (RealtimeGrantRequest, error) { return req, nil }
	grant, err := f.s.IssuePlaygroundGrant(ctx, f.owner, f.org, resolve)
	if err != nil {
		t.Fatal(err)
	}
	if left := time.Until(grant.ExpiresAt); left > PlaygroundConnectSeconds*time.Second+time.Second || left < 50*time.Second {
		t.Fatalf("connect window %v", left)
	}
	terms, err := f.s.RealtimeGrantTerms(ctx, grant.Token)
	if err != nil {
		t.Fatal(err)
	}
	if terms.Purpose != realtime.PurposePlayground || terms.PlaygroundUserID == "" || terms.MaxSessionSeconds != realtime.PlaygroundMaxSessionSeconds || terms.PayerOrgID != f.org {
		t.Fatalf("terms %+v", terms)
	}
	var keyOwner string
	var scopes []string
	if err := f.s.pool.QueryRow(ctx, `SELECT k.created_by, k.scopes FROM app_session_grants g JOIN app_org_service_keys k ON k.key_id=g.issuer_key_id WHERE g.token_hash=$1`,
		hashKey(grant.Token)).Scan(&keyOwner, &scopes); err != nil {
		t.Fatal(err)
	}
	if keyOwner != terms.PlaygroundUserID || strings.Join(scopes, ",") != OrgRealtimeMint {
		t.Fatalf("issuer %q %v", keyOwner, scopes)
	}
	if _, err := f.a.AcquireGrant(ctx, grant.Token, f.app); !errors.Is(err, appcontrol.ErrSessionGrant) {
		t.Fatalf("native redemption of a playground secret: %v", err)
	}
	if _, err := f.a.AcquireGrant(realtime.WithGrantRedemption(ctx), grant.Token, f.app); err != nil {
		t.Fatalf("realtime redemption: %v", err)
	}
	if _, err := f.s.IssuePlaygroundGrant(ctx, f.invoke, f.org, resolve); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a service key minted a playground secret: %v", err)
	}
}

func TestPgRealtimeReadyReplicas(t *testing.T) {
	f := newRealtimeGrantFixture(t, false)
	ctx := t.Context()
	if n, err := f.s.ReadyReplicas(ctx, f.org, f.app); err != nil || n != 1 {
		t.Fatalf("ready %d %v", n, err)
	}
	if n, err := f.s.ReadyReplicas(ctx, "org-other", f.app); err != nil || n != 0 {
		t.Fatalf("another org's app: %d %v", n, err)
	}
	if _, err := f.s.pool.Exec(ctx, `UPDATE app_replicas SET state='starting' WHERE replica_id=$1`, f.replica); err != nil {
		t.Fatal(err)
	}
	if n, err := f.s.ReadyReplicas(ctx, f.org, f.app); err != nil || n != 0 {
		t.Fatalf("starting replica counted: %d %v", n, err)
	}
}

// Catalog sessions (a realtime grant paid by another org) are exempt from the owner org's own
// session caps: payers are capped per payer org, and replicas protect the GPUs. The owner's
// own sessions still count against its caps. (Plan 39 R3, orchestrator 2026-12-17.)
func TestPgCatalogSessionsSkipOwnerOrgCaps(t *testing.T) {
	for _, function := range []bool{false, true} {
		t.Run(fmt.Sprint("function=", function), func(t *testing.T) {
			f := newRealtimeGrantFixture(t, function)
			ctx := t.Context()
			rt := realtime.WithGrantRedemption(ctx)
			if err := f.s.SetOrgSessionLimit(ctx, f.org, "", 1); err != nil {
				t.Fatal(err)
			}
			if err := f.s.UpdateOrgSessionLimits(ctx, f.org, f.app, nil, ptrInt(60)); err != nil {
				t.Fatal(err)
			}
			payers := make([]string, 2)
			for i := range payers {
				subject := fmt.Sprintf("payer-%d-%v", i, function)
				user, _, err := f.s.IssueLocalIdentity(ctx, subject, subject+"@example.test")
				if err != nil {
					t.Fatal(err)
				}
				org, err := f.s.CreateOrganization(ctx, user, subject)
				if err != nil {
					t.Fatal(err)
				}
				key, err := f.s.IssueOrgServiceKey(ctx, user, org.ID, "mint", []string{OrgRealtimeMint}, 600)
				if err != nil {
					t.Fatal(err)
				}
				payers[i] = key.Token
			}
			// Two payer orgs together exceed the owner's cap of 1, and keep their own duration.
			for i, key := range payers {
				req := f.request()
				req.MaxSessionSeconds = 600
				secret, err := f.s.IssueRealtimeGrant(ctx, key, req)
				if err != nil {
					t.Fatal(err)
				}
				lease, err := f.a.AcquireGrant(rt, secret.Token, f.app)
				if err != nil {
					t.Fatalf("payer %d refused by the owner's cap: %v", i, err)
				}
				if lease.MaxDuration != 600*time.Second {
					t.Fatalf("payer %d max duration %v: the owner's duration cap applied", i, lease.MaxDuration)
				}
			}
			// The owner's own realtime session is still held to its cap.
			own, err := f.s.IssueRealtimeGrant(ctx, f.mint, f.request())
			if err != nil {
				t.Fatal(err)
			}
			if err := f.s.SetOrgSessionLimit(ctx, f.org, "", 2); err != nil {
				t.Fatal(err)
			}
			wait, cancel := context.WithTimeout(appcontrol.WithMaxWait(rt, 200*time.Millisecond), 3*time.Second)
			defer cancel()
			if _, err := f.a.AcquireGrant(wait, own.Token, f.app); err == nil {
				t.Fatal("the owner's own session passed its cap of 2 with 2 catalog sessions held")
			}
		})
	}
}

func ptrInt(v int) *int { return &v }
