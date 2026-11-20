package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/provider/dockerprov"
)

func TestFleetCatalogSelectsSeveralPlacements(t *testing.T) {
	ec2 := `{"name":"aws-cpu","provider":"ec2","pricing":{"instance_micros_per_hour":75000},"max_allocations":4,"config":{
		"region":"us-east-1","availability_zone":"us-east-1a","account":"012345678901",
		"image":"ami-0abc","instance_type":"t3.small","subnet":"subnet-private","vpc":"vpc-1",
		"instance_profile":"arn:aws:iam::012345678901:instance-profile/worker","security_group":"sg-worker",
		"control_url":"https://api.example.test","agent_path":"/opt/semaphore/sema-app",
		"agent_sha256":"` + strings.Repeat("a", 64) + `","app_port":18080,"ingress_port":18443,
		"gpu":{"type":"","count":0},"billing":{"increment_seconds":1,"minimum_seconds":60}}}`
	nebius := `{"name":"nebius-cpu","provider":"nebius","pricing":{"instance_micros_per_hour":60000},"config":` + nebiusCatalogConfig + `}`
	path := filepath.Join(t.TempDir(), "providers.json")
	write := func(entries ...string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(`{"profiles":[`+strings.Join(entries, ",")+`]}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	adapters := controllerProviderAdapters(dockerprov.Config{}, nil)
	write(ec2, nebius)
	placements, err := readProviderPlacements(path, []string{"nebius-cpu", "aws-cpu"}, "", adapters)
	if err != nil || len(placements) != 2 || placements[0].name != "nebius-cpu" || placements[1].maxAllocations != 4 ||
		placements[0].maxAllocations != 0 || placements[0].pricing.InstanceMicrosPerHour != 60000 {
		t.Fatalf("placements %+v %v", placements, err)
	}
	for name, selected := range map[string][]string{
		"duplicate": {"aws-cpu", "aws-cpu"},
		"unknown":   {"aws-cpu", "gcp-cpu"},
		"none":      {},
	} {
		if _, err := readProviderPlacements(path, selected, "", adapters); err == nil {
			t.Errorf("%s selection accepted", name)
		}
	}
	if _, err := readProviderPlacements(path, []string{"aws-cpu", "nebius-cpu"}, "ec2", adapters); err == nil {
		t.Error("--provider ec2 accepted for a fleet that includes nebius")
	}
	write(strings.Replace(ec2, `"max_allocations":4`, `"max_allocations":-1`, 1), nebius)
	if _, err := readProviderPlacements(path, []string{"aws-cpu"}, "", adapters); err == nil {
		t.Error("negative max_allocations accepted")
	}
}
