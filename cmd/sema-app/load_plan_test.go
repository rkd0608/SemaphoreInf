package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/loadtest"
)

func TestLoadExplicitPlanRequiresNoCredentials(t *testing.T) {
	t.Setenv("SEMA_API_KEY", "")
	t.Setenv("SEMA_API_URL", "")
	dir := t.TempDir()
	source, out := filepath.Join(dir, "workload.json"), filepath.Join(dir, "plan.json")
	workload := `{"app":"echo","gateway_url":"ws://127.0.0.1","sessions":2,"concurrency":2,"dial_timeout_s":5,"arrivals":[{"offset_ms":0,"duration_ms":30000},{"offset_ms":100,"duration_ms":180000}],"probe":{"media":[{"text":"echo"}],"cadence_ms":20,"first_media":{"text_contains":"echo"}}}`
	if err := os.WriteFile(source, []byte(workload), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runLoad([]string{"--workload", source, "--plan", "--out", out}); err != nil {
		t.Fatal(err)
	}
	var plan struct {
		WorkloadSHA256 string             `json:"workload_sha256"`
		ArrivalSHA256  string             `json:"arrival_sha256"`
		Arrivals       []loadtest.Arrival `json:"arrivals"`
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &plan); err != nil {
		t.Fatal(err)
	}
	w, sha, err := loadtest.Load(source)
	if err != nil || plan.WorkloadSHA256 != sha || plan.ArrivalSHA256 != w.ArrivalSHA256() || len(plan.Arrivals) != 2 {
		t.Fatalf("plan identity mismatch: %+v %v", plan, err)
	}
	if err := runLoad([]string{"--workload", source, "--out", out}); err == nil {
		t.Fatal("execution accepted missing credentials")
	}
}

func TestLoadExplicitPythonPlanMatchesStrictGoControls(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(t.TempDir(), "plan")
	cmd := exec.Command("python3", filepath.Join(root, "infra/localstack/capacity_experiments.py"), "plan",
		"--input", filepath.Join(root, "infra/localstack/tests/fixtures/plan28-capacity-controls.json"), "--out", directory)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("offline planner: %v: %s", err, output)
	}
	data, err := os.ReadFile(filepath.Join(directory, "plan.json"))
	if err != nil {
		t.Fatal(err)
	}
	var plan struct {
		Arms []struct {
			ID             string `json:"id"`
			WorkloadSHA256 string `json:"workload_sha256"`
			ArrivalSHA256  string `json:"arrival_sha256"`
		} `json:"arms"`
	}
	if err := json.Unmarshal(data, &plan); err != nil {
		t.Fatal(err)
	}
	if len(plan.Arms) != 12 {
		t.Fatal("missing cohort arms")
	}
	for _, arm := range plan.Arms {
		path := filepath.Join(directory, arm.ID+".workload.json")
		w, sha, err := loadtest.Load(path)
		if err != nil || sha != arm.WorkloadSHA256 || w.ArrivalSHA256() != arm.ArrivalSHA256 {
			t.Fatalf("%s plan mismatch: %v", arm.ID, err)
		}
		specPath := filepath.Join(directory, arm.ID+".app.json")
		spec, err := appspec.Load(specPath)
		if err != nil {
			t.Fatalf("%s spec: %v", arm.ID, err)
		}
		validatedPath := filepath.Join(directory, arm.ID+".validated.json")
		if err := runLoad([]string{"--workload", path, "--spec", specPath, "--plan", "--out", validatedPath}); err != nil {
			t.Fatal(err)
		}
		validated, err := os.ReadFile(validatedPath)
		if err != nil {
			t.Fatal(err)
		}
		var record struct {
			SpecFileSHA256   string `json:"spec_file_sha256"`
			NativeSpecSHA256 string `json:"native_spec_sha256"`
		}
		if err := json.Unmarshal(validated, &record); err != nil {
			t.Fatal(err)
		}
		native, err := spec.Digest()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(specPath)
		if err != nil {
			t.Fatal(err)
		}
		if record.NativeSpecSHA256 != native || record.SpecFileSHA256 != fmt.Sprintf("%x", sha256.Sum256(raw)) {
			t.Fatal("offline native/file digest binding differs")
		}
		if arm.ID == plan.Arms[0].ID {
			spec.Name = "different"
			bad, _ := json.Marshal(spec)
			badPath := filepath.Join(directory, "mismatched.app.json")
			if err := os.WriteFile(badPath, bad, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := runLoad([]string{"--workload", path, "--spec", badPath, "--plan", "--out", validatedPath}); err == nil {
				t.Fatal("offline validation accepted a different app")
			}
		}
	}
}

// Plan 31 M0: the session journal keeps one synced JSON line per finished attempt next to the
// report, so a killed load still leaves its evidence.
func TestLoadJournalKeepsEachFinishedSession(t *testing.T) {
	out := filepath.Join(t.TempDir(), "soak.json")
	journal, err := openLoadJournal(out)
	if err != nil {
		t.Fatal(err)
	}
	journal.record(loadtest.Result{Index: 0, Attempt: 1, Outcome: loadtest.OutcomeOK})
	journal.record(loadtest.Result{Index: 1, Attempt: 1, Outcome: loadtest.OutcomeConnectError})
	// Read before close: the lines must already be on disk.
	raw, err := os.ReadFile(loadJournalPath(out))
	if err != nil {
		t.Fatal(err)
	}
	journal.close()
	if loadJournalPath(out) != filepath.Join(filepath.Dir(out), "soak.sessions.jsonl") {
		t.Fatalf("journal path %s", loadJournalPath(out))
	}
	var rows []loadtest.Result
	for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
		var r loadtest.Result
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, r)
	}
	if len(rows) != 2 || rows[0].Outcome != loadtest.OutcomeOK || rows[1].Index != 1 {
		t.Fatalf("journal rows %+v", rows)
	}
}
