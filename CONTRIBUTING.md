# Contributing to parangsae

Thank you for contributing to `parangsae`. Every change is held to strict static analysis, architectural isolation, and fixed-point double-entry accounting.

## 1. Local Setup & Canonical Verification

Bootstrap pinned verification tools (`golangci-lint`, `deadcode`) and activate tracked Git hooks (`.githooks/`):

```bash
./scripts/verify.sh setup
```

Before opening a pull request, run the full verification suite:

```bash
./scripts/verify.sh
```

This runs `./scripts/verify.sh go`: `trial-log` append-only check, `gofmt`, `go vet`, file-size limits, `golangci-lint`, `deadcode -test ./...`, `CGO_ENABLED=0` CLI build, and `go test -count=1 -race ./...` (including `internal/archcheck` static policy checks and 170/228-cell order-lifecycle FSM parity tests).

## 2. Dual-Scope Comment Policy

Enforced automatically by `scripts/check_go_comments.py` (pre-commit hook) and `internal/archcheck`:

- **Scope A (`internal/**`, `cmd/**`, and ALL `*_test.go` files)**: **Zero comments** allowed, except `^//go:(build|embed)(?:[ \t]|$)` directives.
- **Scope B (Root facade `*.go`, `examples/`, `benchmarks/` non-test `*.go`)**:
  - **Allowed**: Package doc comments (`package ...`) and Go doc comments immediately preceding exported declarations (`func`, `type`, `const`, `var`, exported struct fields, exported interface methods) for `pkg.go.dev`.
  - **Forbidden**: Inline/trailing comments, comments inside function/method bodies, comments on unexported declarations, and detached standalone comments.

## 3. Architecture, `no_float`, and Complexity Rules

- **Architecture Policy ([`spec/arch/policy.json`](./spec/arch/policy.json))**:
  - Every package must belong to a registered module in `modules` and respect the acyclic `allowed_dependencies` Trust Tier DAG.
  - `os/exec` (`"process"` effect) is forbidden across all modules.
  - `"env"` (`os.Getenv`, `os.TempDir`, `os.UserHomeDir`, etc.) is owned exclusively by `internal/secrets`.
  - `float32`, `float64`, `complex*`, and `unsafe` are forbidden outside `float_allowed` (`.` root facade, `benchmarks`, `examples`, `internal/court`, `internal/eval`, `internal/report`, `internal/signal`); `reflect` is forbidden in all first-party production code.
  - `timeline.SealFact` is restricted to `internal/runtime` (`fact_seal`), `timeline.SealDerived` to `internal/signal` (`causal_combinator`), `forward.NewHoldoutUnlockToken` to `internal/court` (`holdout_mint`), and `OpenHoldout` / `HoldoutUnlockToken` to `internal/court`, `internal/forward`, and `internal/storage/parquet` (`holdout_read`).
  - External dependencies must be pure Go (`CGO_ENABLED=0`) and allowlisted per module in `allowed_ext_modules` / `allowed_ext_importers` (`github.com/parquet-go/parquet-go` is isolated to `internal/storage/parquet`).
- **File & Function Ceilings ([`.golangci.yml`](./.golangci.yml))**:
  - Production `.go` files: `<= 300` LOC (excluding comments/blanks) and `<= 32,768` bytes.
  - Functions: `<= 60` lines, `<= 40` statements, cyclomatic complexity `<= 15`, cognitive complexity `<= 15`, control nesting `<= 3`, `<= 4` parameters, `<= 3` results, zero `init()` functions, zero `//nolint` directives.
  - Zero dead/unreachable code (`deadcode -test ./...`).

## 4. Append-Only Canonical Trial Log (`research/prereg/trials.jsonl`)

`research/prereg/trials.jsonl` is an append-only, `prev_sha256` hash-chained ledger of counted strategy trials (`schema_version` 1 and 2) guarded by an embedded checkpoint prefix (`internal/forward/keys/trial_log_checkpoint.json`).

- **Never** edit, reorder, or truncate existing rows in `research/prereg/trials.jsonl`.
- All unit tests, integration tests, benchmarks, and reproductions **must** use `t.TempDir()` or `--scratch-trial-log` (verified by `./scripts/verify.sh trial-log`).

## 5. Pull Request Checklist

- [ ] `./scripts/verify.sh` passes locally (zero warnings/deadcode/comment violations).
- [ ] New root facade symbols have clean `pkg.go.dev` doc comments and zero body/inline comments.
- [ ] No `research/prereg/trials.jsonl` rows were modified, and no secrets or credentials were committed.
- [ ] Tests run with `-race` and cover deterministic `Int128` double-entry conservation / P1 causality where applicable.
