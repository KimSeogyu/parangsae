package eval

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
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
	q, err := BHFDR([]float64{0.01, 0.04, 0.20})
	if err != nil {
		t.Fatalf("unexpected BHFDR error: %v", err)
	}
	if math.Abs(q[0]-0.03) > 1e-12 || math.Abs(q[1]-0.06) > 1e-12 {
		t.Fatalf("unexpected BH-FDR q-values: %+v", q)
	}
}

func TestCompensatedMeanAndScaleRelativeDispersionGuard(t *testing.T) {
	c3 := []float64{0.1, 0.1, 0.1}
	if Mean(c3) != 0.1 {
		t.Fatalf("Mean([0.1,0.1,0.1]) = %.17g, want exact 0.1", Mean(c3))
	}
	c6 := []float64{0.1, 0.1, 0.1, 0.1, 0.1, 0.1}
	cLarge := make([]float64, 100_000)
	for i := range cLarge {
		cLarge[i] = 0.1
	}
	scaledNoise := []float64{1e9, 1e9 + 1e-7, 1e9 - 1e-7, 1e9}

	for idx, xs := range [][]float64{c3, c6, cLarge, scaledNoise} {
		if sd := SampleStd(xs); sd != 0 {
			t.Fatalf("case %d: SampleStd = %g, want 0", idx, sd)
		}
		sk, ku := SkewKurt(xs)
		if sk != 0 || ku != 3.0 {
			t.Fatalf("case %d: SkewKurt = (%g, %g), want (0, 3)", idx, sk, ku)
		}
		if sr := AnnualizedSharpe(xs, 252); sr != 0 {
			t.Fatalf("case %d: AnnualizedSharpe = %g, want 0", idx, sr)
		}
		if dsr := DSR(xs, 10, 0); dsr != 0 {
			t.Fatalf("case %d: DSR = %g, want 0", idx, dsr)
		}
	}
}

func TestIdleCashZeroTradeYieldsZeroExcessSharpeAndDSR(t *testing.T) {
	rate := fixed.MustBps(350)
	sessionDates := []timeline.Date{
		timeline.MakeDate(2024, time.September, 9),
		timeline.MakeDate(2024, time.September, 10),
		timeline.MakeDate(2024, time.September, 11),
		timeline.MakeDate(2024, time.September, 12),
		timeline.MakeDate(2024, time.September, 13),
		timeline.MakeDate(2024, time.September, 19),
		timeline.MakeDate(2024, time.September, 20),
		timeline.MakeDate(2024, time.September, 23),
		timeline.MakeDate(2024, time.September, 24),
		timeline.MakeDate(2024, time.September, 25),
		timeline.MakeDate(2024, time.September, 26),
		timeline.MakeDate(2024, time.September, 27),
		timeline.MakeDate(2024, time.September, 30),
		timeline.MakeDate(2024, time.October, 2),
		timeline.MakeDate(2024, time.October, 4),
	}

	cashTicks := int64(100_000) * fixed.Scale
	var dates []timeline.Date
	var eqTicks []int64
	for i, d := range sessionDates {
		if i > 0 {
			days := d.DaysSince(sessionDates[i-1])
			inc128, err := fixed.Int128FromRaw(cashTicks).MulDivFloor(
				fixed.Int128FromRaw(rate.Int64()*days),
				fixed.Int128FromRaw(fixed.BpsDenom*365),
			)
			if err != nil {
				t.Fatal(err)
			}
			inc, err := inc128.RawToInt64()
			if err != nil {
				t.Fatal(err)
			}
			dates = append(dates, d)
			eqTicks = append(eqTicks, cashTicks)
			cashTicks += inc
		}
		dates = append(dates, d)
		eqTicks = append(eqTicks, cashTicks)
	}

	excess, ppy := DailyExcessReturns(dates, eqTicks, rate)
	if len(excess) != len(sessionDates)-1 {
		t.Fatalf("expected %d collapsed EOD excess intervals, got %d", len(sessionDates)-1, len(excess))
	}
	if ppy <= 150 || ppy >= 300 {
		t.Fatalf("unexpected periodsPerYear=%v", ppy)
	}
	if sr := AnnualizedSharpe(excess, ppy); sr != 0 {
		t.Fatalf("0-trade idle cash AnnualizedSharpe = %v, want 0", sr)
	}
	if dsr := DSR(excess, 1, 0); dsr != 0 {
		t.Fatalf("0-trade idle cash DSR(M=1) = %v, want 0", dsr)
	}
	if dsr := DSR(excess, 100, 0); dsr != 0 {
		t.Fatalf("0-trade idle cash DSR(M=100) = %v, want 0", dsr)
	}

	var weeklyDates []timeline.Date
	var weeklyEq []int64
	base := timeline.MakeDate(2024, time.January, 5)
	for k := 0; k <= 10; k++ {
		weeklyDates = append(weeklyDates, base.AddDays(7*k))
		weeklyEq = append(weeklyEq, int64(100_000+k*1_000)*fixed.Scale)
	}
	_, weeklyPPY := DailyExcessReturns(weeklyDates, weeklyEq, fixed.MustBps(0))
	if math.Abs(weeklyPPY-(365.25/7.0)) > 1e-9 {
		t.Fatalf("weekly periodsPerYear = %v, want %v", weeklyPPY, 365.25/7.0)
	}

	var monthlyDates []timeline.Date
	var monthlyEq []int64
	mStart := timeline.MakeDate(2023, time.January, 1)
	for k := 0; k <= 12; k++ {
		d := timeline.MakeDate(2023+(k/12), time.Month((k%12)+1), 1)
		_ = mStart
		monthlyDates = append(monthlyDates, d)
		monthlyEq = append(monthlyEq, int64(100_000+k*2_000)*fixed.Scale)
	}
	_, monthlyPPY := DailyExcessReturns(monthlyDates, monthlyEq, fixed.MustBps(0))
	if math.Abs(monthlyPPY-(365.25*12.0/365.0)) > 1e-9 {
		t.Fatalf("monthly periodsPerYear = %v, want %v", monthlyPPY, 365.25*12.0/365.0)
	}
}

