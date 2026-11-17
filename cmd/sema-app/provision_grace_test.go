package main

import (
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/provider/dockerprov"
	"github.com/semaphoreinf/platform/pkg/provider/ec2prov"
)

// A remote VM must boot and enroll before the app's startup timeout begins; a local container
// starts at once. 2026-11-17 W0 released every EC2 worker 60 s after create without this.
func TestWorkerProvisionGraceDefaultsByProvider(t *testing.T) {
	for _, tc := range []struct {
		name     string
		provider any
		flag     time.Duration
		want     time.Duration
	}{
		{"local container", &dockerprov.Provider{}, -1, 0},
		{"local prepared worker", &localWorkerProvider{}, -1, 2 * time.Minute},
		{"EC2 worker", &ec2prov.Launcher{}, -1, 10 * time.Minute},
		{"exec provider VM", nil, -1, 10 * time.Minute},
		{"explicit override", &ec2prov.Launcher{}, 3 * time.Minute, 3 * time.Minute},
		{"explicit zero", &ec2prov.Launcher{}, 0, 0},
	} {
		if got := workerProvisionGrace(tc.provider, tc.flag); got != tc.want {
			t.Errorf("%s: grace %v, want %v", tc.name, got, tc.want)
		}
	}
}
