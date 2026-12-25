# parangsae

`parangsae` (`github.com/KimSeogyu/parangsae`) is a Go 1.27 quantitative backtesting, epistemic verification, and multi-asset execution engine. It combines a unified bitemporal `Causal[T]` event-timeline kernel (`144 B` `timeline.Fact` across 25 `FactKind`s), pure-Go Parquet streaming datasets (`internal/storage/parquet`), `Int128` (`10^12`) fixed-point double-entry ledger accounting (`internal/ledger.GLControl`), a single deterministic core reducer (`internal/runtime.Step` / `Run`) with dual-protocol order FSMs (`170`-cell `OrderBookProtocol`, `228`-cell `OnChainCLOBProtocol`), built-in `Causal[T]` signal operators (`internal/signal`), a 2-track adversarial court (`TrackAlpha`: `PROVEN_VALID` | `DEV_PASS` | `UNCOUNTED_PASS` | `REFUTED`; `TrackBetaAudit`: `AUDIT_PASS` | `AUDIT_FAIL`) with Ed25519-signed receipts, a read-only KIS quote adapter (`internal/venue/kis`) and multi-source ingestors (`internal/ingest/*`) for `parangsae collect` / `import`, and a thin root public facade (`package parangsae`).

The previous Rust workspace is preserved at the `rust-archive` git tag, and the previous Python prototype is preserved at `python-legacy`. Do not port dead legacy code back into Go.

## Core Principles

1. **Two-Track Epistemic Truth (`internal/court`).**
   - **Alpha Court (`TrackAlpha`)**: Every strategy verdict is one of four states (`PROVEN_VALID`, `DEV_PASS`, `UNCOUNTED_PASS`, `REFUTED`) over four mechanical propositions; `DEV_PASS` means a dev-only run passed P1–P3 and the dev side of P4 (prereg, asset-class trial count, `DSR >= 0.95`) while the holdout stayed sealed and unevaluated, and it never satisfies a `PROVEN_VALID` gate; `UNCOUNTED_PASS` means the same gates passed in a run that the canonical trial log did not count (`--scratch-trial-log`), so it is evidence of nothing beyond reproduction:
     - **(P1) Causality / 0-ULP Prefix Invariance**: Two-pass streaming `MutatingFactIterator` over up to 32 `PrefixCheckpoints` comparing O(1) `PrefixRollingHash` before each cutoff across bars, L1/L2 books, concrete `event.DisclosureDetail` payloads, corporate actions, series, FX, and funding rates.
     - **(P2) Real Fills & 0-ULP Double-Entry Conservation**: `VerifiedRaw` fills, O(1) `GLControl` double-entry conservation (`ΣDebit == ΣCredit`, `|RoundingDust| <= 1 ULP` per currency), and calendar/session-fresh terminal position marks (`TerminalPositionMark.VerifiedRaw`).
     - **(P3) Edge Survival**: Positive reporting-currency excess over risk-free idle cash (`InitialCapital` converted at $t_0$) surviving `FillDelayBars + 1` bar delay, `2x` friction (`CostStressMultiplier = 2`), and O(1) removal of the largest non-`FX:` `UnderlyingCode` contributor.
     - **(P4) Preregistration, HAC-DSR & Sealed Holdout**: Frozen preregistration SHA-256 in `research/prereg/` + asset-class-scoped trial count `M` (`CountByAssetClass`) from `research/prereg/trials.jsonl` (`schema_version` 1 and 2; append-only, never cut or rewritten) + Lo (2002) HAC-adjusted `DSR >= 0.95` + single-shot `(AssetClass, HoldoutStart..HoldoutEnd)` sealed holdout pass (`US_EQUITY` holdout unlock is forbidden on `TrackAlpha`). A visibly unfit holdout stream is refused before unlock (still counting 1 trial); an undecided holdout error logs `HOLDOUT_NOT_EVALUATED`. Canonical `--unlock-holdout` emits an Ed25519-signed `SignedReceiptV2` binding `court_code_version`, `strategy_code_sha256`, and `asset_spec_code_sha256`. The alpha track refuses `etf_lp`.
   - **Portfolio / Beta Audit (`TrackBetaAudit`)**: Audits allocation/beta strategies (`AUDIT_PASS` | `AUDIT_FAIL`) over P1 causality, P2 conservation, P3-Audit survival (`+1 bar` delay and `2x` cost with at least one fill), and `RawAnnualSharpe`, `ExcessAnnualSharpe`, `CAGR`, `AnnualVol`, `TrackingError`, `InformationRatio`, `Beta`, `MaxDrawdown`, and `Turnover` without unlocking holdouts.
