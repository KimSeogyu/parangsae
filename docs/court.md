# Court and beta audit

`internal/court` (and `parangsae.RunCourt` / `parangsae court`) runs a strategy across adversarial perturbations and returns a verdict backed by a `SignedReceiptV2`. There are two tracks, because checking accounting correctness and proving statistical alpha beyond luck are different questions.

## Alpha court (`TrackAlpha`, the default)

| Verdict | Meaning | Holdout |
| --- | --- | --- |
| `PROVEN_VALID` | P1 to P4 passed, sealed holdout included | Opened once and recorded |
| `DEV_PASS` | P1 to P3 and dev P4 passed in a counted run | Still sealed |
| `UNCOUNTED_PASS` | The same dev checks passed in a scratch/unlogged run | Still sealed |
| `REFUTED` | At least one proposition failed; verdict names the counterexample | Sealed, or opened and failed |

### The four propositions

1. **P1, no lookahead.** Pass 1 records up to 32 `PrefixCheckpoints`. Pass 2 replays the dataset through `MutatingFactIterator` (mutating future bars, L1/L2 quotes and books, concrete `event.DisclosureDetail` payloads, corporate actions, series, FX rates, and funding rates after each cutoff) and asserts 0-ULP `PrefixRollingHash` invariance prior to the cutoff.
2. **P2, real fills and exact books.** All fills must occur on `VerifiedRaw` prices or valid books, O(1) double-entry `GLControl` conservation must hold with zero violations, and terminal marks on open positions must be `VerifiedRaw` and within calendar session freshness limits.
3. **P3, the edge survives.** Net excess over risk-free idle cash (`InitialCapital` converted to `ReportingCurrency` at $t_0$) must be strictly positive with at least one fill, and must remain positive under:
   - `FillDelayBars + 1` (one additional bar delay),
   - `CostStressMultiplier = 2` (doubled fees, slippage, and taxes),
   - O(1) removal of the largest non-`FX:` `UnderlyingCode` contributor (plus idle-cash opportunity cost).
4. **P4, not luck.** Preregistration SHA-256 in `research/prereg/`, asset-class trial count `M` (`CountByAssetClass`) from `research/prereg/trials.jsonl`, Lo (2002) HAC-adjusted `DSR >= 0.95` (`eval.ComputeHACDSR`), and single-shot pass of P1–P3 on the sealed holdout dataset.

### Where a verdict can count

Trial counts come from the repository's single append-only log, `research/prereg/trials.jsonl` (`schema_version` 1 legacy rows and `schema_version` 2 `TRIAL` / `HOLDOUT_RESULT` rows), verified against an embedded prefix checkpoint (`internal/forward/keys/trial_log_checkpoint.json`). Only runs whose `--prereg` resides under `<repo root>/research/prereg/` (where `<repo root>` declares `module github.com/KimSeogyu/parangsae`) can record canonical trials (`DEV_PASS` or `PROVEN_VALID`).

External modules using `parangsae.RunCourt`, or CLI runs using `--scratch-trial-log`, can reach at most `UNCOUNTED_PASS` and never mint a signed `PROVEN_VALID` receipt.

### Single-shot holdout sealing (`(AssetClass, DateRange)`)

`--unlock-holdout` with `--holdout-manifest` is refused if any prior unlock in `trials.jsonl`:

- has the same `hypothesis_id`, **or**
- has the same `prereg_sha256`, **or**
- has the same `holdout_manifest_sha256`, **or**
- belongs to the same `asset_class` with an overlapping `[holdout_start, holdout_end]` date range.

Additionally, `US_EQUITY` holdout unlocks are forbidden on `TrackAlpha` (`ErrUSEquityHoldoutForbidden`).

Before writing Row 1 (`HOLDOUT_UNLOCKED`), `court` inspects the dev and holdout manifests (`InspectManifest`), validates shared tradable instruments (or filing eligibility for `selects_by_filings` strategies), verifies the local Ed25519 signing key against the embedded keyring (`internal/forward/keys/court_pubkeys.json`), and refuses unfit streams before unlock. If an error occurs after Row 1 is recorded and leaves the holdout undecided, Row 2 records `HOLDOUT_NOT_EVALUATED` and the verdict reports `REFUTED`. Passing all holdout propositions records Row 2 (`PROVEN_VALID`) and emits an Ed25519-signed `SignedReceiptV2` binding `court_code_version`, `strategy_code_sha256`, and `asset_spec_code_sha256`.

### Fill size of KRX ETFs

For KRX ETF-only universes under `TrackBetaAudit`, `--liquidity-policy=auto` resolves to `etf_lp`, which assumes a liquidity provider fills any order size without bar-volume caps. Because `TrackAlpha` rejects `etf_lp` (`ErrAlphaLiquidityPolicy`), `auto` resolves to `volume_cap` on alpha runs (limiting bar fills to `--max-participation-bps`, default `1000` bps / 10%). Pass `--liquidity-policy=volume_cap` explicitly to enforce volume caps in beta audits too.

## Beta audit (`TrackBetaAudit`)

Index portfolios, risk parity, and allocation strategies earn market or factor beta rather than cash-beating alpha, so `TrackAlpha` normally refutes them on P3/P4. `TrackBetaAudit` verifies causality (P1), conservation/raw marks (P2), survival with at least one fill under `+1 bar` delay and `2x` costs (P3-Audit), and portfolio risk/benchmark statistics (`AUDIT_PASS` | `AUDIT_FAIL`).

| Proposition | Alpha court | Beta audit |
| --- | --- | --- |
| P1 no lookahead | Required | Same check |
| P2 real fills and exact books | Required | Same check |
| P3 | Positive excess return after delay, `2x` costs, and top-1 removal | At least one fill and positive final equity under delay and `2x` costs |
| P4 | Prereg, trial count `M`, HAC `DSR >= 0.95`, holdout | Reports `BetaAuditMetrics`; no DSR threshold |
| Holdout unlock | Once per `(AssetClass, DateRange)` | Refused (`ErrBetaAuditHoldoutForbidden`) |

`AUDIT_PASS` requires at least one fill across base, `+1 bar`, and `2x` cost runs; a zero-fill run always fails with `AUDIT_FAIL` and reports `ZeroFillReason`.
