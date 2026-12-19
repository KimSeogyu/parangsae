package mft_mech_flow

import "math"

func EstimateShrunkCovAndMean(excess [][]float64, endIdx int, window int, shrink float64, volFloor float64) ([]float64, [][]float64) {
	kCount := len(excess)
	startIdx := endIdx - window + 1
	means := make([]float64, kCount)
	mu := make([]float64, kCount)
	for k := 0; k < kCount; k++ {
		s := 0.0
		for t := startIdx; t <= endIdx; t++ {
			s += excess[k][t]
		}
		means[k] = s / float64(window)
		mu[k] = means[k] * TradingDaysYear
	}

	rawCov := make([][]float64, kCount)
	for i := 0; i < kCount; i++ {
		rawCov[i] = make([]float64, kCount)
	}
	denom := float64(window - 1)
	for i := 0; i < kCount; i++ {
		for j := i; j < kCount; j++ {
			ss := 0.0
			for t := startIdx; t <= endIdx; t++ {
				ss += (excess[i][t] - means[i]) * (excess[j][t] - means[j])
			}
			v := (ss / denom) * TradingDaysYear
			rawCov[i][j] = v
			rawCov[j][i] = v
		}
	}

	minVar := volFloor * volFloor
	sigma := make([][]float64, kCount)
	for i := 0; i < kCount; i++ {
		sigma[i] = make([]float64, kCount)
		for j := 0; j < kCount; j++ {
			if i == j {
				diagTarget := math.Max(rawCov[i][i], minVar)
				sigma[i][i] = (1.0-shrink)*rawCov[i][i] + shrink*diagTarget
			} else {
				sigma[i][j] = (1.0 - shrink) * rawCov[i][j]
			}
		}
	}
	return mu, sigma
}

func SolveNonNegQP(mu []float64, sigma [][]float64) ([]float64, float64) {
	kCount := len(mu)
	w := make([]float64, kCount)
	const maxIter = 10000
	const tol = 1e-13

	kktRes := 0.0
	for i := 0; i < kCount; i++ {
		if sigma[i][i] <= 0.0 {
			panic("non-positive diagonal in QP covariance matrix")
		}
	}
	for iter := 0; iter < maxIter; iter++ {
		for i := 0; i < kCount; i++ {
			dot := 0.0
			for j := 0; j < kCount; j++ {
				if j != i {
					dot += sigma[i][j] * w[j]
				}
			}
			val := (mu[i] - dot) / sigma[i][i]
			if val < 0.0 {
				val = 0.0
			}
			w[i] = val
		}
		kktRes = ComputeNonNegKKTResidual(w, mu, sigma)
		if kktRes <= tol {
			break
		}
	}
	if kktRes > 1e-8 {
		panic("non-negative QP failed to converge within KKT tolerance 1e-8")
	}
	return w, kktRes
}

func ComputeNonNegKKTResidual(w []float64, mu []float64, sigma [][]float64) float64 {
	kCount := len(w)
	maxRes := 0.0
	for i := 0; i < kCount; i++ {
		g := -mu[i]
		for j := 0; j < kCount; j++ {
			g += sigma[i][j] * w[j]
		}
		proj := w[i] - g
		if proj < 0.0 {
			proj = 0.0
		}
		res := math.Abs(w[i] - proj)
		if res > maxRes {
			maxRes = res
		}
	}
	return maxRes
}

func QuadForm(w []float64, sigma [][]float64) float64 {
	kCount := len(w)
	total := 0.0
	for i := 0; i < kCount; i++ {
		rowSum := 0.0
		for j := 0; j < kCount; j++ {
			rowSum += sigma[i][j] * w[j]
		}
		total += w[i] * rowSum
	}
	return total
}
