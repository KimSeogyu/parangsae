# court

## Overview

Package `court` (`github.com/KimSeogyu/parangsae/internal/court`) implements the v2 four-proposition adversarial refutation court evaluating a `TrialRequest` against streaming `forward.FactIteratorFactory` manifests into a `Verdict` (`PROVEN_VALID` | `DEV_PASS` | `UNCOUNTED_PASS` | `REFUTED` | `AUDIT_PASS` | `AUDIT_FAIL`) backed by a `forward.SignedReceiptV2`. It imports only `internal/{fixed,timeline,spec,ledger,event,event/codec,runtime,eval,forward}` (with subpackages under `internal/event/*` for concrete `DisclosureDetail` mutation), delegates Ed25519 receipt verification and `trials.jsonl` I/O to `internal/forward`, and leaves manifest/parquet storage and CLI secret loading to injected interfaces.

## Interface

- `func Judge(ctx context.Context, req TrialRequest) (Verdict, error)` evaluates development (and, when `UnlockHoldout` is true and all dev gates pass, single-shot sealed holdout) propositions P1..P4 and emits `Verdict` with `Receipt` (`*forward.SignedReceiptV2`) `[judge.go:Judge]`.
- `type TrialLog struct` (opaque handle, zero value means unlogged) constructed via `CanonicalTrialLog(preregPath)` or `ScratchTrialLog(path)` `[trial_log_location.go:TrialLog]` `[trial_log_location.go:CanonicalTrialLog]` `[trial_log_location.go:ScratchTrialLog]`.
- `func VerifyOutputPaths(trialLog TrialLog, outputs, inputs []FlagPath) error` blocks symlinks, directory overlaps, and writes inside `research/prereg` `[output_paths.go:VerifyOutputPaths]`.
- `func MarshalVerdictJSON(v Verdict) ([]byte, error)` validates `v.Receipt != nil` (`ErrMissingReceipt`) and serializes indented JSON compatible with line-filtered digests `[types.go:MarshalVerdictJSON]`.
- `func MarshalDevReportJSON(v Verdict, familyTrials int) ([]byte, error)` builds `DevReportV2` (`realized_risk` from `FirstFillUs`, `equity_curve`, `family_dsr`) without rerunning backtests or recording trials `[dev_report.go:MarshalDevReportJSON]`.
- `func FormatVerdict(v Verdict) string` renders human-readable verdict summaries and proposition counterexamples `[types.go:FormatVerdict]`.

## Invariants

