package instrpcta

import (
	"math"

	regimedetector "github.com/KimSeogyu/parangsae/internal/sleeves/regimedetector"
)

func sleeveProxyVol(weights map[string]float64, fallbackSyms []string, cov [][]float64) float64 {
	gross := 0.0
	for _, sym := range AllETFSymbols {
		gross += math.Abs(weights[sym])
	}
	var v float64
	if gross >= 0.05 {
		v = AnnualizedPortfolioVol(weights, AllETFSymbols, cov)
	} else {
		eq := make(map[string]float64, len(fallbackSyms))
		w := 1.0 / float64(len(fallbackSyms))
		for _, sym := range fallbackSyms {
			eq[sym] = w
		}
		v = AnnualizedPortfolioVol(eq, AllETFSymbols, cov)
	}
	return math.Max(v, 0.03)
}

func riskLensMultiplier(rp regimedetector.RegimePoint, sb StructuralBreakStats, cfg EngineConfig) float64 {
	if rp.VolState == regimedetector.VolCrisis || sb.SMT > cfg.SMTThreshold {
		return 0.60
	}
	if rp.VolState == regimedetector.VolElevated {
		return 0.85
	}
	return 1.00
}

func applyExposureCaps(weights map[string]float64, singleCap, grossCap float64) map[string]float64 {
	out := make(map[string]float64, len(weights))
	gross := 0.0
	for _, sym := range AllETFSymbols {
		w := math.Max(-singleCap, math.Min(singleCap, weights[sym]))
		if math.Abs(w) > 1e-12 {
			out[sym] = w
			gross += math.Abs(w)
		}
	}
	if gross > grossCap && gross > 0 {
		scale := grossCap / gross
		for _, sym := range AllETFSymbols {
			if _, ok := out[sym]; ok {
				out[sym] *= scale
			}
		}
	}
	return out
}

func scaleWeights(weights map[string]float64, mult float64) map[string]float64 {
	out := make(map[string]float64, len(weights))
	for sym, w := range weights {
		v := w * mult
		if math.Abs(v) > 1e-12 {
			out[sym] = v
		}
	}
	return out
}

func combineSleeves(sw []float64, rp, cta, qm map[string]float64) map[string]float64 {
	out := make(map[string]float64, len(AllETFSymbols))
	for sym, w := range rp {
		out[sym] += sw[0] * w
	}
	for sym, w := range cta {
		out[sym] += sw[1] * w
	}
	for sym, w := range qm {
		out[sym] += sw[2] * w
	}
	for sym, w := range out {
		if math.Abs(w) <= 1e-12 {
			delete(out, sym)
		}
	}
	return out
}

type dailyAllocationDecision struct {
	unthrottled   map[string]float64
	sleeveWeights map[string]float64
	sleeveVols    map[string]float64
	riskLensMult  float64
	volScalar     float64
	exAnteVol     float64
}

type decisionInput struct {
	market       AlignedMarket
	sig          precomputedSignals
	idx          int
	mode         StrategyMode
	cfg          EngineConfig
	prevSleeveW  []float64
	sleeveInited bool
}

func computeDailyDecision(in decisionInput) (dailyAllocationDecision, []float64, bool) {
	if dec, ok := standaloneDecision(in.sig, in.idx, in.mode); ok {
		return dec, in.prevSleeveW, in.sleeveInited
	}
	rows := ExtractReturnMatrix(in.market.SimpleRet, AllETFSymbols, in.idx, in.cfg.SleeveVolSpan*3)
	var cov [][]float64
	if len(rows) >= 20 {
		cov = EWMACovariance(rows, in.cfg.SleeveVolSpan)
	}
	vols := estimateSleeveVols(in.sig, in.idx, cov)
	sleeveW, inited := updateSleeveWeights(in, vols)
	combined := combineSleeves(sleeveW, in.sig.rp[in.idx].Weights, in.sig.cta[in.idx].Weights, in.sig.qm[in.idx].Weights)
	exAnteVol := 0.0
	if cov != nil {
		exAnteVol = AnnualizedPortfolioVol(combined, AllETFSymbols, cov)
	}
	if in.mode == ModeEqualWeight3Sleeve {
		return buildDecision(applyExposureCaps(combined, 1.0, in.cfg.GrossCap), sleeveW, vols, 1.0, 1.0, exAnteVol), sleeveW, inited
	}
	combGross := weightMapGross(combined)
	volScalar := computeVolScalar(exAnteVol, combGross, in.cfg)
	lensMult := 1.0
	if in.mode == ModeInstRPCTA {
		lensMult = riskLensMultiplier(in.sig.regimes[in.idx], in.sig.smtStats[in.idx], in.cfg)
	}
	capped := applyExposureCaps(scaleWeights(combined, volScalar*lensMult), in.cfg.SingleETFCap, in.cfg.GrossCap)
	return buildDecision(capped, sleeveW, vols, lensMult, volScalar, exAnteVol), sleeveW, inited
}

