# parangsae

`parangsae` is a Go 1.27 stdlib-only modular monolith for systematic event-driven and multi-sleeve trading. It combines a unified bitemporal event-timeline kernel, a 4-proposition adversarial refutation court (`PROVEN_VALID` | `DEV_PASS` | `UNCOUNTED_PASS` | `REFUTED`), pure `10^8` fixed-point accounting, Korean exchange-executable disclosure strategies (OpenDART + KIS OpenAPI + Naver `fchart`), and the frozen 2026-12-19 forward-paper sleeves.

The previous Rust workspace is preserved at the `rust-archive` git tag, and the previous Python prototype is preserved at `python-legacy`. Do not port dead Binance legacy code back into Go.

## Core Principles

1. **Four-Proposition Epistemic Truth.** Every strategy verdict is one of four states (`PROVEN_VALID`, `DEV_PASS`, `UNCOUNTED_PASS`, `REFUTED`) over four mechanical propositions; `DEV_PASS` means a dev-only run passed P1-P3 and the dev side of P4 (prereg, trial count, `DSR >= 0.95`) while the holdout stayed sealed and unevaluated, and it never satisfies the live `PROVEN_VALID` receipt gate; `UNCOUNTED_PASS` means the same gates passed in a run that the canonical trial log did not count (`--scratch-trial-log`), so it is evidence of nothing beyond reproduction: (P1) Causality / 0-tick future-mutation prefix invariance, (P2) Real fills & 0-tick `math/big.Rat` ledger conservation on verified raw prices, with every open position's terminal mark at most `engine.MaxMissingBarSessions` market sessions old, (P3) Real excess return over risk-free idle-cash parking surviving `+1 bar` delay, `2x` friction, and dropping the top-1 contributor (the larger of the best single trade episode and the best symbol-aggregated net PnL, plus the idle-cash interest that amount could have earned from its entry date to the end of the run), and (P4) Frozen preregistration SHA-256 + trial count `M` from the repository's one hash-chained log, `research/prereg/trials.jsonl` (a prereg outside `research/prereg` is refused; rows are append-only, never cut or rewritten) + sealed single-shot Holdout pass.
2. **Unified Bitemporal Kernel.** Market bars, disclosures (`initial -> amendment -> result`), and corporate actions flow as immutable `timeline.Fact(EventTs, AvailableTs, Seq)` values gated by sealed `timeline.Causal[T]`.
3. **Money Path Is Integer Fixed-Point.** `internal/fixed`, `internal/timeline`, `internal/instrument`, `internal/pit`, `internal/event`, `internal/ledger`, `internal/execution`, `internal/engine`, `internal/forward`, `internal/secrets`, `internal/ingest`, `internal/broker`, and `cmd` forbid `float32`/`float64` and `unsafe`. `FloatAllowed` is strictly isolated to `internal/court`, `internal/eval`, and `internal/sleeves`.
4. **Go stdlib-only & Zero Comments.** `go.mod` carries zero external dependencies (OpenDART CP949 decoding uses a built-in table with zero `os/exec`). All `.go` files carry zero comments (except `//go:` directives), enforced by `internal/archcheck`.
5. **Flag-Gated Live Execution.** The same engine and ledger drive `backtest`, `paper`, and `live` modes. Default mode is `paper`. Live dispatch requires `--mode=live --confirm-live --max-order-krw --max-daily-loss-krw`, a verified `PROVEN_VALID` receipt (or explicit `--allow-unverified`), WAL idempotency (`OrderLifecycle.tla`), and passing startup broker account reconciliation. `--mode=sim` sends no order: it reads KIS quotes through a client without order methods or an account number, and keeps orders, fills, cash and positions in a local simulated account.
6. **Credentials Stay Outside Git.** `internal/secrets` is the single owner of the `"env"` effect; load OpenDART and KIS OpenAPI keys from environment variables or `~/.config/parangsae/secrets.env` (`chmod 600`, overridable via `PARANGSAE_SECRETS_FILE`). Never read, print, or commit secret files. Use `parangsae collect --check-creds` for non-secret presence diagnostics.

## Rule Enforcement

| Rule | Enforced By |
| --- | --- |
| Architecture DAG, `FloatAllowed`, `AllowedEffects`, `AllowedCapabilityCallers` | `spec/arch/ArchitecturePolicy.tla` (checked by TLC) + `internal/archcheck` (`go/ast` + `go/types`) with planted-violation tests |
| Zero comments in `.go` files & prod/test separation | `internal/archcheck` (`zero_comments`, `prod_no_testing`, `prod_no_fortest`) |
| Production structure & complexity (`<= 300` LOC, `<= 32 KB`, func `<= 60L/40S`, cyclomatic `<= 15`, cognitive `<= 15`, nesting `<= 3`, params `<= 4`, results `<= 3`, zero `init()`, no `//nolint`) | `.golangci.yml` (golangci-lint v2) + `scripts/verify.sh` (`setup`, `filesize`, `lint`, `pre-commit`) + `.githooks/` (`core.hooksPath`) + `.agents/hooks.json` (`internal/ingest/opendart/cp949_table.go` exempted from LOC/size only) |
| Whole-program dead code & unused symbols | `golangci-lint` (`unused`, `unparam`, `ineffassign`, `wastedassign`) + `golang.org/x/tools/cmd/deadcode -test ./...` in `scripts/verify.sh` |
| Zero `os/exec` process effect | `ArchitecturePolicy.tla` (`~(\E m: <<m, "process">> \in AllowedEffects)`) + `internal/archcheck` |
| Sealed `Causal[T]` lookahead barrier | Unexported fields + runtime seal check in `internal/timeline` + `causal_sealed` AST rule in `internal/archcheck` |
| Exact `10^8` fixed-point arithmetic without overflow wrap | `math/bits` 128-bit checked math in `internal/fixed` + `math/big.Rat` oracle & `testing.F` fuzzing |
| Accounting conservation & atomic rollback | `ledger.VerifyConservation` (`math/big.Int`) on every engine step |
| Append-only canonical trial log (`research/prereg/trials.jsonl`) | `prev_sha256` chain in `internal/forward` (edits, reorders) + `trial-log` in `scripts/verify.sh` (cut, rewritten or unreadable rows vs HEAD and the merge base with `origin/main`; only the root `go.mod` may declare `module github.com/KimSeogyu/parangsae`; `go test` must leave the file unchanged) |
| Order lifecycle & manifest invariants | `specs/tla/execution/OrderLifecycle.tla` & `specs/tla/ManifestWrite.tla` checked by TLC |

