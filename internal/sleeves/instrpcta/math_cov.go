package instrpcta

import (
	"errors"
	"math"
)

func LedoitWolfCovariance(rows [][]float64) ([][]float64, float64) {
	tCount := len(rows)
	if tCount == 0 || len(rows[0]) == 0 {
		return nil, 1.0
	}
	n := len(rows[0])
	means := computeColMeans(rows, n)
	centered, sample := computeSampleCov(rows, means, n)
	mu := matrixTrace(sample) / float64(n)
	delta := computeLWShrinkage(centered, sample, mu)
	return shrinkCovMatrix(sample, mu, delta), delta
}

func computeColMeans(rows [][]float64, n int) []float64 {
	means := make([]float64, n)
	for _, r := range rows {
		for j := 0; j < n; j++ {
			means[j] += r[j]
		}
	}
	invT := 1.0 / float64(len(rows))
	for j := 0; j < n; j++ {
		means[j] *= invT
	}
	return means
}

func computeSampleCov(rows [][]float64, means []float64, n int) ([][]float64, [][]float64) {
	tCount := len(rows)
	centered := make([][]float64, tCount)
	sample := allocSquare(n)
	for k := 0; k < tCount; k++ {
		c := make([]float64, n)
		for j := 0; j < n; j++ {
			c[j] = rows[k][j] - means[j]
		}
		centered[k] = c
		addOuterProduct(sample, c, 1.0)
	}
	invT := 1.0 / float64(tCount)
	for i := 0; i < n; i++ {
		for j := 0; j < n; j++ {
			sample[i][j] *= invT
		}
	}
	return centered, sample
}

func allocSquare(n int) [][]float64 {
	m := make([][]float64, n)
	for i := 0; i < n; i++ {
		m[i] = make([]float64, n)
	}
	return m
}

func addOuterProduct(dst [][]float64, v []float64, weight float64) {
	n := len(v)
	for i := 0; i < n; i++ {
		wvi := weight * v[i]
		for j := 0; j < n; j++ {
			dst[i][j] += wvi * v[j]
		}
	}
}

func matrixTrace(m [][]float64) float64 {
	trace := 0.0
	for i := range m {
		trace += m[i][i]
	}
	return trace
}

func computeLWShrinkage(centered, sample [][]float64, mu float64) float64 {
	n := len(sample)
	d2 := 0.0
	for i := 0; i < n; i++ {
		for j := 0; j < n; j++ {
			target := 0.0
			if i == j {
				target = mu
			}
			diff := sample[i][j] - target
			d2 += diff * diff
		}
	}
	if d2 <= 1e-18 {
		return 1.0
	}
	bBar2 := 0.0
	for _, c := range centered {
		bBar2 += outerDiffSq(c, sample)
	}
	tCount := float64(len(centered))
	bBar2 /= tCount * tCount
	delta := math.Min(bBar2, d2) / d2
	return math.Max(0.0, math.Min(1.0, delta))
}

func outerDiffSq(c []float64, sample [][]float64) float64 {
	n := len(c)
	normSq := 0.0
	for i := 0; i < n; i++ {
		ci := c[i]
		for j := 0; j < n; j++ {
			diff := ci*c[j] - sample[i][j]
			normSq += diff * diff
		}
	}
	return normSq
}

func shrinkCovMatrix(sample [][]float64, mu, delta float64) [][]float64 {
	n := len(sample)
	shrunk := allocSquare(n)
	for i := 0; i < n; i++ {
		for j := 0; j < n; j++ {
			target := 0.0
			if i == j {
				target = mu
			}
			shrunk[i][j] = (1.0-delta)*sample[i][j] + delta*target
		}
		if shrunk[i][i] < 1e-10 {
			shrunk[i][i] = 1e-10
		}
	}
	return shrunk
}

func EWMACovariance(rows [][]float64, span int) [][]float64 {
	if len(rows) == 0 {
		return nil
	}
	n := len(rows[0])
	cov := allocSquare(n)
	if n == 0 {
		return cov
	}
	if span < 2 {
		span = 2
	}
	decay := 1.0 - 2.0/float64(span+1)
	mean, wSum := ewmaWeightedMean(rows, n, decay)
	accumulateEWMACov(cov, rows, mean, decay)
	symmetrizeAndFloorCov(cov, wSum)
	return cov
}

