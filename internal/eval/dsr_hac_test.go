package eval

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func int128FromWhole(n int64) fixed.Int128 {
	v, err := fixed.Int128FromInt(n)
	if err != nil {
		panic(err)
	}
	return v
}

func TestFormatStatFloat(t *testing.T) {
	cases := []struct {
		in   float64
		want string
	}{
		{0.0, "0"},
		{math.Copysign(0.0, -1.0), "0"},
		{-1e-9, "0"},
		{1e-9, "0"},
		{1.5, "1.5"},
		{1.230000, "1.23"},
		{250.0, "250"},
		{365.0, "365"},
		{100.0, "100"},
		{0.95, "0.95"},
		{0.1234567, "0.123457"},
		{-12.3456789, "-12.345679"},
	}
	for _, tc := range cases {
		got, err := FormatStatFloat(tc.in)
		if err != nil {
			t.Fatalf("FormatStatFloat(%v) unexpected error: %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("FormatStatFloat(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
	for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		if _, err := FormatStatFloat(bad); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("FormatStatFloat(%v) error = %v, want ErrInvalidInput", bad, err)
		}
	}
}

func TestEmpiricalSRVariance(t *testing.T) {
	if v, n := EmpiricalSRVariance(nil); v != 0 || n != 0 {
		t.Fatalf("nil: got (%v, %d), want (0, 0)", v, n)
	}
	if v, n := EmpiricalSRVariance([]float64{1.1, 2.2, 3.3, 4.4}); v != 0 || n != 4 {
		t.Fatalf("len 4: got (%v, %d), want (0, 4)", v, n)
	}
	if v, n := EmpiricalSRVariance([]float64{1.5, 1.5, 1.5, 1.5, 1.5}); v != 0 || n != 5 {
		t.Fatalf("constant: got (%v, %d), want (0, 5)", v, n)
	}
	xs := []float64{1.0, 2.0, 3.0, 4.0, 5.0}
	v, n := EmpiricalSRVariance(xs)
	if n != 5 || math.Abs(v-2.5) > 1e-12 {
		t.Fatalf("linear: got (%v, %d), want (2.5, 5)", v, n)
	}
	ys := []float64{1.2, 0.8, 2.1, -0.4, 1.7, 0.9}
	mean := (1.2 + 0.8 + 2.1 - 0.4 + 1.7 + 0.9) / 6.0
	var ss float64
	for _, y := range ys {
		d := y - mean
		ss += d * d
	}
	want := ss / 5.0
	if got, gn := EmpiricalSRVariance(ys); gn != 6 || math.Abs(got-want) > 1e-12 {
		t.Fatalf("general: got (%v, %d), want (%v, 6)", got, gn, want)
	}
	if v, n := EmpiricalSRVariance([]float64{1, 2, math.NaN(), 3, 4}); v != 0 || n != 0 {
		t.Fatalf("nan: got (%v, %d), want (0, 0)", v, n)
	}
}

func TestReturnsFromCurveKRXAndNYSE(t *testing.T) {
	krx, err := spec.CalendarByName("KRX")
	if err != nil {
		t.Fatal(err)
	}
	nyse, err := spec.CalendarByName("NYSE")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReturnsFromCurve(nil, spec.ReturnInterval1H, krx); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected error for 1h on KRX, got %v", err)
	}
	if _, err := ReturnsFromCurve(nil, spec.ReturnInterval1H, nyse); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected error for 1h on NYSE, got %v", err)
	}

	d1 := timeline.MakeDate(2024, time.September, 13)
	d2 := timeline.MakeDate(2024, time.September, 19)
	d3 := timeline.MakeDate(2024, time.September, 20)
	curve := []timeline.EquityPoint{
		{AvailUs: int64(d2.KSTMarketCloseMicros()), Equity: int128FromWhole(110_000_000_000), RFBenchmark: int128FromWhole(101_000_000_000)},
		{AvailUs: int64(d1.KSTMarketOpenMicros()), Equity: int128FromWhole(99_000_000_000), RFBenchmark: int128FromWhole(100_000_000_000)},
		{AvailUs: int64(d1.KSTMarketCloseMicros()), Equity: int128FromWhole(100_000_000_000), RFBenchmark: int128FromWhole(100_000_000_000)},
		{AvailUs: int64(d3.KSTMarketCloseMicros()), Equity: int128FromWhole(121_000_000_000), RFBenchmark: int128FromWhole(102_010_000_000)},
	}
	got, err := ReturnsFromCurve(curve, spec.ReturnInterval1D, krx)
	if err != nil {
		t.Fatalf("ReturnsFromCurve KRX failed: %v", err)
	}
	if got.EffectivePeriods != 2 || len(got.RawValues) != 2 || len(got.ExcessValues) != 2 {
		t.Fatalf("unexpected lengths: %+v", got)
	}
	wantRaw0, wantRaw1 := 0.10, 0.10
	wantEx0, wantEx1 := 0.09, 0.09
	if math.Abs(got.RawValues[0]-wantRaw0) > 1e-12 || math.Abs(got.RawValues[1]-wantRaw1) > 1e-12 {
		t.Fatalf("RawValues = %v, want [0.10, 0.10]", got.RawValues)
	}
	if math.Abs(got.ExcessValues[0]-wantEx0) > 1e-12 || math.Abs(got.ExcessValues[1]-wantEx1) > 1e-12 {
		t.Fatalf("ExcessValues = %v, want [0.09, 0.09]", got.ExcessValues)
	}
	wantPPY := 365.25 * 2.0 / 7.0
	if math.Abs(got.PeriodsPerYear-wantPPY) > 1e-12 {
		t.Fatalf("PeriodsPerYear = %v, want %v", got.PeriodsPerYear, wantPPY)
	}

	noRF := []timeline.EquityPoint{
		{AvailUs: int64(d1.USMarketCloseMicros()), Equity: int128FromWhole(100), RFBenchmark: fixed.Int128{}},
		{AvailUs: int64(d2.USMarketCloseMicros()), Equity: int128FromWhole(105), RFBenchmark: fixed.Int128{}},
	}
	nyRes, err := ReturnsFromCurve(noRF, spec.ReturnInterval1D, nyse)
	if err != nil {
		t.Fatalf("NYSE noRF failed: %v", err)
	}
	if math.Abs(nyRes.ExcessValues[0]-0.05) > 1e-12 || math.Abs(nyRes.RawValues[0]-0.05) > 1e-12 {
		t.Fatalf("NYSE noRF = %+v", nyRes)
	}
}

