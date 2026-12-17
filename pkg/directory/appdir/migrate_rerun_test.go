package appdir

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Every release runs every migration again (Store.Migrate keeps no applied list), so each
// statement must be safe to repeat. A plain ADD COLUMN or CREATE INDEX succeeds once and then
// fails every later release, as 0099 did on prod.
func TestEveryMigrationIsSafeToRerun(t *testing.T) {
	files, err := filepath.Glob("../../../infra/migrations/*.sql")
	if err != nil || len(files) == 0 {
		t.Fatalf("no migrations found: %v", err)
	}
	unsafe := []*regexp.Regexp{
		regexp.MustCompile(`(?i)\bADD\s+COLUMN\s+(?:IF\s+NOT\s+EXISTS\s+)?`),
		regexp.MustCompile(`(?i)\bCREATE\s+(?:UNIQUE\s+)?INDEX\s+(?:CONCURRENTLY\s+)?(?:IF\s+NOT\s+EXISTS\s+)?`),
		regexp.MustCompile(`(?i)\bCREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?`),
	}
	guarded := regexp.MustCompile(`(?i)IF\s+NOT\s+EXISTS\s*$`)
	addConstraint := regexp.MustCompile(`(?i)\bADD\s+CONSTRAINT\s+([a-z0-9_]+)`)
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		statements, err := splitMigration(string(data))
		if err != nil {
			t.Fatalf("%s: %v", filepath.Base(file), err)
		}
		dropped := map[string]bool{}
		for _, stmt := range statements {
			for _, re := range unsafe {
				for _, m := range re.FindAllString(stmt, -1) {
					if !guarded.MatchString(m) {
						t.Errorf("%s: %q needs IF NOT EXISTS: %s", filepath.Base(file), strings.TrimSpace(m), firstLine(stmt))
					}
				}
			}
			for _, m := range regexp.MustCompile(`(?i)DROP\s+CONSTRAINT\s+IF\s+EXISTS\s+([a-z0-9_]+)`).FindAllStringSubmatch(stmt, -1) {
				dropped[strings.ToLower(m[1])] = true
			}
			for _, m := range addConstraint.FindAllStringSubmatch(stmt, -1) {
				if !dropped[strings.ToLower(m[1])] && !strings.Contains(strings.ToUpper(stmt), "DO $$") {
					t.Errorf("%s: ADD CONSTRAINT %s needs a DROP CONSTRAINT IF EXISTS before it", filepath.Base(file), m[1])
				}
			}
		}
	}
}

func firstLine(stmt string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(stmt), "\n")
	return line
}
