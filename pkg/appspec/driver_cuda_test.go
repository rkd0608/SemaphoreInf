package appspec

import (
	"encoding/json"
	"os"
	"strconv"
	"testing"
)

func TestDriverCUDAMax(t *testing.T) {
	for driver, want := range map[string]CUDAVersion{
		"575.57.08": {12, 9}, "580.196.11": {13, 0}, "595.112.13": {13, 2},
	} {
		got, err := DriverCUDAMax(driver)
		if err != nil || got != want {
			t.Fatalf("%s: %v %v, want %v", driver, got, err, want)
		}
	}
	for _, bad := range []string{"", "575", "620.73.04", "575.57.08;rm", "5750.1.1"} {
		if _, err := DriverCUDAMax(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestCUDAVersionRuns(t *testing.T) {
	r575, r595 := CUDAVersion{12, 9}, CUDAVersion{13, 2}
	if r575.Runs(CUDAVersion{13, 2}) {
		t.Fatal("a CUDA 12.9 driver must not run a CUDA 13.2 image (2026-12-16)")
	}
	if !r595.Runs(CUDAVersion{12, 9}) || !r595.Runs(CUDAVersion{13, 2}) || !r575.Runs(CUDAVersion{12, 8}) {
		t.Fatal("newer drivers run older CUDA builds")
	}
	if !(CUDAVersion{}).Runs(CUDAVersion{13, 2}) {
		t.Fatal("an unknown driver never refuses")
	}
}

// The image builder and the catalog generators read the JSON mirror of the table.
func TestDriverCUDATableMatchesImageTooling(t *testing.T) {
	raw, err := os.ReadFile("../../infra/worker-ami/gpu/driver-cuda.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Branches map[string]string `json:"branches"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Branches) != len(DriverCUDA) {
		t.Fatalf("driver-cuda.json has %d branches, Go has %d", len(file.Branches), len(DriverCUDA))
	}
	for branch, text := range file.Branches {
		n, _ := strconv.Atoi(branch)
		v, err := ParseCUDAVersion(text)
		if err != nil || DriverCUDA[n] != v {
			t.Fatalf("branch %s: json %s, Go %v", branch, text, DriverCUDA[n])
		}
	}
}