## Required Verification Commands

Both local checks and GitHub Actions (`.github/workflows/ci.yml`, `.github/workflows/verify-heavy.yml`) use `scripts/verify.sh` as the single source of truth. Pinned, SHA-256-verified tools (`golangci-lint`, `deadcode`, `tla2tools.jar`) auto-bootstrap under lock-safe versioned paths in `${PARANGSAE_TOOLS_DIR:-${XDG_CACHE_HOME:-$HOME/.cache}/parangsae-tools}` and are shared across clones and parallel worktrees:

```bash
./scripts/verify.sh            # runs go (hooks, trial-log, gofmt, vet, filesize, lint, deadcode, build, -race test) + tla (ArchitecturePolicy, ManifestWrite, OrderLifecycle)
./scripts/verify.sh setup      # bootstraps pinned tools and configures git core.hooksPath=.githooks
./scripts/verify.sh ensure-tools         # bootstraps pinned golangci-lint + deadcode and prints the golangci-lint directory
./scripts/verify.sh ensure-golangci-lint # bootstraps pinned golangci-lint and prints its path
./scripts/verify.sh go         # Go checks only (incl. trial-log, filesize, golangci-lint, deadcode)
./scripts/verify.sh fmt        # gofmt -l check only
./scripts/verify.sh filesize   # File byte-size checks only (<= 32KB prod .go, <= 500KB other)
./scripts/verify.sh trial-log  # research/prereg/trials.jsonl still starts with every byte committed at HEAD and at the merge base with origin/main, and only the root go.mod declares module github.com/KimSeogyu/parangsae
./scripts/verify.sh lint       # golangci-lint config verify, golangci-lint run, deadcode
./scripts/verify.sh pre-commit # Staged file checks (size, zero_comments, fmt, package lint) run by .githooks/pre-commit
./scripts/verify.sh tla        # TLC checks only (auto-fetches verified tla2tools.jar v1.7.4 if missing)
./scripts/verify.sh fetch-tlc  # verifies or downloads the pinned tla2tools.jar v1.7.4 only
./scripts/verify.sh heavy-fuzz # Go fuzzing of all 7 FUZZ_TARGETS (fixed-point big.Rat oracle, tender/buyback parsers, fchart XML, OpenDART XML text, secrets env, stream decoder), FUZZTIME=60s per target
./scripts/verify.sh heavy-tlc  # OrderLifecycleTwoIntentSafety + SignalAggregation
./scripts/verify.sh realdata   # R08 engine-vs-oracle, R09 receipt reproduction, R12 calendar and R13 tick/band audits on PARANGSAE_REALDATA_DIR (default ./data/real_run)
./scripts/verify.sh receipts <base>  # R10: court receipts of the etf_cta, etf_risk_parity and tender real workloads must be byte-identical to <base> (git ref or binary)
./scripts/verify.sh bench [<base>]   # interleaved court wall-time medians at all CPUs and GOMAXPROCS=2, receipt determinism, and base/current speedup when <base> is given
```

Tracked Git hooks live in `.githooks/` (`pre-commit`, `pre-push`) and are activated automatically with relative `core.hooksPath=.githooks` by `./scripts/verify.sh setup`, `./scripts/verify.sh go`, and the Antigravity `SessionStart` hook in `.agents/hooks.json`, so new `git worktree add` checkouts inherit active hooks automatically. `scripts/check_go_comments.py` enforces `zero_comments` instantly in both `pre-commit` and Antigravity `PostToolUse` (which also runs `golangci-lint fmt` for `gofmt -s` + `goimports` on both production and `*_test.go` files).

## Engineering & Delivery Discipline

- **DRY, YAGNI, KISS.** Implement only what the requirements ask for. Avoid speculative abstractions, excessive exception handling, and filler code.
- **Clean Breaks Only.** Leave zero backward-compatibility shims, deprecated aliases, or dead code. Fix root structural causes rather than patching symptoms.
- **No Implicit State.** Avoid hidden global state, silent fallbacks, or implicit side effects.
- **Minimal Surface Area.** Keep a single CLI (`cmd/parangsae`) and add subcommands only when strictly necessary. Keep GitHub Actions minimal: no duplicate `push` + `pull_request` runs on feature branches, and path-gate slow checks (`tla.yml`).
- **Definition of Done.** A task is complete only after the feature works end-to-end, local verification (`./scripts/verify.sh`) and CI pass, changes are merged to `main` (squash-merge per branch ruleset), and local `main` is synced.
