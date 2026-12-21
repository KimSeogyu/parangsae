# eval

## Overview

Package `eval` (`parangsae/internal/eval`) provides pure, deterministic floating-point statistical estimators for non-money-path research reporting and court appendix diagnostics (`FloatAllowed` in `ArchitecturePolicy.tla`), including two-pass compensated sample moments, per-step and EOD ACT/365 excess-return extraction, time-aware annualized Sharpe ratio, maximum drawdown, Herfindahl-Hirschman concentration (`HHI`), normal CDF/quantile approximations, Probabilistic Sharpe Ratio (`PSR`), Deflated Sharpe Ratio (`DSR`), and Benjamini-Hochberg false discovery rate (`BHFDR`) adjustment.

## Interface

- Sentinel errors: `ErrInsufficientData`, `ErrInvalidInput`, `ErrLengthMismatch` `[stats.go:ErrInsufficientData]` `[stats.go:ErrInvalidInput]` `[stats.go:ErrLengthMismatch]`
- `func Mean(x []float64) float64` `[stats.go:Mean]`
- `func SampleStd(x []float64) float64` `[stats.go:SampleStd]`
- `func AnnualizedSharpe(returns []float64, periodsPerYear float64) float64` `[stats.go:AnnualizedSharpe]`
- `func ExcessReturns(returns, rfPerStep []float64) ([]float64, error)` `[stats.go:ExcessReturns]`
- `func DailyExcessReturns(dates []timeline.Date, equityTicks []int64, idleRateBps fixed.Bps) ([]float64, float64)` `[stats.go:DailyExcessReturns]`
- `func MaxDrawdown(equity []float64) (float64, error)` `[stats.go:MaxDrawdown]`
- `func HHI(weights []float64) float64` `[stats.go:HHI]`
- `func SkewKurt(x []float64) (float64, float64)` `[stats.go:SkewKurt]`
- `func NormCDF(z float64) float64` `[stats.go:NormCDF]`
- `func NormInvCDF(p float64) float64` `[stats.go:NormInvCDF]`
- `func PSR(srBar, srBenchmark, skew, kurt float64, n int) float64` `[stats.go:PSR]`
- `func DSR(returns []float64, numTrials int, srVar float64) float64` `[stats.go:DSR]`
- `func BHFDR(pvals []float64) ([]float64, error)` `[stats.go:BHFDR]`
- `type AppendixStats struct { TotalTrades int; WinningTrades int; WinRate float64; AnnualSharpe float64; MaxDrawdown float64; DSR float64; PnLHHI float64; RejectedCount int }` `[stats.go:AppendixStats]`

## Invariants

