# eval

## Overview

Package `eval` (`parangsae/internal/eval`) provides pure, deterministic floating-point statistical estimators for non-money-path research reporting and court appendix diagnostics (`FloatAllowed` in `ArchitecturePolicy.tla`), including sample moments, annualized Sharpe ratio, maximum drawdown, Herfindahl-Hirschman concentration (`HHI`), normal CDF/quantile approximations, Probabilistic Sharpe Ratio (`PSR`), Deflated Sharpe Ratio (`DSR`), and Benjamini-Hochberg false discovery rate (`BHFDR`) adjustment.

## Interface

- `var ErrInsufficientData error` `[stats.go:ErrInsufficientData]`
- `func Mean(x []float64) float64` `[stats.go:Mean]`
- `func SampleStd(x []float64) float64` `[stats.go:SampleStd]`
- `func AnnualizedSharpe(returns []float64, periodsPerYear float64) float64` `[stats.go:AnnualizedSharpe]`
- `func MaxDrawdown(equity []float64) float64` `[stats.go:MaxDrawdown]`
- `func HHI(weights []float64) float64` `[stats.go:HHI]`
- `func SkewKurt(x []float64) (float64, float64)` `[stats.go:SkewKurt]`
- `func NormCDF(z float64) float64` `[stats.go:NormCDF]`
- `func NormInvCDF(p float64) float64` `[stats.go:NormInvCDF]`
- `func PSR(srBar, srBenchmark, skew, kurt float64, n int) float64` `[stats.go:PSR]`
- `func DSR(returns []float64, numTrials int, srVar float64) float64` `[stats.go:DSR]`
- `func BHFDR(pvals []float64) []float64` `[stats.go:BHFDR]`
- `type AppendixStats struct { TotalTrades int; WinningTrades int; WinRate float64; AnnualSharpe float64; MaxDrawdown float64; DSR float64; PnLHHI float64; RejectedCount int }` `[stats.go:AppendixStats]`

## Invariants

- Degenerate-sample zero guards: `Mean` returns `0` for `len(x) == 0`; `SampleStd` returns `0` for `len(x) < 2` and otherwise uses Bessel's `n - 1` denominator; `AnnualizedSharpe` returns `0` when `len(returns) < 2`, `periodsPerYear <= 0`, or `SampleStd(returns) <= 1e-18` `[stats.go:Mean]` `[stats.go:SampleStd]` `[stats.go:AnnualizedSharpe]`.
- `MaxDrawdown` returns `0` for empty slices or non-positive running peaks (`peak <= 0`), evaluating fractional drawdown `(peak - v) / peak` only when `peak > 0` `[stats.go:MaxDrawdown]`.
- `HHI` filters strictly positive entries (`w > 0`), returns `0` if positive sum `sumPos <= 0`, and otherwise returns normalized `sum((w / sumPos)^2)` in `(0, 1]` `[stats.go:HHI]`.
- `SkewKurt` returns Gaussian baseline `(0, 3.0)` (raw Pearson kurtosis `3.0`, not excess kurtosis) when `len(x) < 4` or second central moment `m2 <= 1e-24` `[stats.go:SkewKurt]`.
- `NormCDF` computes `0.5 * math.Erfc(-z / math.Sqrt2)`, and `NormInvCDF` clamps `p <= 0` to `-8.0` and `p >= 1` to `8.0` around a 3-region rational approximation split at `pLow = 0.02425` and `pHigh = 0.97575` `[stats.go:NormCDF]` `[stats.go:NormInvCDF]`.
- `PSR` expects raw kurtosis (`kurt = 3.0` for normal) in `denomSq = 1 - skew*srBar + ((kurt-1)/4)*srBar^2` and returns `0` when `n <= 1` or `denomSq <= 1e-18`; `DSR` returns `0` when `len(returns) < 4`, `numTrials < 1`, or `SampleStd(returns) <= 1e-18`, defaults `srVar` to `1.0 / float64(n)` when `srVar <= 0` (`numTrials > 1`), and evaluates `PSR` against the Euler-Mascheroni multiple-testing benchmark `eMax` `[stats.go:PSR]` `[stats.go:DSR]`.
- Input-slice immutability and `BHFDR` monotonicity: no function mutates its input slice (`BHFDR` sorts a separate index slice, returns `nil` for `len(pvals) == 0`, and enforces step-up `q`-value monotonicity clamped to `<= 1.0` aligned to original indices) `[stats.go:BHFDR]`.

## Side Effects

- None.

## Verification

- Run: `go test -race ./internal/eval/...`
