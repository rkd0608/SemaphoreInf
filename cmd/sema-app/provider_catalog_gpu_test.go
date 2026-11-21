package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/provider/dockerprov"
)

// P22-B2: the AWS L4 and A10G catalog examples parse, pin one accelerator and declare a price.
// The AMI and agent digest are placeholders until an approved image build replaces them.
func TestAWSGPUProviderCatalogExamples(t *testing.T) {
	adapters := controllerProviderAdapters(dockerprov.Config{}, nil)
	for _, tc := range []struct{ file, placement, gpuType, instance string }{
		{"aws-gpu-l4.json", "aws-l4", "L4", "g6.xlarge"},
		{"aws-gpu-a10g.json", "aws-a10g", "A10G", "g5.xlarge"},
	} {
		path := filepath.Join("../../infra/provider-catalog", tc.file)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.ToLower(string(raw)), "secret") || strings.Contains(string(raw), "AKIA") {
			t.Fatalf("%s carries credential material", tc.file)
		}
		placements, err := readProviderPlacements(path, []string{tc.placement}, "", adapters)
		if err != nil || len(placements) != 1 {
			t.Fatalf("%s: %v", tc.file, err)
		}
		if p := placements[0]; p.pricing.InstanceMicrosPerHour <= 0 || p.maxAllocations < 1 {
			t.Fatalf("%s price/cap: %+v", tc.file, p)
		}
		t.Setenv("SEMA_EC2_LAUNCHER_CREDENTIALS", "instance-role")
		launcher, err := placements[0].factory()
		if err != nil {
			t.Fatal(err)
		}
		if _, got := launcher.(appdir.ProfiledProvider).LaunchProfile(); got != "012345678901/us-east-1/subnet-private" {
			t.Fatalf("%s placement %q", tc.file, got)
		}
		var doc struct {
			Profiles []struct {
				Config struct {
					InstanceType string `json:"instance_type"`
					GPU          struct {
						Type  string `json:"type"`
						Count int    `json:"count"`
					} `json:"gpu"`
				} `json:"config"`
			} `json:"profiles"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil || len(doc.Profiles) != 1 {
			t.Fatalf("%s: %v", tc.file, err)
		}
		cfg := doc.Profiles[0].Config
		if cfg.GPU.Type != tc.gpuType || cfg.GPU.Count != 1 || cfg.InstanceType != tc.instance {
			t.Fatalf("%s config %+v", tc.file, cfg)
		}
	}
}
