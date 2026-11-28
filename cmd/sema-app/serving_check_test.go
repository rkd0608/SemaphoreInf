package main

import (
	"context"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func TestPreparedServingCheckFlag(t *testing.T) {
	if set, err := preparedServingSet(appdir.ServingCheckDirectory, 10*time.Second); err != nil || set != nil {
		t.Fatalf("directory check built a local set: %v %v", set, err)
	}
	set, err := preparedServingSet(appdir.ServingCheckLocal, 10*time.Second)
	if err != nil || set == nil {
		t.Fatalf("local check: %v %v", set, err)
	}
	if err := set.Serving(context.Background(), "r", 1); err == nil {
		t.Fatal("a new local set served before the agent reconciled")
	}
	if _, err := preparedServingSet("both", 10*time.Second); err == nil {
		t.Fatal("unknown serving check accepted")
	}
}
