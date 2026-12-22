package regimedetector

import "math"

type volSignals struct {
	crisisProb float64
	hamProb    float64
	vix        float64
	vixSlope   float64
	volRatio   float64
}

type trendSignals struct {
	er20   float64
	er60   float64
	ret20  float64
	ret60  float64
	ret120 float64
	dd252  float64
}

type carrySignals struct {
	hasCarry     bool
	f7APR        float64
	f30APR       float64
	hasLiveBasis bool
	avgBasisBps  float64
}

func computeCrisisProb(hamProb, vix, vixSlope, volRatio float64) float64 {
	sHam := clamp01(hamProb)
	sVix := 0.0
	if vix > 0 {
		sVix = clamp01((vix - 16.0) / 20.0)
	}
	sSlope := clamp01((vixSlope - 0.88) / 0.22)
	sRatio := clamp01((volRatio - 0.90) / 0.85)
	return clamp01(0.35*sHam + 0.25*sVix + 0.25*sSlope + 0.15*sRatio)
}

func classifyVolRegime(s volSignals) VolRegime {
	if s.crisisProb >= 0.60 || (s.vix >= 28.0 && s.vixSlope >= 1.00) || (s.vixSlope >= 1.04 && s.hamProb >= 0.70) {
		return VolCrisis
	}
	if s.crisisProb >= 0.30 || s.vix >= 20.0 || s.volRatio >= 1.25 || s.hamProb >= 0.50 {
		return VolElevated
	}
	return VolCalm
}

func countReturnSigns(ret20, ret60, ret120 float64) (int, int) {
	posCount, negCount := 0, 0
	for _, r := range []float64{ret20, ret60, ret120} {
		if r > 0 {
			posCount++
		} else if r < 0 {
			negCount++
		}
	}
	return posCount, negCount
}

func classifyTrendRegime(s trendSignals) TrendRegime {
	posCount, negCount := countReturnSigns(s.ret20, s.ret60, s.ret120)
	effDown := s.dd252 <= -0.08 || (s.er20 >= 0.25 && s.ret20 < -0.02) || (s.er60 >= 0.20 && s.ret60 < -0.04)
	if (negCount >= 2 && effDown) || (s.dd252 <= -0.15 && s.ret60 < 0) {
		return TrendDown
	}
	if posCount >= 2 && (s.er20 >= 0.25 || s.er60 >= 0.20) && s.dd252 > -0.08 && s.ret60 > 0.01 {
		return TrendUp
	}
	return ChopMR
}

func classifyCorrRegime(corrSPYTLT, corrSPYBTC float64, cfg Config) CorrRegime {
	if corrSPYTLT > cfg.InflationCorrThreshold {
		return CorrInflationShock
	}
	if corrSPYBTC > cfg.RiskOffBTCStockThreshold {
		return CorrRiskOffConvergence
	}
	return CorrDiversified
}

func classifyCarryRegime(s carrySignals, cfg Config) CarryRegime {
	if !s.hasCarry {
		return CarryUnavailable
	}
	if s.hasLiveBasis && s.avgBasisBps < 0.0 {
		return CarryCompressed
	}
	if s.f7APR < 0.0 {
		return CarryCompressed
	}
	blended := 0.5*s.f7APR + 0.5*s.f30APR
	if blended >= cfg.CarryRichAPRPct {
		return CarryRich
	}
	if blended < cfg.CarryNeutralFloorAPRPct {
		return CarryCompressed
	}
	return CarryNeutral
}

func RecommendWeights(sig RegimeSignals) SleeveWeights {
	w := SleeveWeights{
		EquityTrend:    0.35,
		BondDuration:   0.25,
		GoldCommodity:  0.15,
		CryptoMomentum: 0.10,
		CryptoCarry:    0.10,
		CashDefensive:  0.05,
	}
	applyTrendTilt(&w, sig.Trend)
	applyCorrTilt(&w, sig.Corr)
	applyCarryTilt(&w, sig.Carry)
	applyVolTilt(&w, sig.Vol)
	w.CashDefensive += clamp01(sig.CrisisProb) * 0.20
	return normalizeWeights(w)
}

func applyTrendTilt(w *SleeveWeights, trend TrendRegime) {
	switch trend {
	case TrendUp:
		w.EquityTrend += 0.10
		w.CryptoMomentum += 0.05
	case TrendDown:
		w.EquityTrend = 0.05
		w.CryptoMomentum = 0.00
		w.CashDefensive += 0.25
		w.GoldCommodity += 0.05
	case ChopMR:
		w.EquityTrend -= 0.10
		w.CryptoMomentum -= 0.05
		w.CashDefensive += 0.10
	}
}

func applyCorrTilt(w *SleeveWeights, corr CorrRegime) {
	switch corr {
	case CorrInflationShock:
		w.BondDuration = 0.05
		w.GoldCommodity += 0.15
		w.CashDefensive += 0.10
	case CorrRiskOffConvergence:
		w.CryptoMomentum *= 0.40
		w.CashDefensive += 0.05
	}
}

func applyCarryTilt(w *SleeveWeights, carry CarryRegime) {
	switch carry {
	case CarryRich:
		w.CryptoCarry = 0.20
	case CarryNeutral:
		w.CryptoCarry = 0.10
	case CarryCompressed, CarryUnavailable:
		w.CryptoCarry = 0.00
	}
}

func applyVolTilt(w *SleeveWeights, vol VolRegime) {
	switch vol {
	case VolElevated:
		w.EquityTrend *= 0.70
		w.CryptoMomentum *= 0.50
		w.CashDefensive += 0.15
	case VolCrisis:
		w.EquityTrend = 0.00
		w.CryptoMomentum = 0.00
		w.CryptoCarry *= 0.25
		w.GoldCommodity += 0.10
		w.CashDefensive += 0.40
	}
}

func normalizeWeights(w SleeveWeights) SleeveWeights {
	w.EquityTrend = math.Max(0, w.EquityTrend)
	w.BondDuration = math.Max(0, w.BondDuration)
	w.GoldCommodity = math.Max(0, w.GoldCommodity)
	w.CryptoMomentum = math.Max(0, w.CryptoMomentum)
	w.CryptoCarry = math.Max(0, w.CryptoCarry)
	w.CashDefensive = math.Max(0, w.CashDefensive)

	sum := w.EquityTrend + w.BondDuration + w.GoldCommodity + w.CryptoMomentum + w.CryptoCarry + w.CashDefensive
	if sum <= 1e-12 {
		return SleeveWeights{CashDefensive: 1.0}
	}
	w.EquityTrend /= sum
	w.BondDuration /= sum
	w.GoldCommodity /= sum
	w.CryptoMomentum /= sum
	w.CryptoCarry /= sum
	w.CashDefensive /= sum
	return w
}
