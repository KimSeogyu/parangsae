package eval

import (
	"math"
	"testing"
)

func TestEvalCoreStatisticsParity(t *testing.T) {
	if math.Abs(NormCDF(0)-0.5) > 1e-12 {
		t.Fatalf("NormCDF(0)=%v", NormCDF(0))
	}
	if math.Abs(NormInvCDF(0.975)-1.959963984540054) > 1e-6 {
		t.Fatalf("NormInvCDF(0.975)=%v", NormInvCDF(0.975))
	}
	rets := make([]float64, 252)
	for i := range rets {
		if i%3 == 0 {
			rets[i] = -0.002
		} else {
			rets[i] = 0.004
		}
	}
	sr := AnnualizedSharpe(rets, 252)
	if sr <= 5.0 {
		t.Fatalf("expected strong positive sharpe, got %v", sr)
	}
	dsr1 := DSR(rets, 1, 0)
	dsr200 := DSR(rets, 200, 0.05)
	if dsr1 < 0.99 {
		t.Fatalf("expected dsr(M=1) >= 0.99, got %v", dsr1)
	}
	if dsr200 >= dsr1 {
		t.Fatalf("expected higher M penalty: dsr200=%v dsr1=%v", dsr200, dsr1)
	}
	q := BHFDR([]float64{0.01, 0.04, 0.20})
	if math.Abs(q[0]-0.03) > 1e-12 || math.Abs(q[1]-0.06) > 1e-12 {
		t.Fatalf("unexpected BH-FDR q-values: %+v", q)
	}
}
