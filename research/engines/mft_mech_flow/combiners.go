package mft_mech_flow

import "math"

const (
	CombinerLookback  = 252
	CombinerVolFloor  = 0.02
	CombinerVolTarget = 0.08
	CombinerGrossCap  = 1.0
	QPShrinkage       = 0.25
	QPRefCostBpsRT    = 10.0
)

type CombinerPlan struct {
	EqCrossWeights      [][]float64
	EqSubWeights        [][][]float64
	IVPCrossWeights     [][]float64
	IVPSubWeights       [][][]float64
	QPCrossWeights      [][]float64
	QPSubWeights        [][][]float64
	QPMaxKKTResidual float64
	SleeveSignals    [][][]float64
}

func BuildCombinerPlans(md *MarketData) CombinerPlan {
	n := len(md.Dates)
	nSym := len(md.Symbols)
	kCount := len(SleeveNames)

	sleeveSignals := ComputeAllSleeveSignals(md)
	sleeveEx10 := make([][]float64, kCount)
	for k := 0; k < kCount; k++ {
		sig := sleeveSignals[k]
		sim := SimulateWeights(md, SleeveNames[k], QPRefCostBpsRT, func(t int) []float64 {
			return sig[t]
		})
		ex := make([]float64, n)
		for t := 0; t < n; t++ {
			ex[t] = sim.DailyRet[t] - md.RfDaily[t]
		}
		sleeveEx10[k] = ex
	}

	eqCross := make([][]float64, n)
	eqSub := make([][][]float64, n)
	ivpCross := make([][]float64, n)
	ivpSub := make([][][]float64, n)
	qpCross := make([][]float64, n)
	qpSub := make([][][]float64, n)

	maxKKT := 0.0

	for t := 0; t < n; t++ {
		eqMult := make([]float64, kCount)
		for k := 0; k < kCount; k++ {
			eqMult[k] = 1.0 / float64(kCount)
		}
		eqCross[t], eqSub[t] = combineAndCap(sleeveSignals, t, eqMult, nSym, CombinerGrossCap)

		ivpMult := make([]float64, kCount)
		qpMult := make([]float64, kCount)

		if t >= CombinerLookback-1 {
			invVol := make([]float64, kCount)
			sumInv := 0.0
			for k := 0; k < kCount; k++ {
				vol := sampleStd(sleeveEx10[k][t-CombinerLookback+1:t+1]) * math.Sqrt(TradingDaysYear)
				if vol < CombinerVolFloor {
					vol = CombinerVolFloor
				}
				invVol[k] = 1.0 / vol
				sumInv += invVol[k]
			}
			baseW := make([]float64, kCount)
			for k := 0; k < kCount; k++ {
				baseW[k] = invVol[k] / sumInv
			}
			portEx := make([]float64, CombinerLookback)
			start := t - CombinerLookback + 1
			for u := 0; u < CombinerLookback; u++ {
				sum := 0.0
				for k := 0; k < kCount; k++ {
					sum += baseW[k] * sleeveEx10[k][start+u]
				}
				portEx[u] = sum
			}
			portVol := sampleStd(portEx) * math.Sqrt(TradingDaysYear)
			if portVol < CombinerVolFloor {
				portVol = CombinerVolFloor
			}
			ivpScale := CombinerVolTarget / portVol
			for k := 0; k < kCount; k++ {
				ivpMult[k] = ivpScale * baseW[k]
			}

			mu, sigma := EstimateShrunkCovAndMean(sleeveEx10, t, CombinerLookback, QPShrinkage, CombinerVolFloor)
			wQP, kkt := SolveNonNegQP(mu, sigma)
			if kkt > maxKKT {
				maxKKT = kkt
			}
			qpVar := QuadForm(wQP, sigma)
			if qpVar > 1e-18 {
				qpScale := CombinerVolTarget / math.Sqrt(qpVar)
				for k := 0; k < kCount; k++ {
					qpMult[k] = qpScale * wQP[k]
				}
			}
		}

		ivpCross[t], ivpSub[t] = combineAndCap(sleeveSignals, t, ivpMult, nSym, CombinerGrossCap)
		qpCross[t], qpSub[t] = combineAndCap(sleeveSignals, t, qpMult, nSym, CombinerGrossCap)
	}

	return CombinerPlan{
		EqCrossWeights:      eqCross,
		EqSubWeights:        eqSub,
		IVPCrossWeights:     ivpCross,
		IVPSubWeights:       ivpSub,
		QPCrossWeights:      qpCross,
		QPSubWeights:        qpSub,
		QPMaxKKTResidual: maxKKT,
		SleeveSignals:    sleeveSignals,
	}
}

func combineAndCap(sleeveSignals [][][]float64, t int, mult []float64, nSym int, grossCap float64) ([]float64, [][]float64) {
	kCount := len(mult)
	netW := make([]float64, nSym)
	for k := 0; k < kCount; k++ {
		if mult[k] == 0.0 {
			continue
		}
		for s := 0; s < nSym; s++ {
			netW[s] += mult[k] * sleeveSignals[k][t][s]
		}
	}
	gross := 0.0
	for s := 0; s < nSym; s++ {
		gross += math.Abs(netW[s])
	}
	capScale := 1.0
	if gross > grossCap && gross > 0.0 {
		capScale = grossCap / gross
		for s := 0; s < nSym; s++ {
			netW[s] *= capScale
		}
	}
	subW := make([][]float64, kCount)
	for k := 0; k < kCount; k++ {
		subW[k] = make([]float64, nSym)
		effM := mult[k] * capScale
		if effM != 0.0 {
			for s := 0; s < nSym; s++ {
				subW[k][s] = effM * sleeveSignals[k][t][s]
			}
		}
	}
	return netW, subW
}
