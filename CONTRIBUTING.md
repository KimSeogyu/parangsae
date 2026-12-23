# Contributing to parangsae

Thank you for contributing to `parangsae`. Every change is held to strict static analysis, architectural isolation, fixed-point accounting, and formal verification invariants.

## 1. Local Setup & Canonical Verification

Bootstrap pinned verification tools (`golangci-lint`, `deadcode`, `tla2tools.jar`) and activate tracked Git hooks (`.githooks/`):

```bash
./scripts/verify.sh setup
```

Before opening a pull request, run the full verification suite:

```bash
./scripts/verify.sh
```

This runs:
- `./scripts/verify.sh go`: `trial-log` append-only check, `gofmt`, `go vet`, file-size limits, `golangci-lint`, `deadcode -test ./...`, isolated CLI build, and `go test -count=1 -race ./...`.
- `./scripts/verify.sh tla`: TLC model checking for `spec/arch/ArchitecturePolicy.tla`, `specs/tla/ManifestWrite.tla`, `specs/tla/execution/OrderLifecycle.tla`, and `specs/tla/ledger/MultiCurrencyPerp.tla`.

## 2. Dual-Scope Comment Policy

Enforced automatically by `scripts/check_go_comments.py` (pre-commit hook) and `internal/archcheck`:

- **Scope A (`internal/**`, `cmd/**`, and ALL `*_test.go` files)**: **Zero comments** allowed, except `//go:` compiler/embed/build directives (`//go:build`, `//go:embed`).
- **Scope B (Public SDK & repo packages: `fixed/`, `timeline/`, `instrument/`, `strategy/`, `data/`, `engine/`, `court/`, `report/`, `broker/`, `examples/`, `benchmarks/`)**:
  - **Allowed**: Package doc comments (`package ...`) and Go doc comments immediately preceding exported declarations (`func`, `type`, `const`, `var`, exported struct fields, exported interface methods) for `pkg.go.dev`.
  - **Forbidden**: Inline/trailing comments, comments inside function/method bodies, comments on unexported declarations, and detached standalone comments.

## 3. Architecture, `no_float`, and Complexity Rules

- **Architecture Policy ([`spec/arch/ArchitecturePolicy.tla`](./spec/arch/ArchitecturePolicy.tla))**:
  - Every package must belong to a registered module in `Modules` and respect the acyclic `AllowedDependencies` DAG.
  - `os/exec` (`"process"` effect) is forbidden across all modules.
  - `"env"` (`os.Getenv`, `os.TempDir`, `os.UserHomeDir`, etc.) is owned exclusively by `internal/secrets`.
  - `float32`, `float64`, `complex*`, and `unsafe` are forbidden outside `FloatAllowed` (`internal/court`, `internal/eval`, `internal/sleeves`, `strategy`, `court`, `report`, `examples`, `benchmarks`).
  - `timeline.Causal[T]` may only be constructed in `internal/timeline` (`causal_sealed`).
- **File & Function Ceilings ([`.golangci.yml`](./.golangci.yml))**:
  - Production `.go` files: `<= 300` LOC (excluding comments/blanks) and `<= 32,768` bytes.
  - Functions: `<= 60` lines, `<= 40` statements, cyclomatic complexity `<= 15`, cognitive complexity `<= 15`, control nesting `<= 3`, `<= 4` parameters, `<= 3` results, zero `init()` functions, zero `//nolint` directives.
  - Zero dead/unreachable code (`deadcode -test ./...`).

## 4. Append-Only Canonical Trial Log (`research/prereg/trials.jsonl`)

`research/prereg/trials.jsonl` is an append-only, `prev_sha256` hash-chained ledger of counted strategy trials.

- **Never** edit, reorder, or truncate existing rows in `research/prereg/trials.jsonl`.
- All unit tests, integration tests, benchmarks, and reproductions **must** use `t.TempDir()` or `--scratch-trial-log` (verified by `./scripts/verify.sh trial-log`).

## 5. Pull Request Checklist

- [ ] `./scripts/verify.sh` passes locally (`go` + `tla`, zero warnings/deadcode/comment violations).
- [ ] New public SDK symbols have clean `pkg.go.dev` doc comments and zero body/inline comments.
- [ ] No `research/prereg/trials.jsonl` rows were modified, and no secrets or credentials were committed.
- [ ] Tests run with `-race` and cover deterministic fixed-point conservation / P1 causality where applicable.