func standaloneDecision(sig precomputedSignals, idx int, mode StrategyMode) (dailyAllocationDecision, bool) {
	switch mode {
	case ModeBenchmark6040:
		return dailyAllocationDecision{unthrottled: map[string]float64{"SPY": 0.60, "IEF": 0.40}, riskLensMult: 1.0, volScalar: 1.0}, true
	case ModeStandaloneRPERC:
		return dailyAllocationDecision{unthrottled: cloneWeightMap(sig.rp[idx].Weights), riskLensMult: 1.0, volScalar: 1.0}, true
	case ModeStandaloneCTASym:
		return dailyAllocationDecision{unthrottled: cloneWeightMap(sig.cta[idx].Weights), riskLensMult: 1.0, volScalar: 1.0}, true
	case ModeStandaloneQMSector:
		return dailyAllocationDecision{unthrottled: cloneWeightMap(sig.qm[idx].Weights), riskLensMult: 1.0, volScalar: 1.0}, true
	default:
		return dailyAllocationDecision{}, false
	}
}

type sleeveVolTriple struct {
	rp  float64
	cta float64
	qm  float64
}

func estimateSleeveVols(sig precomputedSignals, idx int, cov [][]float64) sleeveVolTriple {
	if cov == nil {
		return sleeveVolTriple{rp: 0.08, cta: 0.08, qm: 0.14}
	}
	return sleeveVolTriple{
		rp:  sleeveProxyVol(sig.rp[idx].Weights, RPSymbols, cov),
		cta: sleeveProxyVol(sig.cta[idx].Weights, CTASymbols, cov),
		qm:  sleeveProxyVol(sig.qm[idx].Weights, SectorSymbols, cov),
	}
}

func updateSleeveWeights(in decisionInput, vols sleeveVolTriple) ([]float64, bool) {
	if in.mode == ModeEqualWeight3Sleeve {
		return []float64{1.0 / 3.0, 1.0 / 3.0, 1.0 / 3.0}, true
	}
	if !in.sleeveInited || isMonthStart(in.market.Dates, in.idx) {
		raw := []float64{1.0 / vols.rp, 1.0 / vols.cta, 1.0 / vols.qm}
		return ProjectBoxSimplex(raw, in.cfg.SleeveWeightMin, in.cfg.SleeveWeightMax), true
	}
	return in.prevSleeveW, in.sleeveInited
}

func computeVolScalar(exAnteVol, combGross float64, cfg EngineConfig) float64 {
	if exAnteVol <= 1e-6 {
		return 1.0
	}
	scalar := cfg.TargetVol / math.Max(exAnteVol, 0.02)
	if combGross > 0 && scalar*combGross > cfg.GrossCap {
		return cfg.GrossCap / combGross
	}
	return scalar
}

func buildDecision(capped map[string]float64, sleeveW []float64, vols sleeveVolTriple, extras ...float64) dailyAllocationDecision {
	return dailyAllocationDecision{
		unthrottled: capped,
		sleeveWeights: map[string]float64{
			"RP_ERC":          sleeveW[0],
			"CTA_SYM_TREND":   sleeveW[1],
			"QM_12_1M_SECTOR": sleeveW[2],
		},
		sleeveVols: map[string]float64{
			"RP_ERC":          vols.rp,
			"CTA_SYM_TREND":   vols.cta,
			"QM_12_1M_SECTOR": vols.qm,
		},
		riskLensMult: extras[0],
		volScalar:    extras[1],
		exAnteVol:    extras[2],
	}
}
