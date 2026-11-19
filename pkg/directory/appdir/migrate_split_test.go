package appdir

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSplitMigrationKeepsDollarQuotedBodiesWhole(t *testing.T) {
	text := "-- header\nCREATE TABLE t (a int); -- trailing\n\nCREATE FUNCTION f() RETURNS trigger LANGUAGE plpgsql AS $$\nBEGIN\n    INSERT INTO t VALUES (1);\n    RETURN NEW;\nEND $$;\nCREATE TRIGGER x AFTER INSERT ON t\n    FOR EACH ROW EXECUTE FUNCTION f();\nDO $$ BEGIN PERFORM 1; END $$;\n"
	got, err := splitMigration(text)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || !strings.Contains(got[1], "RETURN NEW;") || !strings.HasPrefix(got[2], "CREATE TRIGGER") || !strings.HasPrefix(got[3], "DO $$") {
		t.Fatalf("statements %q", got)
	}
	if strings.Contains(got[0], "trailing") {
		t.Fatal("comment kept outside a body")
	}
	for _, bad := range []string{"CREATE TABLE t (a int)", "CREATE FUNCTION f() AS $$\nBEGIN\n"} {
		if _, err := splitMigration(bad); err == nil {
			t.Fatalf("accepted unterminated %q", bad)
		}
	}
}

// Every existing migration still splits into the same statements as before the change: the
// old rule cut at each line ending in ";", which only differs inside multi-line $$ bodies.
func TestEveryMigrationSplits(t *testing.T) {
	files, err := filepath.Glob("../../../infra/migrations/*.sql")
	if err != nil || len(files) < 50 {
		t.Fatalf("migrations: %d %v", len(files), err)
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		got, err := splitMigration(string(data))
		if err != nil {
			t.Fatalf("%s: %v", filepath.Base(f), err)
		}
		if multiLineBody(string(data)) {
			continue // only new migrations use multi-line bodies
		}
		if want := oldSplit(string(data)); strings.Join(got, "\x00") != strings.Join(want, "\x00") {
			t.Fatalf("%s splits differently than before", filepath.Base(f))
		}
	}
}

func multiLineBody(text string) bool {
	for _, line := range strings.Split(text, "\n") {
		if strings.Count(line, "$$")%2 == 1 {
			return true
		}
	}
	return false
}

// oldSplit is the runner's rule before multi-line bodies were allowed.
func oldSplit(text string) []string {
	var out []string
	var stmt strings.Builder
	for _, line := range strings.Split(text, "\n") {
		if i := strings.Index(line, "--"); i >= 0 {
			line = line[:i]
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		stmt.WriteString(line)
		stmt.WriteString("\n")
		if strings.HasSuffix(strings.TrimSpace(line), ";") {
			out = append(out, stmt.String())
			stmt.Reset()
		}
	}
	return out
}
