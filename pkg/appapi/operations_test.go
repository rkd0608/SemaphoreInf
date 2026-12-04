package appapi

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func TestPgOrganizationOperationsIsolation(t *testing.T) {
	ctx := t.Context()
	store := pilotTestStore(t)
	const migrations = "../../infra/migrations/"
	if err := store.Migrate(ctx, migrations+"0010_app_organizations.sql", migrations+"0019_app_organization_archive.sql", migrations+"0021_app_service_key_rotation_audit.sql", migrations+"0022_app_service_key_permissions.sql", migrations+"0011_app_deployment_revisions.sql", migrations+"0074_org_app_delete.sql", migrations+"0075_service_key_creator.sql", migrations+"0076_org_registry_limit.sql", migrations+"0077_app_incarnations.sql", migrations+"0024_app_revision_image_identity.sql",
		migrations+"0012_local_rollout_workers.sql", migrations+"0030_app_replica_ingress.sql", migrations+"0056_session_reroute.sql", migrations+"0059_event_outbox.sql", migrations+"0060_console_reads.sql", migrations+"0061_event_stream.sql", migrations+"0062_app_log_batches.sql", migrations+"0064_session_measures.sql", migrations+"0025_local_startup_reports.sql", migrations+"0013_local_rollback.sql",
		migrations+"0014_local_traffic_controls.sql", migrations+"0015_org_usage_index.sql", migrations+"0016_org_usage_window.sql",
		migrations+"0035_replica_timeline.sql", migrations+"0039_app_output_opt_in.sql", migrations+"0040_recycle_failure_reports.sql"); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(t.Context(), "../../infra/migrations/0090_default_app_logs.sql"); err != nil {
		t.Fatal(err)
	}
	server, err := New(store, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.EnableLocalOrganizations(bytes.Repeat([]byte{17}, 32)); err != nil {
		t.Fatal(err)
	}
	h := server.Handler()
	get := func(path, token string, want int) (any, string) {
		t.Helper()
		code, env, raw := call(t, h, http.MethodGet, path, token, nil)
		if code != want {
			t.Fatalf("GET %s returned %d, want %d: %s", path, code, want, raw)
		}
		return env.Data, raw
	}
	newOrg := func(name string) (string, string) {
		t.Helper()
		owner, _, err := store.IssueLocalIdentity(ctx, name, name+"@example.test")
		if err != nil {
			t.Fatal(err)
		}
		org, err := store.CreateOrganization(ctx, owner, name)
		if err != nil {
			t.Fatal(err)
		}
		return owner, org.ID
	}
	ownerA, orgA := newOrg("operations-first")
	ownerB, orgB := newOrg("operations-second")
	rootA, rootB := "/v1/orgs/"+orgA, "/v1/orgs/"+orgB
	reader, err := store.IssueOrgServiceKey(ctx, ownerA, orgA, "operations-reader", []string{appdir.OrgReadApps, appdir.OrgReadLogs, appdir.OrgReadUsage}, 60)
	if err != nil {
		t.Fatal(err)
	}
	deployOnly, err := store.IssueOrgServiceKey(ctx, ownerA, orgA, "operations-ci", []string{appdir.OrgWriteDeploy}, 60)
	if err != nil {
		t.Fatal(err)
	}
	const appA, appB = "alpha", "bravo"
	secret, err := store.CreateOrgSecretVersion(ctx, ownerA, orgA, appA, "local-fixture", func(appdir.OrgSecretVersion) ([]byte, error) {
		return []byte("sealed fixture"), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	base, err := appspec.Parse(echoSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	deploy := func(owner, org, app string, refs []string) appdir.OrgApp {
		t.Helper()
		spec := base
		spec.Name = app
		spec.Recycle = "reuse"
		spec.Env = []string{"FIXTURE_VALUE=private-config-marker"}
		data, err := json.Marshal(spec)
		if err != nil {
			t.Fatal(err)
		}
		digest, err := spec.Digest()
		if err != nil {
			t.Fatal(err)
		}
		result, err := store.DeployOrgApp(ctx, owner, org, app, data, digest, refs)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	activeA := deploy(ownerA, orgA, appA, []string{secret.ID})
	deploy(ownerB, orgB, appB, nil)
	deploy(ownerA, orgA, "empty", nil)
	join := func(id string) appdir.Member {
		t.Helper()
		member, err := store.Join(ctx, appdir.KindAgent, id, "local", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return member
	}
	mA, mB := join("ops-agent-a"), join("ops-agent-b")
	claim := func(app string, member appdir.Member) appdir.LocalRolloutDirectory {
		t.Helper()
		dir := appdir.LocalRolloutDirectory{Store: store, App: app}
		if _, _, ok, err := dir.ClaimSlot(ctx, member, appdir.SlotClaim{ReplicaID: app + "-replica", Host: "127.0.0.1", Port: 9876}); err != nil || !ok {
			t.Fatalf("claim %s: %v", app, err)
		}
		return dir
	}
	dirA, dirB := claim(appA, mA), claim(appB, mB)
	status := func() map[string]any {
		t.Helper()
		data, raw := get(rootA+"/apps/"+appA, reader.Token, http.StatusOK)
		if strings.Contains(raw, "private-config-marker") || strings.Contains(raw, "sealed fixture") {
			t.Fatal("app status exposed private configuration")
		}
		return data.(map[string]any)
	}
	if state := status(); state["traffic_phase"] != "warming" || state["starting_replicas"] != float64(1) || state["available_slots"] != float64(0) {
		t.Fatalf("wrong starting status: %v", state)
	}
	for _, item := range []struct {
		dir    appdir.LocalRolloutDirectory
		member appdir.Member
		tail   string
	}{{dirA, mA, "alpha-log-\x00\xff"}, {dirB, mB, "bravo-log"}} {
		id := item.dir.App + "-replica"
		if err := store.PutLogs(ctx, item.member, id, item.tail); err != nil {
			t.Fatal(err)
		}
		if err := item.dir.Transition(ctx, item.member, id, appdir.StateStarting, appdir.StateReady); err != nil {
			t.Fatal(err)
		}
	}
	// A legacy replica with the same name has no organization revision binding.
	if err := store.AddReplica(ctx, mA, appdir.Replica{
		ID: "legacy", App: appA, SpecSHA256: activeA.SpecSHA256,
		Endpoint: "http://127.0.0.1:9876/echo", Capacity: 1,
	}, false); err != nil {
		t.Fatal(err)
	}
	if err := store.PutLogs(ctx, mA, "legacy", "legacy-log"); err != nil {
		t.Fatal(err)
	}
	if state := status(); state["traffic_phase"] != "serving" || state["available_slots"] != float64(1) || state["session_path"] != "/v1/apps/alpha/sessions" {
		t.Fatalf("wrong ready status: %v", state)
	}
	g, err := appdir.NewGateway(ctx, appdir.GatewayConfig{Store: store, ID: "operations-gateway", TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []struct{ org, app string }{{orgA, appA}, {orgB, appB}} {
		lease, err := g.Acquire(ctx, target.org, target.app)
		if err != nil {
			t.Fatal(err)
		}
		if err := g.Connected(ctx, lease); err != nil {
			t.Fatal(err)
		}
		if target.org == orgA {
			if state := status(); state["open_sessions"] != float64(1) || state["available_slots"] != float64(0) {
				t.Fatalf("wrong occupied status: %v", state)
			}
		}
		for range 2 {
			if err := g.Release(ctx, lease, "client_disconnected", true); err != nil {
				t.Fatal(err)
			}
		}
	}
	failedHandshake, err := g.Acquire(ctx, orgA, appA)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Release(ctx, failedHandshake, "handshake_failed", false); err != nil {
		t.Fatal(err)
	}
	ledger, err := store.UsageRows(ctx)
	if err != nil || len(ledger) != 2 {
		t.Fatalf("usage ledger: %v, %v", ledger, err)
	}
	logs, raw := get(rootA+"/apps/alpha/logs", reader.Token, http.StatusOK)
	items := logs.([]any)
	var output, platform bool
	for _, rawItem := range items {
		item := rawItem.(map[string]any)
		output = output || (item["tail"] == "alpha-log-??" && item["updated_at"] != "")
		platform = platform || item["state"] == "platform"
	}
	if !output || !platform {
		t.Fatalf("wrong log snapshot: %s", raw)
	}
	// A replacement lease for the same agent ID cannot rewrite an earlier epoch's snapshot.
	if err := store.PutLogs(ctx, join(mA.ID), "alpha-replica", "stale-epoch-overwrite"); err != nil {
		t.Fatal(err)
	}
	if _, raw := get(rootA+"/apps/alpha/logs", reader.Token, http.StatusOK); strings.Contains(raw, "stale-epoch-overwrite") {
		t.Fatal("replacement agent overwrote a previous epoch's snapshot")
	}
	if data, _ := get(rootA+"/apps/empty/logs", reader.Token, http.StatusOK); len(data.([]any)) != 0 {
		t.Fatalf("new app has unexpected logs: %v", data)
	}
	// Diagnostics (OPS-03): the app's platform events and failures, as JSON or plain text,
	// with logs:read authority, never another organization's.
	diag, raw := get(rootA+"/apps/alpha/diagnostics", reader.Token, http.StatusOK)
	if view := diag.(map[string]any); len(view["events"].([]any)) == 0 || view["output_retention_hours"] != float64(appdir.AppOutputRetentionHours) ||
		view["failures"] == nil || strings.Contains(raw, appB) || strings.Contains(raw, "bravo") {
		t.Fatalf("diagnostics: %s", raw)
	}
	textRequest := httptest.NewRequest(http.MethodGet, rootA+"/apps/alpha/diagnostics?format=text", nil)
	textRequest.Header.Set("Authorization", "Bearer "+reader.Token)
	textReply := httptest.NewRecorder()
	h.ServeHTTP(textReply, textRequest)
	if textReply.Code != http.StatusOK || !strings.HasPrefix(textReply.Header().Get("Content-Type"), "text/plain") ||
		textReply.Header().Get("Cache-Control") != "no-store" || !strings.Contains(textReply.Body.String(), "platform events") {
		t.Fatalf("text diagnostics: %d %v %q", textReply.Code, textReply.Header(), textReply.Body.String())
	}
	get(rootA+"/apps/alpha/diagnostics?format=yaml", reader.Token, http.StatusBadRequest)
	get(rootA+"/apps/alpha/diagnostics", ownerB, http.StatusNotFound)
	get(rootA+"/apps/alpha/diagnostics", deployOnly.Token, http.StatusForbidden)
	usage, raw := get(rootA+"/usage", reader.Token, http.StatusOK)
	totals := usage.(map[string]any)["apps"].([]any)
	if len(totals) != 2 || strings.Contains(raw, appB) || totals[0].(map[string]any)["sessions"] != float64(1) ||
		totals[1].(map[string]any)["sessions"] != float64(0) {
		t.Fatalf("wrong organization usage: %s", raw)
	}
	for _, row := range ledger {
		if row.TenantID == orgA && totals[0].(map[string]any)["session_minutes"] != row.SessionMinutes {
			t.Fatal("usage total disagrees with the settled ledger")
		}
	}
	for _, path := range []string{"/apps", "/apps/alpha", "/apps/alpha/logs", "/usage"} {
		get(rootA+path, ownerB, http.StatusNotFound)
		get(rootA+path, deployOnly.Token, http.StatusForbidden)
	}
	get(rootB+"/apps/alpha/logs", ownerB, http.StatusNotFound)
	get(rootB+"/usage?app=alpha", ownerB, http.StatusNotFound)
	get(rootA+"/usage?app=alpha&after=alpha", reader.Token, http.StatusBadRequest)
	get(rootA+"/usage?app=alpha", reader.Token, http.StatusOK)
	var billed appdir.Usage
	for _, row := range ledger {
		if row.TenantID == orgA {
			billed = row
		}
	}
	if billed.SessionID == "" {
		t.Fatal("missing first organization's metered session")
	}
	window := func(from, to time.Time) string {
		return (url.Values{"from": {from.UTC().Format(time.RFC3339Nano)}, "to": {to.UTC().Format(time.RFC3339Nano)}}).Encode()
	}
	reportPath := rootA + "/usage/report"
	query := window(billed.EndedAt, billed.EndedAt.Add(time.Microsecond))
	_, reportBody := get(reportPath+"?"+query, reader.Token, http.StatusOK)
	var report struct{ Data appdir.OrgUsageReport }
	if err := json.Unmarshal([]byte(reportBody), &report); err != nil {
		t.Fatal(err)
	}
	if report.Data.SessionCount != 1 || report.Data.SessionMinutes != billed.SessionMinutes ||
		len(report.Data.Sessions) != 1 || report.Data.Sessions[0].SessionID != billed.SessionID ||
		!report.Data.Sessions[0].EndedAt.Equal(billed.EndedAt) || report.Data.Sessions[0].EndReason != "client_disconnected" ||
		strings.Contains(reportBody, failedHandshake.SessionID) {
		t.Fatalf("wrong inclusive-start report: %s", reportBody)
	}
	excluded, _ := get(reportPath+"?"+window(billed.EndedAt.Add(-time.Hour), billed.EndedAt), reader.Token, http.StatusOK)
	if excluded.(map[string]any)["session_count"] != float64(0) {
		t.Fatalf("exclusive end returned a session: %v", excluded)
	}
	broad := window(billed.EndedAt.Add(-time.Hour), billed.EndedAt.Add(time.Hour))
	data, _ := get(reportPath+"?"+broad, reader.Token, http.StatusOK)
	if data.(map[string]any)["session_count"] != float64(1) {
		t.Fatalf("wide window exposed a foreign session: %v", data)
	}
	r := httptest.NewRequest(http.MethodGet, reportPath+".csv?"+query, nil)
	r.Header.Set("Authorization", "Bearer "+reader.Token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/csv; charset=utf-8" ||
		w.Header().Get("Cache-Control") != "no-store" || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment;") {
		t.Fatalf("wrong CSV response: %d, %v", w.Code, w.Header())
	}
	records, err := csv.NewReader(w.Body).ReadAll()
	if err != nil || len(records) != 3 || records[1][1] != billed.SessionID || records[1][6] != "client_disconnected" ||
		records[2][0] != "total" || records[2][7] != "1" || records[2][8] != records[1][8] || records[2][9] != records[1][9] {
		t.Fatalf("CSV differed from the report: %v, %v", records, err)
	}
	minutes, err := strconv.ParseFloat(records[2][8], 64)
	if err != nil || minutes != report.Data.SessionMinutes || records[1][5] != billed.EndedAt.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("CSV total or end timestamp disagreed with the ledger: %v, %v", records, err)
	}
	// OPS-01: records carry organization and revision; an admission that never connected is a
	// zero-minute diagnostic outside the totals, in JSON and CSV alike.
	_, fullBody := get(reportPath+"?"+broad, reader.Token, http.StatusOK)
	var full struct{ Data appdir.OrgUsageReport }
	if err := json.Unmarshal([]byte(fullBody), &full); err != nil {
		t.Fatal(err)
	}
	if d := full.Data; d.SessionCount != 1 || len(d.Sessions) != 1 || d.Sessions[0].OrgID != orgA || d.Sessions[0].Revision != activeA.ActiveRevision ||
		d.UnconnectedCount != 1 || len(d.Unconnected) != 1 || d.Unconnected[0].SessionID != failedHandshake.SessionID ||
		d.Unconnected[0].EndReason != "handshake_failed" || d.Unconnected[0].SessionMinutes != 0 || d.SessionMinutes != billed.SessionMinutes {
		t.Fatalf("export records: %s", fullBody)
	}
	csvRequest := httptest.NewRequest(http.MethodGet, reportPath+".csv?"+broad, nil)
	csvRequest.Header.Set("Authorization", "Bearer "+reader.Token)
	csvReply := httptest.NewRecorder()
	h.ServeHTTP(csvReply, csvRequest)
	full4, err := csv.NewReader(csvReply.Body).ReadAll()
	if err != nil || len(full4) != 4 || full4[0][11] != "org_id" || full4[0][12] != "revision_id" ||
		full4[1][0] != "session" || full4[1][11] != orgA || full4[1][12] != activeA.ActiveRevision ||
		full4[2][0] != "unconnected" || full4[2][1] != failedHandshake.SessionID || full4[2][4] != "" || full4[2][6] != "handshake_failed" ||
		full4[2][7] != "0" || full4[2][8] != "0" || full4[3][0] != "total" || full4[3][7] != "1" || full4[3][8] != full4[1][8] {
		t.Fatalf("CSV export records: %v %v", full4, err)
	}
	get(reportPath+".csv?"+broad, ownerB, http.StatusNotFound)
	get(reportPath+"?"+broad, deployOnly.Token, http.StatusForbidden)
	get(rootB+"/usage/report?"+broad+"&app=alpha", ownerB, http.StatusNotFound)
	get(reportPath+"?"+broad+"&app=alpha", reader.Token, http.StatusOK)
	get(reportPath+"?"+broad+"&app=alpha&app=alpha", reader.Token, http.StatusBadRequest)
	get(reportPath+"?"+window(billed.EndedAt, billed.EndedAt), reader.Token, http.StatusBadRequest)
	get(reportPath+"?"+window(billed.EndedAt, billed.EndedAt.Add(32*24*time.Hour)), reader.Token, http.StatusBadRequest)
	get(reportPath+"?"+window(billed.EndedAt.Add(time.Nanosecond), billed.EndedAt.Add(time.Second)), reader.Token, http.StatusBadRequest)
	get(reportPath+"?from=2026-11-11T00%3A00%3A00%2B00%3A00&to=2026-11-12T00%3A00%3A00Z", reader.Token, http.StatusBadRequest)
	for i := range 100 {
		deploy(ownerA, orgA, fmt.Sprintf("page-%03d", i), nil)
	}
	for _, path := range []string{"/apps", "/usage"} {
		data, raw := get(rootA+path, reader.Token, http.StatusOK)
		page := data.(map[string]any)
		if len(page["apps"].([]any)) != 100 || page["next_after"] != "page-097" ||
			strings.Contains(raw, secret.ID) || strings.Contains(raw, "private-config-marker") || strings.Contains(raw, appB) {
			t.Fatalf("wrong bounded projection or cursor for %s", path)
		}
		data, _ = get(rootA+path+"?after=page-097", reader.Token, http.StatusOK)
		page = data.(map[string]any)
		remaining := page["apps"].([]any)
		if len(remaining) != 2 || remaining[0].(map[string]any)["app"] != "page-098" || page["next_after"] != nil {
			t.Fatalf("wrong final page for %s: %v", path, page)
		}
	}
	if err := store.RevokeOrgServiceKey(ctx, ownerA, orgA, reader.ID); err != nil {
		t.Fatal(err)
	}
	get(rootA+"/apps/alpha/logs", reader.Token, http.StatusUnauthorized)
	get(reportPath+".csv?"+broad, reader.Token, http.StatusUnauthorized)
}

func TestUsageCSVProtectsSpreadsheetText(t *testing.T) {
	report := appdir.OrgUsageReport{SessionCount: 1, SessionMinutes: 1, App: "-edge", Sessions: []appdir.OrgUsageSession{{
		SessionID: "abc", App: "-edge", ReplicaID: "=formula", EndReason: "\t+formula", SessionMinutes: 1,
	}}}
	data, err := orgUsageCSV(report)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(bytes.NewReader(data)).ReadAll()
	if err != nil || len(rows) != 3 || rows[1][2] != "'-edge" || rows[1][3] != "'=formula" || rows[1][6] != "'\t+formula" || rows[2][2] != "'-edge" {
		t.Fatalf("formula text was not escaped: %v, %v", rows, err)
	}
}
