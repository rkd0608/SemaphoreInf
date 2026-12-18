package modelapi

import (
	"errors"
	"testing"
)

func TestCostPlusPrice(t *testing.T) {
	// $3/GPU-hour, one GPU, 10 sessions per replica at 50% utilisation:
	// cost/min = 3_000_000 / (60 × 10 × 0.5) = 10_000 micros; ÷ (1 − 0.5) = 20_000.
	in := PriceInputs{GPUHourlyCostMicros: 3_000_000, GPUsPerReplica: 1, SessionsPerReplica: 10, UtilisationBP: 5000, MarginBP: 5000}
	got, err := CostPlusPrice(in)
	if err != nil || got != 20_000 {
		t.Fatalf("CostPlusPrice = %d, %v; want 20000", got, err)
	}
	// Rounds up to whole micro-USD: 1_000_000 / (60 × 7 × 0.4) / 0.6 = 9920.63… → 9921.
	in = PriceInputs{GPUHourlyCostMicros: 1_000_000, GPUsPerReplica: 1, SessionsPerReplica: 7, UtilisationBP: 4000, MarginBP: 4000}
	if got, err := CostPlusPrice(in); err != nil || got != 9921 {
		t.Fatalf("CostPlusPrice = %d, %v; want 9921", got, err)
	}
	// Two GPUs double the cost.
	in = PriceInputs{GPUHourlyCostMicros: 3_000_000, GPUsPerReplica: 2, SessionsPerReplica: 10, UtilisationBP: 5000, MarginBP: 5000}
	if got, _ := CostPlusPrice(in); got != 40_000 {
		t.Fatalf("two GPUs = %d", got)
	}
}

func TestCostPlusPriceRefusesBadInputs(t *testing.T) {
	base := PriceInputs{GPUHourlyCostMicros: 3_000_000, GPUsPerReplica: 1, SessionsPerReplica: 10, UtilisationBP: 5000, MarginBP: 5000}
	cases := map[string]func(*PriceInputs){
		"below margin floor": func(p *PriceInputs) { p.MarginBP = 3999 },
		"margin too high":    func(p *PriceInputs) { p.MarginBP = 9501 },
		"no gpu cost":        func(p *PriceInputs) { p.GPUHourlyCostMicros = 0 },
		"nine gpus":          func(p *PriceInputs) { p.GPUsPerReplica = 9 },
		"no sessions":        func(p *PriceInputs) { p.SessionsPerReplica = 0 },
		"zero utilisation":   func(p *PriceInputs) { p.UtilisationBP = 0 },
		"over utilisation":   func(p *PriceInputs) { p.UtilisationBP = 10001 },
		"absurd price": func(p *PriceInputs) {
			p.GPUHourlyCostMicros = 1_000_000_000
			p.GPUsPerReplica = 8
			p.SessionsPerReplica = 1
			p.UtilisationBP = 500
			p.MarginBP = 9500
		},
	}
	for name, mutate := range cases {
		in := base
		mutate(&in)
		if _, err := CostPlusPrice(in); !errors.Is(err, ErrPriceInputs) {
			t.Errorf("%s: err = %v, want ErrPriceInputs", name, err)
		}
	}
}

func TestPriceDefaults(t *testing.T) {
	if DefaultMarginBP(TierPreview) != 5000 || DefaultMarginBP(TierTuned) != 7000 {
		t.Fatal("margin targets: preview 50%, tuned 70%")
	}
	if DefaultUtilisationBP(false) != 5000 || DefaultUtilisationBP(true) != 4000 {
		t.Fatal("utilisation: 50% scale-to-zero, 40% warm pilot")
	}
}

func TestPerSecondCharge(t *testing.T) {
	if got := ChargeMicros(90, 20_000); got != 30_000 {
		t.Fatalf("90 s at 20000/min = %d", got)
	}
	if got := ChargeMicros(1, 59); got != 0 {
		t.Fatalf("floor: %d", got)
	}
}