func ewmaWeightedMean(rows [][]float64, n int, decay float64) ([]float64, float64) {
	mean := make([]float64, n)
	wSum := 0.0
	w := 1.0
	for k := len(rows) - 1; k >= 0; k-- {
		for j := 0; j < n; j++ {
			mean[j] += w * rows[k][j]
		}
		wSum += w
		w *= decay
	}
	if wSum > 0 {
		for j := 0; j < n; j++ {
			mean[j] /= wSum
		}
	}
	return mean, wSum
}

func accumulateEWMACov(cov, rows [][]float64, mean []float64, decay float64) {
	n := len(mean)
	w := 1.0
	for k := len(rows) - 1; k >= 0; k-- {
		for i := 0; i < n; i++ {
			di := rows[k][i] - mean[i]
			for j := i; j < n; j++ {
				cov[i][j] += w * di * (rows[k][j] - mean[j])
			}
		}
		w *= decay
	}
}

func symmetrizeAndFloorCov(cov [][]float64, wSum float64) {
	n := len(cov)
	if wSum > 0 {
		for i := 0; i < n; i++ {
			for j := i; j < n; j++ {
				v := cov[i][j] / wSum
				cov[i][j] = v
				cov[j][i] = v
			}
		}
	}
	for i := 0; i < n; i++ {
		if cov[i][i] < 1e-10 {
			cov[i][i] = 1e-10
		}
	}
}

func SolveERC(cov [][]float64, budgets []float64) (ERCSolution, error) {
	b, err := validateAndNormalizeBudgets(cov, budgets)
	if err != nil {
		return ERCSolution{}, err
	}
	n := len(cov)
	y := make([]float64, n)
	for i := 0; i < n; i++ {
		y[i] = math.Sqrt(b[i] / cov[i][i])
	}
	const maxIter = 5000
	const tol = 1e-12
	for iter := 1; iter <= maxIter; iter++ {
		updateERCVector(cov, b, y)
		x := normalizePositive(y)
		rc, portVar, maxErr := evalERCRiskContrib(cov, b, x)
		if maxErr <= tol {
			return ERCSolution{
				Weights:           x,
				RiskContributions: rc,
				TargetBudgets:     b,
				MaxRCErr:          maxErr,
				PortfolioVol:      math.Sqrt(math.Max(portVar, 0)) * math.Sqrt(252.0),
				Iterations:        iter,
			}, nil
		}
	}
	return ERCSolution{}, errors.New("erc solver did not converge within max iterations")
}

func validateAndNormalizeBudgets(cov [][]float64, budgets []float64) ([]float64, error) {
	n := len(cov)
	if n == 0 || len(budgets) != n {
		return nil, errors.New("invalid covariance or budget dimensions")
	}
	b := make([]float64, n)
	bSum := 0.0
	for i := 0; i < n; i++ {
		if budgets[i] <= 0 {
			return nil, errors.New("erc budgets must be strictly positive")
		}
		if len(cov[i]) != n || cov[i][i] <= 0 {
			return nil, errors.New("covariance matrix must have positive diagonal")
		}
		b[i] = budgets[i]
		bSum += b[i]
	}
	for i := 0; i < n; i++ {
		b[i] /= bSum
	}
	return b, nil
}

func updateERCVector(cov [][]float64, b, y []float64) {
	n := len(cov)
	for i := 0; i < n; i++ {
		s := offDiagDot(cov[i], y, i)
		cii := cov[i][i]
		disc := s*s + 4.0*cii*b[i]
		y[i] = math.Max((-s+math.Sqrt(disc))/(2.0*cii), 1e-15)
	}
}

func offDiagDot(row, y []float64, skip int) float64 {
	s := 0.0
	for j := range row {
		if j != skip {
			s += row[j] * y[j]
		}
	}
	return s
}

func normalizePositive(y []float64) []float64 {
	ySum := 0.0
	for _, v := range y {
		ySum += v
	}
	x := make([]float64, len(y))
	for i, v := range y {
		x[i] = v / ySum
	}
	return x
}

func evalERCRiskContrib(cov [][]float64, b, x []float64) ([]float64, float64, float64) {
	n := len(x)
	sigmaX := make([]float64, n)
	portVar := 0.0
	for i := 0; i < n; i++ {
		v := 0.0
		for j := 0; j < n; j++ {
			v += cov[i][j] * x[j]
		}
		sigmaX[i] = v
		portVar += x[i] * v
	}
	rc := make([]float64, n)
	maxErr := 0.0
	for i := 0; i < n; i++ {
		if portVar > 0 {
			rc[i] = (x[i] * sigmaX[i]) / portVar
		}
		if errVal := math.Abs(rc[i] - b[i]); errVal > maxErr {
			maxErr = errVal
		}
	}
	return rc, portVar, maxErr
}