func TestReturnsFromCurve24x7AndValidation(t *testing.T) {
	cal24, err := spec.CalendarByName("24x7")
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2025, time.January, 1, 0, 0, 0, 0, time.UTC).UnixMicro()
	hour := int64(3_600_000_000)

	daily := []timeline.EquityPoint{
		{AvailUs: t0 + 1*hour, Equity: int128FromWhole(100), RFBenchmark: int128FromWhole(100)},
		{AvailUs: t0 + 25*hour, Equity: int128FromWhole(110), RFBenchmark: int128FromWhole(101)},
		{AvailUs: t0 + 73*hour, Equity: int128FromWhole(121), RFBenchmark: int128FromWhole(103)},
	}
	resD, err := ReturnsFromCurve(daily, spec.ReturnInterval1D, cal24)
	if err != nil {
		t.Fatalf("24x7 1d failed: %v", err)
	}
	if resD.PeriodsPerYear != 365.0 || resD.EffectivePeriods != 2 {
		t.Fatalf("24x7 1d = %+v", resD)
	}

	hourly := []timeline.EquityPoint{
		{AvailUs: t0, Equity: int128FromWhole(99), RFBenchmark: int128FromWhole(100)},
		{AvailUs: t0 + 1_000_000, Equity: int128FromWhole(100), RFBenchmark: int128FromWhole(100)},
		{AvailUs: t0 + 3*hour, Equity: int128FromWhole(110), RFBenchmark: int128FromWhole(100)},
		{AvailUs: t0 + 4*hour, Equity: int128FromWhole(99), RFBenchmark: int128FromWhole(100)},
	}
	resH, err := ReturnsFromCurve(hourly, spec.ReturnInterval1H, cal24)
	if err != nil {
		t.Fatalf("24x7 1h failed: %v", err)
	}
	if resH.PeriodsPerYear != 8760.0 || resH.EffectivePeriods != 2 {
		t.Fatalf("24x7 1h = %+v", resH)
	}
	if math.Abs(resH.ExcessValues[0]-0.10) > 1e-12 || math.Abs(resH.ExcessValues[1]+0.10) > 1e-12 {
		t.Fatalf("24x7 1h gap returns = %v, want [0.10, -0.10]", resH.ExcessValues)
	}

	badCurves := [][]timeline.EquityPoint{
		{{AvailUs: t0, Equity: int128FromWhole(100)}},
		{{AvailUs: 0, Equity: int128FromWhole(100)}, {AvailUs: t0, Equity: int128FromWhole(110)}},
		{{AvailUs: t0, Equity: int128FromWhole(100)}, {AvailUs: t0 + hour, Equity: fixed.Int128{}}},
		{{AvailUs: t0, Equity: int128FromWhole(100)}, {AvailUs: t0 + hour, Equity: int128FromWhole(-10)}},
		{{AvailUs: t0, Equity: int128FromWhole(100), RFBenchmark: fixed.Int128{}}, {AvailUs: t0 + hour, Equity: int128FromWhole(110), RFBenchmark: int128FromWhole(100)}},
	}
	for i, c := range badCurves {
		if _, err := ReturnsFromCurve(c, spec.ReturnInterval1H, cal24); err == nil {
			t.Fatalf("case %d: expected error, got nil", i)
		}
	}
	if _, err := ReturnsFromCurve(daily, spec.ReturnInterval1D, nil); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("nil cal error = %v", err)
	}
	if _, err := ReturnsFromCurve(daily, spec.ReturnInterval("15m"), cal24); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("bad interval error = %v", err)
	}
	sameBucket := []timeline.EquityPoint{
		{AvailUs: t0, Equity: int128FromWhole(100)},
		{AvailUs: t0 + 1000, Equity: int128FromWhole(105)},
	}
	if _, err := ReturnsFromCurve(sameBucket, spec.ReturnInterval1H, cal24); !errors.Is(err, ErrInsufficientData) {
		t.Fatalf("same bucket error = %v, want ErrInsufficientData", err)
	}
}