- Strict finiteness guarantee: no function in `internal/eval` ever returns `NaN` or `±Inf`. Non-finite inputs return `ErrInvalidInput` from `ExcessReturns`, `MaxDrawdown`, and `BHFDR`, `(0, 3.0)` from `SkewKurt`, and finite zero/clamped defaults (`0`, `-8.0`, `8.0`, or `[0, 1]`) across all scalar estimators `[stats.go:isFinite]` `[stats.go:allFinite]`.
- Compensated mean, deviation pre-scaling, & unified scale-relative dispersion guard: `Mean` uses a two-pass compensated estimator `m0 + sum(v - m0)/n` so constant slices (`[0.1, 0.1, 0.1]`) suffer zero drift; `SampleStd` and `SkewKurt` normalize deviations by `maxDev = max(|v - m|)` before accumulating `u^2`, `u^3`, and `u^4` so extreme scales (`1e80`, `1e200`) remain overflow-free and strictly scale-invariant; and `SampleStd`, `SkewKurt`, `AnnualizedSharpe`, and `DSR` share `tol = max(1e-12, 64 * 2^-52 * max(1.0, maxAbs))`, treating dispersion `<= tol` as `0` (`(0, 3.0)` for `SkewKurt`) `[stats.go:dispersionTol]` `[stats.go:Mean]` `[stats.go:SampleStd]` `[stats.go:SkewKurt]` `[stats.go:AnnualizedSharpe]` `[stats.go:DSR]`.
- ACT/365 excess returns, post-wipeout zero-equity retention, & elapsed-time annualization: `ExcessReturns` validates equal lengths (`ErrLengthMismatch`) and finite elements/differences (`ErrInvalidInput`); `DailyExcessReturns` collapses intraday same-date points to EOD `(date_k, E_k)`, emits `(E_k - E_{k-1})/E_{k-1} - rf` when `E_{k-1} > 0`, emits `0.0 - rf` on post-wipeout `0 -> 0` intervals after prior positive equity (`seenPositive`), skips leading non-positive / `0 -> positive` undefined ratios without `NaN`/`Inf`, and returns `periodsPerYear = 365.25 * float64(len(excess)) / float64(totalCalendarDays)` `[stats.go:ExcessReturns]` `[stats.go:DailyExcessReturns]`.
- `MaxDrawdown` returns `(0, nil)` for empty or all-zero slices, rejects any `NaN`/`±Inf` element or negative value prior to a positive peak (`[-10, -50, -100]`, `[0, -10]`) with `ErrInvalidInput`, and clamps fractional drawdown `(peak - v) / peak` across positive running peaks `peak > 0` to `[0, 1]` (`1.0` whenever `v <= 0`) `[stats.go:MaxDrawdown]`.
- `HHI` rejects non-finite slices (`0`), finds `maxPos` across strictly positive entries (`w > 0`), returns `0` if `maxPos <= 0`, normalizes `u = w / maxPos` to avoid overflow at extreme scales (`1e308`), and returns `sum(u^2) / sum(u)^2` in `(0, 1]` `[stats.go:HHI]`.
- `NormCDF` returns `0` for `NaN` and otherwise computes `0.5 * math.Erfc(-z / math.Sqrt2)`; `NormInvCDF` returns `0` for `NaN` and clamps `p <= 0` to `-8.0` and `p >= 1` to `8.0` around a 3-region rational approximation `[stats.go:NormCDF]` `[stats.go:NormInvCDF]`.
- `PSR` expects raw Pearson kurtosis (`kurt = 3.0` for normal), rejects impossible Pearson moments (`kurt < skew*skew + 1 - 1e-9`) with `0`, evaluates `denomSq = 1 - skew*srBar + ((kurt-1)/4)*srBar^2` (switching to overflow-safe scaled variance `inv^2 - skew*inv + (kurt-1)/4` with signed `inv = 1/srBar` and difference `(srBar/s - srBenchmark/s)` whenever `denomSq` is non-finite so large finite `srBar` is never misclassified as zero variance), and at zero-variance stationary points (`<= 1e-18` or non-finite scaled variance / `z`) returns `1.0` (`srBar > srBenchmark`), `0.5` (`srBar == srBenchmark`), or `0.0` (`srBar < srBenchmark`); `DSR` returns `0` when `len(returns) < 4`, `numTrials < 1`, `!isFinite(srVar)`, or `SampleStd(returns) <= tol`, defaults `srVar` to `1.0 / float64(n)` when `srVar <= 0` (`numTrials > 1`), and evaluates `PSR` against the Euler-Mascheroni multiple-testing benchmark `eMax` `[stats.go:PSR]` `[stats.go:DSR]`.
- Input-slice immutability & `BHFDR` validation: `BHFDR` returns `(nil, nil)` for empty input, rejects any `NaN`, `±Inf`, `p < 0`, or `p > 1` with `ErrInvalidInput`, sorts a separate index slice with deterministic ascending-index tie-breaking (`idx[i] < idx[j]` when `pi == pj`), and enforces step-up `q`-value monotonicity clamped to `<= 1.0` `[stats.go:BHFDR]`.

## Side Effects

- None.

## Verification

- Run: `go test -race ./internal/eval/...`
