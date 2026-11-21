package acmecert

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRoute53CLIWritesWaitsAndDeletesTheTXTRecord(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	aws := filepath.Join(dir, "aws")
	script := `#!/bin/sh
printf '%s\n' "$*" >> ` + calls + `
for a in "$@"; do case "$a" in file://*) cat "${a#file://}" >> ` + calls + `; echo >> ` + calls + `;; esac; done
case "$2" in change-resource-record-sets) echo '{"ChangeInfo":{"Id":"/change/C123"}}' ;; esac
`
	if err := os.WriteFile(aws, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	r := Route53CLI{AWS: aws, ZoneID: "Z0123456789ABC"}
	if err := r.SetTXT(t.Context(), "_acme-challenge.w0-1.turn.example.test", "abc"); err != nil {
		t.Fatal(err)
	}
	if err := r.DeleteTXT(t.Context(), "_acme-challenge.w0-1.turn.example.test", "abc"); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(calls)
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 5 {
		t.Fatalf("calls:\n%s", raw)
	}
	var batch struct {
		Changes []struct {
			Action            string
			ResourceRecordSet struct {
				Name, Type      string
				ResourceRecords []struct{ Value string }
			}
		}
	}
	if err := json.Unmarshal([]byte(lines[1]), &batch); err != nil {
		t.Fatal(err)
	}
	c := batch.Changes[0]
	if c.Action != "UPSERT" || c.ResourceRecordSet.Type != "TXT" || c.ResourceRecordSet.Name != "_acme-challenge.w0-1.turn.example.test" ||
		c.ResourceRecordSet.ResourceRecords[0].Value != `"abc"` {
		t.Fatalf("upsert %+v", c)
	}
	if !strings.Contains(lines[0], "--hosted-zone-id Z0123456789ABC") || lines[2] != "route53 wait resource-record-sets-changed --id /change/C123" ||
		!strings.Contains(lines[4], `"Action":"DELETE"`) {
		t.Fatalf("calls:\n%s", raw)
	}
	if err := (Route53CLI{AWS: aws, ZoneID: "not-a-zone"}).SetTXT(t.Context(), "x", "y"); err == nil {
		t.Fatal("invalid zone accepted")
	}
}