func TestExcessReturnsValidation(t *testing.T) {
	ex, err := ExcessReturns([]float64{0.05, -0.01}, []float64{0.01, 0.005})
	if err != nil {
		t.Fatalf("ExcessReturns error: %v", err)
	}
	if len(ex) != 2 || math.Abs(ex[0]-0.04) > 1e-12 || math.Abs(ex[1]+0.015) > 1e-12 {
		t.Fatalf("unexpected excess returns: %+v", ex)
	}
	if _, err := ExcessReturns([]float64{0.01}, []float64{0.01, 0.02}); !errors.Is(err, ErrLengthMismatch) {
		t.Fatalf("expected ErrLengthMismatch, got %v", err)
	}
	if _, err := ExcessReturns([]float64{math.NaN()}, []float64{0.01}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for NaN, got %v", err)
	}
	if _, err := ExcessReturns([]float64{1e308}, []float64{-1e308}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput on overflow, got %v", err)
	}
}

func TestMaxDrawdownAndBHFDRRejectNonFiniteAndTieBreak(t *testing.T) {
	if dd, err := MaxDrawdown(nil); err != nil || dd != 0 {
		t.Fatalf("empty MaxDrawdown = (%v, %v), want (0, nil)", dd, err)
	}
	if dd, err := MaxDrawdown([]float64{100, 120, 90, 110}); err != nil || math.Abs(dd-0.25) > 1e-12 {
		t.Fatalf("MaxDrawdown = (%v, %v), want (0.25, nil)", dd, err)
	}
	for _, badEq := range [][]float64{
		{math.NaN(), 100, 90},
		{100, math.NaN(), 90},
		{100, math.Inf(1), 90},
		{100, math.Inf(-1), 90},
	} {
		if _, err := MaxDrawdown(badEq); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("expected ErrInvalidInput for MaxDrawdown(%v), got %v", badEq, err)
		}
	}

	if q, err := BHFDR(nil); err != nil || q != nil {
		t.Fatalf("empty BHFDR = (%v, %v), want (nil, nil)", q, err)
	}
	for _, badP := range [][]float64{
		{math.NaN(), 0.05},
		{-0.01, 0.05},
		{0.05, 1.01},
		{0.05, math.Inf(1)},
		{math.Inf(-1), 0.05},
	} {
		if _, err := BHFDR(badP); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("expected ErrInvalidInput for BHFDR(%v), got %v", badP, err)
		}
	}

	in := []float64{0.02, 0.02, 0.02, 0.50}
	q, err := BHFDR(in)
	if err != nil {
		t.Fatalf("unexpected BHFDR tie error: %v", err)
	}
	want0 := 0.02 * 4.0 / 3.0
	for i := 0; i < 3; i++ {
		if math.Abs(q[i]-want0) > 1e-12 {
			t.Fatalf("q[%d] = %v, want %v", i, q[i], want0)
		}
	}
	if math.Abs(q[3]-0.50) > 1e-12 {
		t.Fatalf("q[3] = %v, want 0.50", q[3])
	}
}