func oracleHACDSR(r []float64, ppy float64, trialsM int, annualSRVar float64, sampleN int) DSRResult {
	t := len(r)
	sum := 0.0
	for _, v := range r {
		sum += v
	}
	mean := sum / float64(t)
	ss := 0.0
	m3 := 0.0
	m4 := 0.0
	for _, v := range r {
		d := v - mean
		d2 := d * d
		ss += d2
		m3 += d2 * d
		m4 += d2 * d2
	}
	sd := math.Sqrt(ss / float64(t-1))
	sr := mean / sd
	annSR := sr * math.Sqrt(ppy)
	m2 := ss / float64(t)
	skew := (m3 / float64(t)) / math.Pow(m2, 1.5)
	kurt := (m4 / float64(t)) / (m2 * m2)
	if t < 4 {
		skew, kurt = 0, 3
	}
	hac := 1.0
	q := int(math.Floor(4.0 * math.Pow(float64(t)/100.0, 2.0/9.0)))
	if t >= 4 && q > 0 {
		acc := 0.0
		for k := 1; k <= q; k++ {
			num := 0.0
			for i := k; i < t; i++ {
				num += (r[i] - mean) * (r[i-k] - mean)
			}
			rho := num / ss
			acc += (1.0 - float64(k)/float64(q+1)) * rho
		}
		if 1.0+2.0*acc > 1.0 {
			hac = 1.0 + 2.0*acc
		}
	}
	srVarEval := hac / float64(t)
	if sampleN >= 5 && annualSRVar > 0 && annualSRVar/ppy > srVarEval {
		srVarEval = annualSRVar / ppy
	}
	sr0 := 0.0
	if trialsM > 1 {
		fm := float64(trialsM)
		sr0 = math.Sqrt(srVarEval) * ((1.0-eulerGamma)*NormInvCDF(1.0-1.0/fm) + eulerGamma*NormInvCDF(1.0-1.0/(fm*math.E)))
	}
	vt := 1.0 - skew*sr + ((kurt-1.0)/4.0)*sr*sr
	if vt < 1e-12 {
		vt = 1e-12
	}
	z := (sr - sr0) * math.Sqrt(float64(t-1)) / math.Sqrt(hac*vt)
	return DSRResult{Sharpe: sr, AnnualSharpe: annSR, HACFactor: hac, DSR: NormCDF(z)}
}