2. **Unified Bitemporal Kernel & Parquet Streaming.** Market bars, `TradeTick`, `QuoteL1`, `BookL2Snapshot`/`BookL2Delta`, `MarkIndex`, `FundingRate`, `FXRate`, `UniverseStatus`, `Series`, disclosures (`initial -> amendment -> result`), and 12 `CorpActionKind`s flow as immutable `144 B` `timeline.Fact(SourceEvent, SourceAvailable, LocalReceived, IngestSeq)` values gated by sealed `timeline.Causal[T]` and stored in partitioned pure-Go Parquet datasets (`internal/storage/parquet`, `manifest.json` `schema_version: 2`, bounded `.spill-*` external merge-sort, single-use `HoldoutUnlockToken` via `OpenHoldout`).
3. **Money Path Is `Int128` (`10^12`) Fixed-Point.** Core money-path packages (`internal/fixed`, `internal/timeline`, `internal/spec`, `internal/event`, `internal/ledger`, `internal/runtime`, `internal/forward`, `internal/storage/parquet`, `internal/secrets`, `internal/ingest`, `internal/venue/venuehttp`, `internal/venue/kis`, and `cmd`) forbid `float32`/`float64`, `complex*`, `unsafe`, and `reflect`. `FloatAllowed` (`spec/arch/policy.json`) is strictly isolated to `.` (root facade), `benchmarks`, `examples`, `internal/court`, `internal/eval`, `internal/report`, and `internal/signal`. `internal/ledger.GLControl` supports single- and multi-currency accounts, FX conversion, KRX equity/ETF, KRX short selling (with `LocateID`), and linear crypto perpetuals (`MarginCross`/`MarginIsolated`) under one 24-bucket Chart of Accounts.
4. **Trust Tiers, Dual-Scope Comments & Vetted Go Dependencies.**
   - Tier 0 (`internal/fixed`, `internal/timeline`, `internal/spec`) -> Tier 1 (`internal/ledger`, `internal/event`, `internal/signal`, `internal/runtime`) -> Tier 2 (`internal/forward`, `internal/eval`, `internal/court`, `internal/report`) -> Tier 3 (`internal/secrets`, `internal/storage/parquet`) -> Tier 4 (`internal/venue/venuehttp`, `internal/venue/kis`, `internal/ingest`) -> Tier 5 (`.`, `cmd`, `examples`, `benchmarks`, `internal/archcheck`).
   - `internal/**`, `cmd/**`, and all `*_test.go` files enforce strict `zero_comments` (except `^//go:(build|embed)(?:[ \t]|$)` directives). Scope B non-test `*.go` files (root `"."`, `examples/`, `benchmarks/`) allow GoDoc comments on package clauses and exported declarations only (no inline/body/unexported/detached comments).
   - External dependencies in `go.mod` must be pure Go (`CGO_ENABLED=0`, no `os/exec` or local `replace` directives), allowlisted per importer in `spec/arch/policy.json` (`github.com/parquet-go/parquet-go` isolated to `internal/storage/parquet`), and verified by `internal/archcheck`.
