package appapi

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5" //nolint:depguard // test fixture opens a private schema

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func exerciseSettledSessionTiming(t *testing.T, ctx context.Context, store *appdir.Store, db *pgx.Conn,
	handler http.Handler, session, owner, foreignOwner, root, foreign, app, mintKey string,
) {
	t.Helper()
	var revision string
	if err := db.QueryRow(ctx, "SELECT org_revision_id FROM app_sessions WHERE session_id=$1", session).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	org := strings.TrimPrefix(root, "/v1/orgs/")
	value := 2.5
	observation := appdir.SessionTimingInput{
		SessionID: session, Org: org, App: app, Revision: revision,
		Measurement: appdir.SessionTimingMeasurement{
			Version: 1, Transport: "websocket", WorkloadSHA256: strings.Repeat("a", 64),
			FirstUsefulMS: &value, MaxReceiveGapMS: &value, MatchedEchoMS: &value,
		},
	}
	const writeURL = "/v1/operator/session-timing"
	readURL := root + "/apps/" + app + "/telemetry/sessions/" + session
	check := func(method, path, key string, body any, want int) any {
		t.Helper()
		code, response, raw := call(t, handler, method, path, key, body)
		if code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, code, want, raw)
		}
		return response.Data
	}
	write := func(key string, want int, batch ...appdir.SessionTimingInput) {
		t.Helper()
		check(http.MethodPost, writeURL, key, map[string]any{"sessions": batch}, want)
	}
	scoped, err := store.IssueOrgAppReadKey(ctx, owner, org, app, "timing reader", []string{appdir.OrgReadUsage}, 600)
	if err != nil {
		t.Fatal(err)
	}
	write(owner, http.StatusUnauthorized, observation)
	bigBatch := make([]appdir.SessionTimingInput, appdir.MaxSessionTimingBatch+1)
	for i := range bigBatch {
		bigBatch[i] = observation
		bigBatch[i].SessionID = fmt.Sprintf("%032x", i+1)
	}
	write(admin, http.StatusBadRequest, bigBatch...)
	check(http.MethodPost, writeURL, admin, map[string]any{
		"sessions": []any{map[string]string{"payload": "not accepted"}},
	}, http.StatusBadRequest)
	badRevision := observation
	badRevision.Revision = "rev-unrelated"
	write(admin, http.StatusNotFound, badRevision)
	badTransport := observation
	badTransport.Measurement.Transport = "webrtc"
	badTransport.Measurement.MatchedEchoMS = nil
	write(admin, http.StatusNotFound, badTransport)
	badSession := observation
	badSession.SessionID = strings.Repeat("0", 32)
	write(admin, http.StatusNotFound, observation, badSession)
	check(http.MethodGet, readURL, scoped.Token, nil, http.StatusNotFound) // Batch rolled back.
	write(admin, http.StatusOK, observation)
	write(admin, http.StatusOK, observation)
	changed := observation
	different := 8.25
	changed.Measurement.MatchedEchoMS = &different
	write(admin, http.StatusConflict, changed)
	record := check(http.MethodGet, readURL, scoped.Token, nil, http.StatusOK).(map[string]any)
	if record["revision_id"] != revision || record["session_id"] != session ||
		record["measurement"].(map[string]any)["matched_echo_ms"] != value || record["settled_minutes"].(float64) <= 0 {
		t.Fatalf("unexpected timing record: %+v", record)
	}
	check(http.MethodGet, readURL, foreignOwner, nil, http.StatusNotFound)
	check(http.MethodGet, foreign+"/apps/foreign-echo/telemetry/sessions/"+session, foreignOwner, nil, http.StatusNotFound)
	check(http.MethodGet, root+"/apps/foreign-echo/telemetry/sessions/"+session, scoped.Token, nil, http.StatusNotFound)
	check(http.MethodGet, readURL, mintKey, nil, http.StatusForbidden)
	// Verify both cutoff visibility and physical deletion, keeping the referenced usage row.
	if _, err := db.Exec(ctx, "UPDATE app_session_timing SET ended_at=now()-interval '31 days' WHERE session_id=$1", session); err != nil {
		t.Fatal(err)
	}
	check(http.MethodGet, readURL, scoped.Token, nil, http.StatusNotFound)
	if n, err := store.PurgeSessionTiming(ctx); err != nil || n != 1 {
		t.Fatalf("purge removed %d observations, err %v", n, err)
	}
	var usageRows, timingRows int
	if err := db.QueryRow(ctx, `SELECT (SELECT count(*) FROM app_usage WHERE session_id=$1),
 (SELECT count(*) FROM app_session_timing WHERE session_id=$1)`, session).Scan(&usageRows, &timingRows); err != nil || usageRows != 1 || timingRows != 0 {
		t.Fatalf("purge must remove timing only: usage=%d timing=%d err=%v", usageRows, timingRows, err)
	}
}
