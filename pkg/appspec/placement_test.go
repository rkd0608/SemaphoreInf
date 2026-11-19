package appspec

import (
	"strings"
	"testing"
)

func TestPlacementValidation(t *testing.T) {
	gpu := GPU{Type: "L4", Count: 1}
	cases := []struct {
		p   Placement
		gpu GPU
		ok  bool
	}{
		{Placement{}, GPU{}, true},
		{Placement{Providers: []string{"aws", "nebius"}}, GPU{}, true},
		{Placement{Providers: []string{"aws", "aws"}}, GPU{}, false},
		{Placement{Providers: []string{"AWS"}}, GPU{}, false},
		{Placement{Providers: []string{"ec2:us-east-1"}}, GPU{}, false},
		{Placement{Providers: strings.Fields("a b c d e f g h i")}, GPU{}, false},
		{Placement{GPUTypes: []string{"L4", "L40S"}}, gpu, true},
		{Placement{GPUTypes: []string{"L40S"}}, gpu, false}, // gpu.type must be listed
		{Placement{GPUTypes: []string{"L4"}}, GPU{}, false}, // types need a count
		{Placement{GPUTypes: []string{"L4", "L4"}}, gpu, false},
		{Placement{GPUTypes: []string{" L4"}}, gpu, false},
	}
	for _, c := range cases {
		if err := c.p.validate(c.gpu); (err == nil) != c.ok {
			t.Errorf("%+v %+v: %v", c.p, c.gpu, err)
		}
	}
}

func TestSpecAllows(t *testing.T) {
	s := Spec{GPU: GPU{Type: "L4", Count: 1}}
	if !s.AllowsProvider("anything") || !s.AllowsGPU(GPU{Type: "L4", Count: 1}) || s.AllowsGPU(GPU{Type: "L40S", Count: 1}) {
		t.Fatal("no placement: any provider, preferred GPU only")
	}
	s.Placement = &Placement{Providers: []string{"nebius"}, GPUTypes: []string{"L4", "L40S"}}
	if s.AllowsProvider("aws") || !s.AllowsProvider("nebius") || !s.AllowsGPU(GPU{Type: "L40S", Count: 1}) || s.AllowsGPU(GPU{Type: "L40S", Count: 2}) {
		t.Fatal("placement lists not honoured")
	}
}