5. **Phased Live Execution & Read-Only PR 1b Boundary.** The same deterministic reducer (`internal/runtime.Step` / `Run`) drives `RunModeSimulatedBacktest` and `RunModeForensicReplay`. In Phase 1 (PR 1b), `internal/venue/kis` is read-only (`"market_net"` `QuoteClient` for `parangsae collect --kis`), and `parangsae live` is a stub rejecting execution pending Phase 2a (`internal/execution` `Realm` isolation, `WAL-First`, KIS/Binance live adapters, and Ed25519 `PROVEN_VALID` receipt verification without `--allow-unverified`).
6. **Credentials Stay Outside Git.** `internal/secrets` is the single owner of the `"env"` effect; load data/API keys and Ed25519 receipt signing keys from environment variables or `0600` files (`~/.config/parangsae/secrets.env` / `PARANGSAE_SECRETS_FILE`, `~/.config/parangsae/receipt_signing.key` / `PARANGSAE_SIGNING_KEY_FILE`). Never read, print, or commit secret files. Use `parangsae collect --check-creds` for non-secret presence diagnostics. Local datasets and caches belong under `./.parangsae_data/` (gitignored).

## Rule Enforcement

| Rule | Enforced By |
| --- | --- |
| Trust Tier DAG, `FloatAllowed`, `AllowedEffects`, `AllowedCapabilityCallers`, `NoClockWallModules`, `AllowedExtModules` | `spec/arch/policy.json` + `internal/archcheck` (`go/ast` + `go/types`) with planted-violation tests |
| Dual-scope comments & prod/test separation | `internal/archcheck` (`zero_comments`, `doc_comments_only`, `prod_no_testing`, `prod_no_fortest`) + `scripts/check_go_comments.py` |
| Production structure & complexity (`<= 300` LOC, `<= 32 KB`, func `<= 60L/40S`, cyclomatic `<= 15`, cognitive `<= 15`, nesting `<= 3`, params `<= 4`, results `<= 3`, zero `init()`, no `//nolint`) | `.golangci.yml` (golangci-lint v2) + `scripts/verify.sh` (`setup`, `filesize`, `lint`, `pre-commit`) + `.githooks/` (`core.hooksPath`) + `.agents/hooks.json` (`internal/ingest/opendart/cp949_table.go` exempted from LOC/size only) |
| Whole-program dead code & unused symbols | `golangci-lint` (`unused`, `unparam`, `ineffassign`, `wastedassign`) + `golang.org/x/tools/cmd/deadcode -test ./...` in `scripts/verify.sh` |
| Zero `os/exec` process effect & no `fs_write` bypass | `spec/arch/policy.json` + `internal/archcheck` (`effect_process`, `effect_fs_write`, `forbid_ext_dep`) |
| Sealed `Causal[T]` & holdout access gates | `fact_seal` (`internal/runtime`), `causal_combinator` (`internal/signal`), `holdout_mint` (`internal/court`), `holdout_read` (`internal/court`, `internal/forward`, `internal/storage/parquet`), `parquet_io` (`internal/storage/parquet`), `read_rpc_post` (`internal/venue/venuehttp`) |
| Exact `10^12` `Int128` arithmetic without overflow wrap | `math/bits` 128-bit arithmetic in `internal/fixed` + `FuzzInt128MulDivMatchesBigRat` & `FuzzInt128StringAndBinaryRoundTrip` |
| Double-entry conservation & margin invariants | O(1) `ΣDebit == ΣCredit` (`|RoundingDust| <= 1 ULP`) in `internal/ledger.GLControl` + `FuzzDoubleEntryConservation` & `FuzzTwoTierDoubleEntryConservation` |
| Append-only canonical trial log (`research/prereg/trials.jsonl`) | `v1`/`v2` `prev_sha256` chain + embedded `trial_log_checkpoint.json` in `internal/forward` + `trial-log` in `scripts/verify.sh` |
| Dual order lifecycle FSM invariants | `170`-cell `OrderBookProtocol` (`internal/runtime/testdata/transitions_orderbook.json`) & `228`-cell `OnChainCLOBProtocol` (`internal/runtime/testdata/transitions_onchain_clob.json`) |

## Required Verification Commands

