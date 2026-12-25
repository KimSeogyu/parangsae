# `internal/signal`

## Overview
`internal/signal` provides `parangsae`'s unified causal signal and feature operator kernel built over `[operator.go:CausalOperator]` and `[operator.go:QuantizedVector]`. Operators ingest bitemporal `timeline.Causal[timeline.Fact]` events via `Step`, maintain deterministic internal float state, emit quantized `fixed.Int128` vectors wrapped by `timeline.SealDerived` in `[operator.go:sealQuantized]`, expose deterministic UTF-8 sorted `[canonical_spec.go:canonSpec]` specifications, and support lossless checkpoint serialization keyed by `spec.InstrumentID` so `Restore` remaps cleanly across `spec.InstrumentInterner` instances.

## Invariants
- Causal contract & error sentinels: `[operator.go:ErrNotReady]`, `[operator.go:ErrInvalidConfig]`, and `[operator.go:ErrNonFiniteInput]` govern readiness, construction/restore validation, and `NaN`/`Inf` rejection. `[operator.go:QuantizedVector]` exposes sorted read-only `Get`, `Keys`, and `Range` accessors, and `[operator.go:sealQuantized]` enforces finite conversion (`[operator.go:float64ToInt128]`) before calling `timeline.SealDerived`.
- Cross-OS deterministic arithmetic: `[operator.go:mulAdd]` computes `float64(a*b) + c` explicitly without `math.FMA` so `amd64` and `arm64` results agree, paired with `[operator.go:neumaierAdd]` / `[operator.go:neumaierSumSlice]` and `[operator.go:welfordSampleStd]` for numerically stable accumulators.
- Idempotent event deduplication: `[operator.go:stepDeduper]` tracks exact `(AvailUs, SourceEvent, InstrumentKey, Kind, IngestSeq, FactDiscriminator)` tuples in `[operator.go:makeDedupKey]` so replayed or duplicated facts are ignored without double-counting.
- Time-series operators: `[timeseries.go:NewSMA]`, `[timeseries.go:NewEMA]`, `[timeseries.go:NewVol]`, and `[timeseries.go:NewFundingCarry]` maintain per-instrument state in `[timeseries.go:tsOperator]`, encoding internal accumulators with `[operator.go:floatsToBits]` / `[operator.go:bitsToFloats]` (`math.Float64bits` / `math.Float64frombits`) during `Snapshot` and `Restore`.
- Cross-sectional & vol-target operators: `[cross_section.go:NewCSRank]` (midrank ties within `csRankTieEps = 1e-12` via `[operator.go:computeCSRank]`), `[cross_section.go:NewCSZScore]` (`[operator.go:computeCSZScore]`), `[cross_section.go:NewWinsorize]` (R-7 quantiles via `[canonical_spec.go:r7Interp]`, rejecting `limitBps >= 5000`), and `[cross_section.go:NewVolTargetWeights]` (using `[cross_section.go:VolTargetConfig]`, rejecting `src == volOp`) filter upstream instruments point-in-time by `maxAge`, `UniverseListed`, and bar halted/delisted flags.
- 4-axis regime operator: `[regime.go:NewRegime4Axis]` (`[regime.go:Regime4AxisConfig]`, `[regime.go:regimeOperator]`) combines a 2-state `[canonical_spec.go:hamiltonFilter]` with `[canonical_spec.go:rollingVol252]`, `[canonical_spec.go:evalTrendRegime]`, `[regime.go:regimeOperator.classifyCorr]`, and `[canonical_spec.go:evalCarryRegime]`, applies `[operator.go:hysteresisState]` dwell (`MinDwellDays`, default `3`), and emits synthetic `REGIME:regime:{VOL,TREND,CORR,CARRY,CRISIS_PROB}` entries (omitting `CARRY` when unavailable).

## Side Effects
- No filesystem, network, environment, wall-clock, `unsafe`, `reflect`, or mutable package-level global state side effects. Package-level sentinel errors (`[operator.go:ErrNotReady]`, `[operator.go:ErrInvalidConfig]`, `[operator.go:ErrNonFiniteInput]`) are immutable, and `Step` / `Restore` mutate only the receiver instance.

## Verification
- Run: `go test -count=1 -race ./internal/signal/...`
