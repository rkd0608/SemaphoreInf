package appdir_test

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// The live event stream end to end: the real API and store, a state change reaching a
// follower within two seconds, another organization refused, and a resume after a drop.
func TestPgEventStreamThroughTheAPI(t *testing.T) {
	dsn := os.Getenv("SEMA_TEST_PG")
	if dsn == "" {
		t.Skip("SEMA_TEST_PG not set")
	}
	ctx := context.Background()
	schema := fmt.Sprintf("stream_api_%d", time.Now().UnixNano())
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	store, err := appdir.Open(ctx, dsn+sep+"search_path="+schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		store.Close()
		_, _ = admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
		_ = admin.Close(ctx)
	})
	m := "../../../infra/migrations/"
	if err := store.Migrate(ctx, m+"0004_app_directory.sql", m+"0005_app_registry.sql", m+"0006_app_allocations.sql",
		m+"0010_app_organizations.sql", m+"0019_app_organization_archive.sql", m+"0021_app_service_key_rotation_audit.sql",
		m+"0022_app_service_key_permissions.sql", m+"0059_event_outbox.sql", m+"0060_console_reads.sql", m+"0061_event_stream.sql", m+"0062_app_log_batches.sql", m+"0064_session_measures.sql", m+"0077_app_incarnations.sql"); err != nil {
		t.Fatal(err)
	}
	server, err := appapi.New(store, "admin-token-0123456789abcdef0123456789", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.EnableLocalOrganizations(bytes.Repeat([]byte{17}, 32)); err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(server.Handler())
	defer api.Close()
	newOrg := func(name string) (string, string) {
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
	owner, org := newOrg("stream-first")
	stranger, _ := newOrg("stream-second")
	open := func(token, lastID string) *http.Response {
		req, _ := http.NewRequest(http.MethodGet, api.URL+"/v1/orgs/"+org+"/events/stream", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		if lastID != "" {
			req.Header.Set("Last-Event-ID", lastID)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	if resp := open(stranger, ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("another organization's owner: %d", resp.StatusCode)
	}
	resp := open(owner, "")
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("owner: %d", resp.StatusCode)
	}
	lines := make(chan string, 64)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	insert := func(subject string) {
		if _, err := admin.Exec(ctx, `INSERT INTO `+schema+`.app_events (kind, tenant_id, app, subject) VALUES ('session.ended', $1, 'voice', $2)`, org, subject); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(100 * time.Millisecond) // the stream has started from "now"
	sent := time.Now()
	insert("first")
	var lastID string
	for got := false; !got; {
		select {
		case line, ok := <-lines:
			if !ok {
				t.Fatal("stream closed")
			}
			if strings.HasPrefix(line, "id: ") {
				lastID = strings.TrimPrefix(line, "id: ")
			}
			got = strings.Contains(line, `"subject":"first"`)
		case <-time.After(2 * time.Second):
			t.Fatal("event did not arrive within 2 s")
		}
	}
	if lag := time.Since(sent); lag > 2*time.Second {
		t.Fatalf("lag %v", lag)
	}
	_ = resp.Body.Close() // the network drops
	insert("while-away")
	resumed := open(owner, lastID)
	defer func() { _ = resumed.Body.Close() }()
	sc := bufio.NewScanner(resumed.Body)
	deadline := time.Now().Add(3 * time.Second)
	for sc.Scan() && time.Now().Before(deadline) {
		if strings.Contains(sc.Text(), `"subject":"first"`) {
			t.Fatal("resume repeated an event")
		}
		if strings.Contains(sc.Text(), `"subject":"while-away"`) {
			return
		}
	}
	t.Fatal("resume missed the event sent while away")
}
