package main

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Every appdir migration on disk must be in the durable start-up list, in lexical order. The
// three pre-directory migrations (engine sessions, activation, checkpoints) are applied by the
// sessions package, not here.
func TestDefaultAppMigrationsListsEveryDirectoryMigrationInOrder(t *testing.T) {
	entries, err := os.ReadDir("../../infra/migrations")
	if err != nil {
		t.Fatal(err)
	}
	var disk []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			disk = append(disk, e.Name())
		}
	}
	sort.Strings(disk)
	var want []string
	for _, name := range disk {
		switch name {
		case "0001_sessions_init.sql", "0002_activation.sql", "0003_checkpoints.sql":
			continue
		}
		want = append(want, name)
	}
	listed := strings.Split(defaultAppMigrations, ",")
	got := make([]string, len(listed))
	for i, path := range listed {
		got[i] = filepath.Base(path)
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("durable migration list differs from disk\n got %v\nwant %v", got, want)
	}
}