- **Canonical vs. Scratch Logging & Pre-Row-1 Validation**: `CanonicalTrialLog` resolves `<repo root>/research/prereg/trials.jsonl`; `ScratchTrialLog` forbids any `research/prereg` directory or hard-linked file. `Judge` verifies `TrialLogCheckpoint` (`DefaultTrialLogCheckpoint()` when nil) via `VerifyFile`, validates `PreregPath`/`PreregSHA256`, inspects dev and holdout manifests via `FactIteratorFactory.InspectManifest`, checks `CheckHoldoutMarkets` (`AssetUSEquity` holdout refused with `ErrUSEquityHoldoutForbidden`), enforces global `(HypothesisID, PreregSHA256, HoldoutManifestSHA256)` and `(AssetClass, HoldoutStart..HoldoutEnd)` seal uniqueness, and verifies `req.ReceiptSigner` against `ReceiptKeyring` before writing Row 1 (`HOLDOUT_UNLOCKED`) `[judge.go:prepareEvalContext]` `[hopeless_trial.go:validateJudgeRequest]` `[holdout.go:prevalidateHoldoutManifests]` `[holdout_markets.go:checkHoldoutMarkets]` `[holdout_unlock.go:isHoldoutAlreadyUnlocked]` `[receipt_sign.go:verifySignerInKeyring]`.
- **Two-Pass Streaming P1 (No Lookahead)**: Pass 1 records deduplicated `PrefixCheckpoints` (up to 32 cutoffs, prioritizing `HasStateMutation == true`). Pass 2 opens fresh iterators wrapped in `MutatingFactIterator` (overflow-safe `timeline.Fact` mutations across bars, L1/L2 books via `mutateQuoteL1Fact` / `mutateBookL2Fact`, concrete `event.DisclosureDetail` payloads via `mutateDisclosureDetail`, corporate actions, series, FX, and funding rates) and executes `runtime.Run` with `PrefixHashCutoffUs` and `StopAfterExtraTimestamps: 2`, asserting O(1) `PrefixRollingHash` equality `[causality.go:judgeCausality]` `[mutate.go:MutatingFactIterator]` `[mutate_book.go:mutateBookL2Fact]` `[mutate_book.go:mutateQuoteL1Fact]` `[mutate_docs.go:mutateDisclosureDetail]`.
- **P2 (Conservation, Verified Raw Fills, Fresh Marks)**: Checks `ConservationOK`, `AllFillsVerifiedRaw`, zero-ULP accounting, `TerminalPositionMark.VerifiedRaw`, and calendar/session staleness limits including underlying marks and grant ages on rights entitlements `[accounting.go:judgeAccountingAndFills]` `[stale_mark.go:judgeRealFillsAndFreshMarks]`.
- **P3 (+1 Bar Delay, 2x Friction, O(1) Top-1 Removal)**: Requires positive reporting-currency excess over risk-free cash (`InitialCapital` converted at $t_0$ via `fxCaptureIterator`), surviving `FillDelayBars + 1` and `CostStressMultiplier = 2` stress runs, and strictly positive excess after subtracting the largest non-`FX:` `UnderlyingCode` contribution (`max(RealizedNetPnL + FundingAndDiv + EndOpenMTMPnL + NetCashFlowRFInt, MaxEpisodePnL + MaxEpisodeNetCashFlowRFInt)`). Also computes `PnLHHI` excluding `FX:` keys `[edge.go:judgeRealEdgeAndFragility]` `[edge_outlier.go:checkDropTop1Outlier]` `[accounting.go:computeNonFXPnLHHI]`.
- **P4 (HAC-DSR, Single-Shot Holdout, Ed25519 Receipt Signing)**: Evaluates Lo (2002) HAC-DSR via `eval.ComputeHACDSR` against `CountByAssetClass` and empirical cross-trial variance (`>= 0.95`). `LiquidityPolicy == "auto"` resolves to `"volume_cap"` on alpha or non-ETF-only universes and `"etf_lp"` on KRX ETF-only `beta_audit` runs. Holdout execution mints per-subrun `forward.NewHoldoutUnlockToken` tokens guarded by `holdoutGuardIterator`, logs Row 2 (`HoldoutResultV2`: `PROVEN_VALID`, `REFUTED`, or `HOLDOUT_NOT_EVALUATED`) after canonical payload hashing and before final Ed25519 signature emission `[holdout_markets.go:resolveLiquidityPolicy]` `[provenance.go:buildUniverseAndCostModel]` `[holdout.go:newHoldoutGuardIterator]` `[holdout_result.go:signAndCloseHoldoutResult]` `[receipt_sign.go:signCanonicalReceipt]` `[unseen.go:evaluateAlphaP4AndFinalize]`.
- **Beta Audit Track**: Refuses `UnlockHoldout` (`ErrBetaAuditHoldoutForbidden`) and canonical logging, evaluates P1..P3 + benchmark/risk metrics (`BetaAuditMetrics`), and emits `AUDIT_PASS` or `AUDIT_FAIL` `[beta_audit.go:judgeBetaAudit]` `[beta_audit_metrics.go:computeBetaAuditP4]`.

## Side Effects

- Reads existing history (`forward.ReadTrialLog`) and appends at most one flock-serialized `TrialRecordV2` (Row 1) plus, on alpha holdout unlock, one `HoldoutResultV2` (Row 2) via `internal/forward` `[holdout_result.go:recordTrialRow1]` `[holdout_result.go:recordHoldoutResultV2]`.
- Invokes `FactIteratorFactory.Open` / `OpenHoldout` and `StrategyFactory` across base, P1 mutated, P3 stress, and P4 holdout runs without writing strategy or verdict outputs directly to disk `[judge.go:executeAndJudgeDev]` `[unseen.go:executeAndRecordHoldout]`.

## Verification

- `CGO_ENABLED=0 go build ./internal/court`
- `python3 scripts/check_go_comments.py internal/court/*.go`
- `golangci-lint run ./internal/court`
- `go test -count=1 -race ./internal/court -skip 'TestCourtCodeVersionIsTheDigestOfTheJudgingSource|TestCourtCodeVersionCoversEverySourceTheVerdictDependsOn'`
