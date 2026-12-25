package signal

import (
	"encoding/json"
	"math"
	"slices"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func marshalCanonicalMap(m map[string]any) string {
	b, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func nestedCanonicalSpec(op CausalOperator) any {
	if op == nil {
		return nil
	}
	raw := op.CanonicalSpec()
	if json.Valid([]byte(raw)) {
		return json.RawMessage(raw)
	}
	return raw
}

func canonSpec(op string, params map[string]any) string {
	return marshalCanonicalMap(map[string]any{"op": op, "params": params})
}

func volTargetCanonicalSpec(src, volOp CausalOperator, cfg VolTargetConfig) string {
	return marshalCanonicalMap(map[string]any{
		"op": "vol_target_weights",
		"params": map[string]any{
			"max_age_ns": cfg.MaxAge.Nanoseconds(), "max_gross_bps": cfg.MaxGrossBps.Int64(),
			"max_weight_bps": cfg.MaxWeightBps.Int64(), "target_vol_bps": cfg.TargetVolBps.Int64(),
		},
		"src": nestedCanonicalSpec(src), "vol_op": nestedCanonicalSpec(volOp),
	})
}

func regime4AxisCanonicalSpec(cfg Regime4AxisConfig, minDwell int) string {
	fIDs := make([]string, len(cfg.FundingIDs))
	for i, id := range cfg.FundingIDs {
		fIDs[i] = id.String()
	}
	return canonSpec("regime_4axis", map[string]any{
		"bond_id": cfg.BondID.String(), "btc_id": cfg.BTCID.String(),
		"carry_neutral_floor_apr_bps": cfg.CarryNeutralFloorAPRBps.Int64(), "carry_rich_apr_bps": cfg.CarryRichAPRBps.Int64(),
		"corr_window": cfg.CorrWindow, "drawdown_window": cfg.DrawdownWindow, "equity_id": cfg.EquityID.String(),
		"er_long_window": cfg.ERLongWindow, "er_short_window": cfg.ERShortWindow,
		"funding_ids": fIDs, "funding_periods_per_year": cfg.FundingPeriodsPerYear,
		"hamilton_baseline_window": cfg.HamiltonBaselineWindow, "hamilton_high_sigma_mult": cfg.HamiltonHighSigmaMultBps.Int64(),
		"hamilton_initial_sigma_bps": cfg.HamiltonInitialSigmaBps.Int64(), "hamilton_low_sigma_mult": cfg.HamiltonLowSigmaMultBps.Int64(),
		"hamilton_p00_bps": cfg.HamiltonP00Bps.Int64(), "hamilton_p11_bps": cfg.HamiltonP11Bps.Int64(),
		"hamilton_sigma_ceiling_bps": cfg.HamiltonSigmaCeilingBps.Int64(), "hamilton_sigma_floor_bps": cfg.HamiltonSigmaFloorBps.Int64(),
		"inflation_corr_bps": cfg.InflationCorrBps.Int64(), "min_dwell_days": minDwell,
		"risk_off_btc_stock_bps": cfg.RiskOffBTCStockBps.Int64(), "rv_long_window": cfg.RVLongWindow,
		"rv_short_window": cfg.RVShortWindow, "vix3m_series": cfg.VIX3MSeries, "vix_series": cfg.VIXSeries,
	})
}

func durationParams(maxAge time.Duration) map[string]any {
	return map[string]any{"max_age_ns": maxAge.Nanoseconds()}
}

type fundingSnap struct {
	AvailUs int64  `json:"a"`
	Rate    uint64 `json:"r"`
}

type regimeSnap struct {
	Spec     string                              `json:"sp"`
	Dedup    stepDeduper                         `json:"dd"`
	Hyst     [4]hysteresisState                  `json:"hy"`
	Slices   [5][]uint64                         `json:"sl"`
	Scalars  [8]uint64                           `json:"sc"`
	Flags    [4]bool                             `json:"fl"`
	Funding  map[spec.InstrumentID][]fundingSnap `json:"fn,omitempty"`
	SynthKey map[string]uint32                   `json:"sk,omitempty"`
}

type hamiltonFilter struct {
	p00, p11, lowMult, highMult, initSig, floorSig, ceilSig, alphaHigh float64
	baseWin                                                            int
	pastRets                                                           []float64
}

func newHamiltonFilter(cfg Regime4AxisConfig) *hamiltonFilter {
	p00, p11 := float64(cfg.HamiltonP00Bps.Int64())/float64(fixed.BpsDenom), float64(cfg.HamiltonP11Bps.Int64())/float64(fixed.BpsDenom)
	return &hamiltonFilter{
		p00: p00, p11: p11,
		lowMult: float64(cfg.HamiltonLowSigmaMultBps.Int64()) / float64(fixed.BpsDenom), highMult: float64(cfg.HamiltonHighSigmaMultBps.Int64()) / float64(fixed.BpsDenom),
		initSig: float64(cfg.HamiltonInitialSigmaBps.Int64()) / float64(fixed.BpsDenom), floorSig: float64(cfg.HamiltonSigmaFloorBps.Int64()) / float64(fixed.BpsDenom),
		ceilSig: float64(cfg.HamiltonSigmaCeilingBps.Int64()) / float64(fixed.BpsDenom), baseWin: cfg.HamiltonBaselineWindow, alphaHigh: (1.0 - p00) / ((1.0 - p00) + (1.0 - p11)),
	}
}

func (f *hamiltonFilter) update(ret float64) float64 {
	base := f.initSig
	if len(f.pastRets) >= 20 {
		sub := f.pastRets[max(0, len(f.pastRets)-f.baseWin):]
		absVals := make([]float64, len(sub))
		for i, r := range sub {
			absVals[i] = math.Abs(r)
		}
		slices.Sort(absVals)
		med := absVals[len(absVals)/2]
		if len(absVals)%2 == 0 {
			med = 0.5 * (absVals[len(absVals)/2-1] + med)
		}
		base = min(f.ceilSig, max(f.floorSig, med/0.67448975))
	}
	s0, s1 := max(1e-12, base*f.lowMult), max(1e-12, base*f.highMult)
	p0, p1 := mulAdd(1.0-f.alphaHigh, f.p00, f.alphaHigh*(1.0-f.p11)), mulAdd(1.0-f.alphaHigh, 1.0-f.p00, f.alphaHigh*f.p11)
	l0 := math.Log(max(p0, 1e-15)) - 0.5*math.Log(2.0*math.Pi) - math.Log(s0) - 0.5*(ret/s0)*(ret/s0)
	l1 := math.Log(max(p1, 1e-15)) - 0.5*math.Log(2.0*math.Pi) - math.Log(s1) - 0.5*(ret/s1)*(ret/s1)
	m := max(l0, l1)
	f.alphaHigh = clamp01(math.Exp(l1-m) / (math.Exp(l0-m) + math.Exp(l1-m)))
	f.pastRets = appendBounded(f.pastRets, ret, f.baseWin)
	return f.alphaHigh
}

func appendBounded(s []float64, v float64, capLen int) []float64 {
	s = append(s, v)
	if len(s) > capLen {
		return s[len(s)-capLen:]
	}
	return s
}

func rollingVol252(rets []float64, window int) float64 {
	if len(rets) == 0 {
		return 0
	}
	vals := make([]float64, 0, window)
	for _, r := range rets[max(0, len(rets)-window):] {
		if isFinite(r) {
			vals = append(vals, r)
		}
	}
	return welfordSampleStd(vals) * math.Sqrt(252.0)
}

func kaufmanER(closes []float64, window int) float64 {
	idx := len(closes) - 1
	if idx < window || closes[idx] <= 0 || closes[idx-window] <= 0 {
		return 0
	}
	vol := 0.0
	for k := idx - window + 1; k <= idx; k++ {
		if closes[k] <= 0 || closes[k-1] <= 0 {
			return 0
		}
		vol += math.Abs(closes[k] - closes[k-1])
	}
	if vol <= 1e-12 {
		return 0
	}
	return clamp01(math.Abs(closes[idx]-closes[idx-window]) / vol)
}

func trailingReturn(closes []float64, window int) float64 {
	idx := len(closes) - 1
	if idx < window || closes[idx] <= 0 || closes[idx-window] <= 0 {
		return 0
	}
	return closes[idx]/closes[idx-window] - 1.0
}

func trailingDrawdown(closes []float64, window int) float64 {
	idx := len(closes) - 1
	if idx < 0 || closes[idx] <= 0 {
		return 0
	}
	peak := 0.0
	for k := max(0, idx-window+1); k <= idx; k++ {
		peak = max(peak, closes[k])
	}
	if peak <= 0 {
		return 0
	}
	return closes[idx]/peak - 1.0
}

func calcFundingPair(pts []fundingSample, s7, s30, availUs int64) (float64, float64, bool) {
	var a7, a30, c7, c30 float64
	var n7, n30 int
	for _, p := range pts {
		if p.availUs < s30 || p.availUs > availUs {
			continue
		}
		a30, c30 = neumaierAdd(a30, c30, p.rate)
		n30++
		if p.availUs >= s7 {
			a7, c7 = neumaierAdd(a7, c7, p.rate)
			n7++
		}
	}
	if n30 == 0 {
		return 0, 0, false
	}
	f30 := (a30 + c30) / float64(n30)
	if n7 == 0 {
		return f30, f30, true
	}
	return (a7 + c7) / float64(n7), f30, true
}

func rollingCorr(x, y []float64, window int) float64 {
	if len(x) < window || len(y) < window {
		return 0
	}
	var xs, ys []float64
	for k := len(x) - window; k < len(x); k++ {
		if isFinite(x[k]) && isFinite(y[k]) {
			xs, ys = append(xs, x[k]), append(ys, y[k])
		}
	}
	if len(xs) < min(window, 20) {
		return 0
	}
	mx, my := neumaierSumSlice(xs)/float64(len(xs)), neumaierSumSlice(ys)/float64(len(ys))
	var cov, vx, vy float64
	for i := range xs {
		dx, dy := xs[i]-mx, ys[i]-my
		cov, vx, vy = mulAdd(dx, dy, cov), mulAdd(dx, dx, vx), mulAdd(dy, dy, vy)
	}
	if denom := math.Sqrt(vx * vy); denom > 1e-15 {
		return min(1.0, max(-1.0, cov/denom))
	}
	return 0
}

func validateRegimeParams(cfg Regime4AxisConfig) error {
	if (cfg.HamiltonP00Bps.Int64() == 10000 && cfg.HamiltonP11Bps.Int64() == 10000) ||
		cfg.HamiltonLowSigmaMultBps.Int64() < 0 || cfg.HamiltonHighSigmaMultBps.Int64() < 0 || cfg.HamiltonSigmaFloorBps.Int64() > cfg.HamiltonSigmaCeilingBps.Int64() {
		return ErrInvalidConfig
	}
	for _, w := range []int{cfg.HamiltonBaselineWindow, cfg.RVShortWindow, cfg.RVLongWindow, cfg.ERShortWindow, cfg.ERLongWindow, cfg.DrawdownWindow, cfg.CorrWindow} {
		if w <= 0 {
			return ErrInvalidConfig
		}
	}
	return nil
}

func evalTrendRegime(closes []float64, cfg Regime4AxisConfig) int {
	erS, erL := kaufmanER(closes, cfg.ERShortWindow), kaufmanER(closes, cfg.ERLongWindow)
	r20, r60, r120 := trailingReturn(closes, 20), trailingReturn(closes, 60), trailingReturn(closes, 120)
	dd := trailingDrawdown(closes, cfg.DrawdownWindow)
	posCnt, negCnt := countSigns(r20, r60, r120)
	if (negCnt >= 2 && (dd <= -0.08 || (erS >= 0.25 && r20 < -0.02) || (erL >= 0.20 && r60 < -0.04))) || (dd <= -0.15 && r60 < 0) {
		return 2
	}
	if posCnt >= 2 && (erS >= 0.25 || erL >= 0.20) && dd > -0.08 && r60 > 0.01 {
		return 0
	}
	return 1
}

func evalCarryRegime(funding map[spec.InstrumentID][]fundingSample, cfg Regime4AxisConfig, availUs int64) (bool, int) {
	if len(cfg.FundingIDs) == 0 {
		return false, 0
	}
	s7, s30, ppy := availUs-7*dayMicros, availUs-30*dayMicros, float64(cfg.FundingPeriodsPerYear)
	var sum7, sum30 float64
	active := 0
	for _, id := range cfg.FundingIDs {
		if f7, f30, ok := calcFundingPair(funding[id], s7, s30, availUs); ok {
			sum7, sum30, active = sum7+f7*ppy, sum30+f30*ppy, active+1
		}
	}
	if active == 0 {
		return false, 0
	}
	f7APR, f30APR := sum7/float64(active), sum30/float64(active)
	blended := mulAdd(0.5, f7APR, 0.5*f30APR)
	if f7APR < 0 || blended < float64(cfg.CarryNeutralFloorAPRBps.Int64())/float64(fixed.BpsDenom) {
		return true, 0
	}
	if blended >= float64(cfg.CarryRichAPRBps.Int64())/float64(fixed.BpsDenom) {
		return true, 2
	}
	return true, 1
}

func sampleRet(has bool, cur, prev float64, need bool) float64 {
	if !need || !has || cur <= 0 || prev <= 0 {
		return math.NaN()
	}
	return cur/prev - 1.0
}

func r7Interp(sorted []float64, idx float64) float64 {
	lo, hi := int(math.Floor(idx)), int(math.Ceil(idx))
	if lo == hi {
		return sorted[lo]
	}
	return mulAdd(idx-float64(lo), sorted[hi]-sorted[lo], sorted[lo])
}