Both local checks and GitHub Actions (`.github/workflows/ci.yml`, `.github/workflows/verify-heavy.yml`) use `scripts/verify.sh` as the single source of truth. Pinned, SHA-256-verified tools (`golangci-lint`, `deadcode`) auto-bootstrap under lock-safe versioned paths in `${PARANGSAE_TOOLS_DIR:-${XDG_CACHE_HOME:-$HOME/.cache}/parangsae-tools}` and are shared across clones and parallel worktrees:

```bash
./scripts/verify.sh            # runs go (hooks, trial-log, gofmt, vet, filesize, lint, deadcode, CGO_ENABLED=0 build, -race test)
./scripts/verify.sh setup      # bootstraps pinned tools and configures git core.hooksPath=.githooks
./scripts/verify.sh ensure-tools         # bootstraps pinned golangci-lint + deadcode and prints the golangci-lint directory
./scripts/verify.sh ensure-golangci-lint # bootstraps pinned golangci-lint and prints its path
./scripts/verify.sh go         # Go checks (incl. trial-log, filesize, golangci-lint, deadcode, CGO_ENABLED=0 build, -race test)
./scripts/verify.sh fmt        # gofmt -l check only
./scripts/verify.sh filesize   # File byte-size checks only (<= 32KB prod .go, <= 500KB other)
./scripts/verify.sh trial-log  # research/prereg/trials.jsonl still starts with every byte committed at HEAD and at the merge base with origin/main, and only the root go.mod declares module github.com/KimSeogyu/parangsae
./scripts/verify.sh lint       # golangci-lint config verify, golangci-lint run, deadcode
./scripts/verify.sh pre-commit # Staged file checks (size, comments, fmt, package lint) run by .githooks/pre-commit
./scripts/verify.sh heavy-fuzz # Go fuzzing of every Fuzz function in the module, FUZZTIME=60s per target
./scripts/verify.sh realdata   # R08 engine-vs-oracle, R09 receipt reproduction, R12 calendar and R13 tick/band audits on PARANGSAE_REALDATA_DIR (default ./.parangsae_data/realdata_20261224); a failure is named INPUT, RECEIPT or ENGINE
./scripts/verify.sh receipts <base>  # R10: court receipts of the etf_cta, etf_risk_parity and tender real workloads must match <base> (ignoring code versions, signature fields, and record_sha256)
./scripts/verify.sh bench [<base>]   # interleaved court wall-time medians at all CPUs and GOMAXPROCS=2, receipt determinism, and base/current speedup when <base> is given
```

Tracked Git hooks live in `.githooks/` (`pre-commit`, `pre-push`) and are activated automatically with relative `core.hooksPath=.githooks` by `./scripts/verify.sh setup`, `./scripts/verify.sh go`, and the Antigravity `SessionStart` hook in `.agents/hooks.json`, so new `git worktree add` checkouts inherit active hooks automatically. `scripts/check_go_comments.py` enforces dual-scope comment rules in both `pre-commit` and Antigravity `PostToolUse` (which also runs `golangci-lint fmt` for `gofmt -s` + `goimports` on both production and `*_test.go` files).

## Engineering & Delivery Discipline

- **DRY, YAGNI, KISS.** Implement only what the requirements ask for. Avoid speculative abstractions, excessive exception handling, and filler code.
- **Clean Breaks Only.** Leave zero backward-compatibility shims, deprecated aliases, or dead code. Fix root structural causes rather than patching symptoms.
- **No Implicit State.** Avoid hidden global state, silent fallbacks, or implicit side effects.
- **Minimal Surface Area.** Keep a single CLI (`cmd/parangsae`) and add subcommands only when strictly necessary. Keep GitHub Actions minimal with no duplicate `push` + `pull_request` runs on feature branches.
- **Definition of Done.** A task is complete only after the feature works end-to-end, local verification (`./scripts/verify.sh`) and CI pass, changes are merged to `main` (squash-merge per branch ruleset), and local `main` is synced.
