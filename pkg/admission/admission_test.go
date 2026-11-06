package admission

import (
	"math"
	"math/big"
	"testing"
	"testing/quick"
)

func TestFitsAgainstExactIntegerReference(t *testing.T) {
	property := func(gpu, reserved, additional uint64) bool {
		limit := new(big.Int).SetUint64(gpu)
		limit.Mul(limit, big.NewInt(4))
		limit.Div(limit, big.NewInt(5))
		sum := new(big.Int).SetUint64(reserved)
		sum.Add(sum, new(big.Int).SetUint64(additional))
		return Limit(gpu) == limit.Uint64() && Fits(gpu, reserved, additional) == (additional > 0 && sum.Cmp(limit) < 0)
	}
	if err := quick.Check(property, &quick.Config{MaxCount: 10000}); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		gpu, reserved, additional uint64
		want                      bool
	}{
		{100, 0, 79, true},
		{100, 0, 80, false},
		{100, 70, 10, false},
		{100, 70, 9, true},
		{0, 0, 1, false},
		{100, 0, 0, false},
		{math.MaxUint64, math.MaxUint64, 2, false},
	} {
		if Fits(row.gpu, row.reserved, row.additional) != row.want {
			t.Fatalf("wrong capacity: %+v", row)
		}
	}
}

func TestProfileValidation(t *testing.T) {
	valid := Profile{Key: "revision", GPUClass: "gpu", Transport: "ws", Measured: true, FixedBytes: 10, SessionP95Bytes: 5}
	tests := []struct {
		name   string
		change func(*Profile)
		want   Reason
	}{
		{"valid", func(*Profile) {}, Allowed},
		{"missing key", func(p *Profile) { p.Key = "" }, InvalidProfile},
		{"missing gpu", func(p *Profile) { p.GPUClass = "" }, InvalidProfile},
		{"missing transport", func(p *Profile) { p.Transport = "" }, InvalidProfile},
		{"unmeasured", func(p *Profile) { p.Measured = false }, Unmeasured},
		{"zero p95", func(p *Profile) { p.SessionP95Bytes = 0 }, InvalidProfile},
		{"overflow", func(p *Profile) { p.FixedBytes = math.MaxUint64 }, InvalidProfile},
		{"no container", func(p *Profile) { p.MultiSession = true; p.PauseCapable = true }, InvalidProfile},
		{"undersized container", func(p *Profile) {
			p.MultiSession = true
			p.PauseCapable = true
			p.NativeSessionCap = 2
			p.NativeBudgetBytes = 14
		}, InvalidProfile},
		{"native measured", func(p *Profile) {
			p.MultiSession = true
			p.PauseCapable = true
			p.NativeSessionCap = 2
			p.NativeBudgetBytes = 20
		}, Allowed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := valid
			tt.change(&p)
			if got := p.Validate(); got != tt.want {
				t.Fatalf("%s != %s", got, tt.want)
			}
		})
	}
}