func TestNoFunctionEverReturnsNaNOrInf(t *testing.T) {
	checkFinite := func(name string, v float64) {
		t.Helper()
		if math.IsNaN(v) || math.IsInf(v, 0) {
			t.Fatalf("%s returned non-finite %v", name, v)
		}
	}
	badSlices := [][]float64{
		{math.NaN(), 0.01, 0.02, 0.03},
		{math.Inf(1), 0.01, 0.02, 0.03},
		{math.Inf(-1), 0.01, 0.02, 0.03},
		{1e308, -1e308, 1e308, -1e308},
	}
	for _, xs := range badSlices {
		checkFinite("Mean", Mean(xs))
		checkFinite("SampleStd", SampleStd(xs))
		sk, ku := SkewKurt(xs)
		checkFinite("Skew", sk)
		checkFinite("Kurt", ku)
		checkFinite("AnnualizedSharpe", AnnualizedSharpe(xs, 252))
		checkFinite("AnnualizedSharpe(NaN ppy)", AnnualizedSharpe([]float64{0.01, 0.02}, math.NaN()))
		checkFinite("HHI", HHI(xs))
		checkFinite("DSR", DSR(xs, 10, 0.05))
		checkFinite("DSR(NaN srVar)", DSR([]float64{0.01, -0.02, 0.03, 0.01}, 10, math.NaN()))
	}
	for _, z := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), 1e308, -1e308} {
		checkFinite("NormCDF", NormCDF(z))
		checkFinite("NormInvCDF", NormInvCDF(z))
		checkFinite("PSR", PSR(PSRInput{SRBar: z, Kurt: 3.0, N: 100}))
	}
}

func TestWipeoutDailyExcessReturnsPSRCliffScaleInvarianceAndNegativeMaxDD(t *testing.T) {
	baseDate := timeline.MakeDate(2024, time.January, 2)
	dates := make([]timeline.Date, 252)
	eqTicks := make([]int64, 252)
	dates[0] = baseDate
	eqTicks[0] = 100_000 * fixed.Scale
	for i := 1; i < 252; i++ {
		dates[i] = baseDate.AddDays(i)
		eqTicks[i] = 0
	}
	ex, ppy := DailyExcessReturns(dates, eqTicks, fixed.MustBps(350))
	if len(ex) != 251 {
		t.Fatalf("post-wipeout DailyExcessReturns len = %d, want 251", len(ex))
	}
	if sr := AnnualizedSharpe(ex, ppy); sr >= -0.5 {
		t.Fatalf("post-wipeout AnnualizedSharpe = %v, want strongly negative (< -0.5)", sr)
	}

	leadDates := []timeline.Date{
		baseDate,
		baseDate.AddDays(1),
		baseDate.AddDays(2),
		baseDate.AddDays(3),
		baseDate.AddDays(4),
	}
	leadEq := []int64{0, 0, 100 * fixed.Scale, 110 * fixed.Scale, 121 * fixed.Scale}
	leadEx, _ := DailyExcessReturns(leadDates, leadEq, fixed.MustBps(0))
	if len(leadEx) != 2 || math.Abs(leadEx[0]-0.10) > 1e-12 || math.Abs(leadEx[1]-0.10) > 1e-12 {
		t.Fatalf("leading-zero DailyExcessReturns = %v, want [0.10, 0.10]", leadEx)
	}

	rBase := []float64{0.01, -0.02, 0.04, -0.01, 0.05, 0.02, -0.03, 0.06}
	for _, factor := range []float64{1e80, 1e200} {
		rScaled := make([]float64, len(rBase))
		for i, v := range rBase {
			rScaled[i] = v * factor
		}
		sk0, ku0 := SkewKurt(rBase)
		skS, kuS := SkewKurt(rScaled)
		if math.Abs(sk0-skS) > 1e-11 || math.Abs(ku0-kuS) > 1e-11 {
			t.Fatalf("SkewKurt scale invariance violated at %g: (%v, %v) vs (%v, %v)", factor, sk0, ku0, skS, kuS)
		}
		sd0 := SampleStd(rBase)
		sdS := SampleStd(rScaled)
		if math.Abs(sdS/factor-sd0) > 1e-11*sd0 {
			t.Fatalf("SampleStd scale invariance violated at %g: %v vs %v", factor, sdS/factor, sd0)
		}
		if math.Abs(AnnualizedSharpe(rScaled, 252)-AnnualizedSharpe(rBase, 252)) > 1e-11 {
			t.Fatalf("AnnualizedSharpe scale invariance violated at %g", factor)
		}
	}

	if got := PSR(PSRInput{SRBar: 2.0, SRBenchmark: 0.0, Skew: 1.0, Kurt: 2.0, N: 100}); got != 1.0 {
		t.Fatalf("PSR zero-variance stationary point (srBar > bench) = %v, want 1.0", got)
	}
	if got := PSR(PSRInput{SRBar: 2.0, SRBenchmark: 2.0, Skew: 1.0, Kurt: 2.0, N: 100}); got != 0.5 {
		t.Fatalf("PSR zero-variance stationary point (srBar == bench) = %v, want 0.5", got)
	}
	if got := PSR(PSRInput{SRBar: 2.0, SRBenchmark: 2.5, Skew: 1.0, Kurt: 2.0, N: 100}); got != 0.0 {
		t.Fatalf("PSR zero-variance stationary point (srBar < bench) = %v, want 0.0", got)
	}
	if got := PSR(PSRInput{SRBar: 1.0, SRBenchmark: 0.0, Skew: 0.0, Kurt: 0.5, N: 100}); got != 0.0 {
		t.Fatalf("PSR impossible Pearson moments (kurt < skew^2 + 1) = %v, want 0.0", got)
	}

	twoPtDelta := 4.0 / (2.0*math.Sqrt(3.0) - 1.0)
	twoPt := []float64{1.0 + twoPtDelta, 1.0, 1.0, 1.0}
	if dsr := DSR(twoPt, 1, 0); dsr != 1.0 {
		t.Fatalf("DSR on valid two-point zero-variance stationary sample = %v, want 1.0", dsr)
	}

	for _, negCurve := range [][]float64{
		{-10, -50, -100},
		{0, -10},
		{-5, 100, 90},
	} {
		if _, err := MaxDrawdown(negCurve); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("expected ErrInvalidInput for MaxDrawdown(%v), got %v", negCurve, err)
		}
	}
	if dd, err := MaxDrawdown([]float64{0, 0, 0}); err != nil || dd != 0 {
		t.Fatalf("MaxDrawdown([0,0,0]) = (%v, %v), want (0, nil)", dd, err)
	}
	if dd, err := MaxDrawdown([]float64{100, -25}); err != nil || dd != 1.0 {
		t.Fatalf("MaxDrawdown([100, -25]) = (%v, %v), want (1.0, nil)", dd, err)
	}
	if dd, err := MaxDrawdown([]float64{1e308, -1e308}); err != nil || dd != 1.0 {
		t.Fatalf("MaxDrawdown([1e308, -1e308]) = (%v, %v), want (1.0, nil)", dd, err)
	}
}