func TestComputeHACDSROracleAndPenalty(t *testing.T) {
	posAC := make([]float64, 120)
	for i := range posAC {
		posAC[i] = 0.002 + 0.003*math.Sin(float64(i)*0.25)
	}
	ret := ReturnsSeries{
		RawValues:        posAC,
		ExcessValues:     posAC,
		PeriodsPerYear:   252.0,
		EffectivePeriods: len(posAC),
	}
	got, err := ComputeHACDSR(ret, 25, 0.8, 10)
	if err != nil {
		t.Fatalf("ComputeHACDSR failed: %v", err)
	}
	want := oracleHACDSR(posAC, 252.0, 25, 0.8, 10)
	if math.Abs(got.Sharpe-want.Sharpe) > 1e-12 ||
		math.Abs(got.AnnualSharpe-want.AnnualSharpe) > 1e-12 ||
		math.Abs(got.HACFactor-want.HACFactor) > 1e-12 ||
		math.Abs(got.DSR-want.DSR) > 1e-12 {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if got.HACFactor <= 1.2 {
		t.Fatalf("expected strong positive HACFactor > 1.2, got %v", got.HACFactor)
	}

	negAC := make([]float64, 120)
	for i := range negAC {
		if i%2 == 0 {
			negAC[i] = 0.012
		} else {
			negAC[i] = -0.006
		}
	}
	resNeg, err := ComputeHACDSR(ReturnsSeries{ExcessValues: negAC, PeriodsPerYear: 252}, 10, 0, 0)
	if err != nil {
		t.Fatalf("negAC ComputeHACDSR failed: %v", err)
	}
	if resNeg.HACFactor != 1.0 {
		t.Fatalf("expected negative autocorr clamped to HACFactor=1.0, got %v", resNeg.HACFactor)
	}

	resTinyVar, err := ComputeHACDSR(ret, 50, 1e-6, 10)
	if err != nil {
		t.Fatalf("tinyVar failed: %v", err)
	}
	resFallback, err := ComputeHACDSR(ret, 50, 0, 3)
	if err != nil {
		t.Fatalf("fallback failed: %v", err)
	}
	if math.Abs(resTinyVar.DSR-resFallback.DSR) > 1e-12 {
		t.Fatalf("low empirical variance should floor at c_HAC/T: tiny=%v fallback=%v", resTinyVar.DSR, resFallback.DSR)
	}

	resHighVar, err := ComputeHACDSR(ret, 50, 25.0, 10)
	if err != nil {
		t.Fatalf("highVar failed: %v", err)
	}
	if resHighVar.DSR >= resFallback.DSR {
		t.Fatalf("higher empirical SR var should penalize DSR: high=%v fallback=%v", resHighVar.DSR, resFallback.DSR)
	}
}

func TestComputeHACDSREdgeCases(t *testing.T) {
	short2 := ReturnsSeries{ExcessValues: []float64{0.01, 0.03}, PeriodsPerYear: 365}
	res2, err := ComputeHACDSR(short2, 1, 0, 0)
	if err != nil {
		t.Fatalf("T=2 unexpected error: %v", err)
	}
	if res2.HACFactor != 1.0 || math.IsNaN(res2.DSR) || res2.DSR <= 0.5 {
		t.Fatalf("T=2 result = %+v", res2)
	}

	short3 := ReturnsSeries{ExcessValues: []float64{0.01, 0.02, 0.03}, PeriodsPerYear: 365}
	res3, err := ComputeHACDSR(short3, 2, 0, 0)
	if err != nil {
		t.Fatalf("T=3 unexpected error: %v", err)
	}
	if res3.HACFactor != 1.0 || math.IsNaN(res3.DSR) {
		t.Fatalf("T=3 result = %+v", res3)
	}

	flat := ReturnsSeries{ExcessValues: []float64{0, 0, 0, 0, 0}, PeriodsPerYear: 252}
	resFlat, err := ComputeHACDSR(flat, 10, 0.5, 5)
	if err != nil {
		t.Fatalf("flat unexpected error: %v", err)
	}
	if resFlat != (DSRResult{HACFactor: 1.0}) {
		t.Fatalf("flat result = %+v, want {HACFactor:1}", resFlat)
	}

	bad := []struct {
		ret  ReturnsSeries
		m    int
		srV  float64
		n    int
		want error
	}{
		{ReturnsSeries{ExcessValues: []float64{0.01}, PeriodsPerYear: 252}, 1, 0, 0, ErrInsufficientData},
		{ReturnsSeries{ExcessValues: []float64{0.01, math.NaN()}, PeriodsPerYear: 252}, 1, 0, 0, ErrInvalidInput},
		{ReturnsSeries{ExcessValues: []float64{0.01, 0.02}, PeriodsPerYear: 0}, 1, 0, 0, ErrInvalidInput},
		{ReturnsSeries{ExcessValues: []float64{0.01, 0.02}, PeriodsPerYear: 252, EffectivePeriods: 5}, 1, 0, 0, ErrLengthMismatch},
		{ReturnsSeries{ExcessValues: []float64{0.01, 0.02}, PeriodsPerYear: 252}, 0, 0, 0, ErrInvalidInput},
		{ReturnsSeries{ExcessValues: []float64{0.01, 0.02}, PeriodsPerYear: 252}, 1, -0.1, 0, ErrInvalidInput},
		{ReturnsSeries{ExcessValues: []float64{0.01, 0.02}, PeriodsPerYear: 252}, 1, 0, -1, ErrInvalidInput},
	}
	for i, tc := range bad {
		if _, err := ComputeHACDSR(tc.ret, tc.m, tc.srV, tc.n); !errors.Is(err, tc.want) {
			t.Fatalf("bad case %d: err = %v, want %v", i, err, tc.want)
		}
	}
}