func TestPSROverflowScalingAndHHIOverflow(t *testing.T) {
	p1 := PSR(PSRInput{SRBar: 1e200, SRBenchmark: 0.999999e200, Skew: 0, Kurt: 5, N: 10})
	if math.Abs(p1-0.5000011968) > 1e-6 {
		t.Fatalf("PSR(1e200, 0.999999e200, 0, 5, 10) = %.10f, want ~0.500001", p1)
	}
	p2 := PSR(PSRInput{SRBar: 1e160, SRBenchmark: 0, Skew: 0, Kurt: 1000001, N: 2})
	if math.Abs(p2-0.50079788) > 1e-6 {
		t.Fatalf("PSR(1e160, 0, 0, 1000001, 2) = %.10f, want ~0.500798", p2)
	}
	pNeg := PSR(PSRInput{SRBar: -1e200, SRBenchmark: -0.999999e200, Skew: 0, Kurt: 5, N: 10})
	if math.Abs(pNeg-0.4999988032) > 1e-6 {
		t.Fatalf("PSR(-1e200, -0.999999e200, 0, 5, 10) = %.10f, want ~0.499999", pNeg)
	}
	if got := PSR(PSRInput{SRBar: 1e200, SRBenchmark: 1e200, Skew: 0, Kurt: 1, N: 10}); got != 0.5 {
		t.Fatalf("PSR(1e200, 1e200, 0, 1, 10) = %v, want 0.5", got)
	}
	pTinyKurt := PSR(PSRInput{SRBar: 1e200, SRBenchmark: 0.999999999999e200, Skew: 0, Kurt: math.Nextafter(1.0, 2.0), N: 2})
	wantTinyKurt := NormCDF(1e-12 / math.Sqrt((math.Nextafter(1.0, 2.0)-1.0)/4.0))
	if math.Abs(pTinyKurt-wantTinyKurt) > 1e-6 {
		t.Fatalf("PSR(1e200, 0.999999999999e200, 0, nextafter(1,2), 2) = %.10f, want %.10f", pTinyKurt, wantTinyKurt)
	}
	if got := PSR(PSRInput{SRBar: 1e200, SRBenchmark: 0.999999999999e200, Skew: 0, Kurt: 1.0 + 1e-20, N: 2}); got != 1.0 {
		t.Fatalf("PSR with float64-rounded kurt=1+1e-20==1.0 got %v, want 1.0", got)
	}
	if got := HHI([]float64{1e308, 1e308}); math.Abs(got-0.5) > 1e-12 {
		t.Fatalf("HHI([1e308, 1e308]) = %.12f, want 0.5", got)
	}
	if got := HHI([]float64{0, -1e308}); got != 0 {
		t.Fatalf("HHI([0, -1e308]) = %v, want 0", got)
	}
}
