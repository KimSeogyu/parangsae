# scripts

## Overview

Single-source-of-truth verification harness (`verify.sh`) used across local development and GitHub Actions CI to enforce Go formatting, static analysis, binary compilation, race-enabled test suites, fixed-point fuzzing, and TLC model checking of TLA+ specifications.

## Interface

- `./scripts/verify.sh [all|go|fmt|tla|fetch-tlc|heavy-fuzz|heavy-tlc]` — Entrypoint defaulting to `all` when invoked with no subcommand (`[verify.sh:${1:-all}]`, `[verify.sh:usage]`).
- `all` — Executes `cmd_go` followed by `cmd_tla` (`[verify.sh:all]`).
- `go` — Executes `cmd_go` (`cmd_fmt`, `go vet ./...`, temporary `go build` of `./cmd/...`, and `go test -count=1 -race ./...`) (`[verify.sh:go]`, `[verify.sh:cmd_go]`).
- `fmt` — Executes `cmd_fmt` (`gofmt -l .` formatting check) (`[verify.sh:fmt]`, `[verify.sh:cmd_fmt]`).
- `tla` — Executes `cmd_tla` (`cmd_fetch_tlc` followed by single-worker TLC checks on `spec/arch/ArchitecturePolicy.tla`, `specs/tla/ManifestWrite.tla`, and `specs/tla/execution/OrderLifecycle.tla`) (`[verify.sh:tla]`, `[verify.sh:cmd_tla]`).
- `fetch-tlc` — Executes `cmd_fetch_tlc` to verify or download `specs/tla/tla2tools.jar` (`v1.7.4`) (`[verify.sh:fetch-tlc]`, `[verify.sh:cmd_fetch_tlc]`).
- `heavy-fuzz` — Executes `cmd_heavy_fuzz` (`go test -fuzz=FuzzMulDivMatchesBigRat` on `./internal/fixed`) (`[verify.sh:heavy-fuzz]`, `[verify.sh:cmd_heavy_fuzz]`).
- `heavy-tlc` — Executes `cmd_heavy_tlc` (`cmd_fetch_tlc` followed by single-worker TLC checks on `OrderLifecycleTwoIntentSafety.cfg` and `SignalAggregation.cfg`) (`[verify.sh:heavy-tlc]`, `[verify.sh:cmd_heavy_tlc]`).
- `FUZZTIME` — Environment variable controlling `-fuzztime` in `cmd_heavy_fuzz` (default `60s`) (`[verify.sh:FUZZTIME]`, `[verify.sh:cmd_heavy_fuzz]`).

## Invariants

- Strict shell execution (`set -euo pipefail`) and deterministic repository-root working directory resolution with `CDPATH=` cleared (`[verify.sh:set -euo pipefail]`, `[verify.sh:ROOT]`).
- `specs/tla/tla2tools.jar` must match pinned `TLC_VERSION="v1.7.4"` and `TLC_SHA256="936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88"` before reuse and immediately after download; any mismatched local jar is deleted and re-downloaded (`[verify.sh:TLC_VERSION]`, `[verify.sh:TLC_SHA256]`, `[verify.sh:verify_sha256]`, `[verify.sh:cmd_fetch_tlc]`).
- `gofmt -l .` must return empty output; any unformatted Go file path is printed to stderr and fails `cmd_fmt` with status `1` (`[verify.sh:cmd_fmt]`).
- Go verification disables test caching (`-count=1`) and enforces the race detector (`-race`) across `./...` (`[verify.sh:cmd_go]`).
- Invalid subcommands print usage to stderr and exit with code `2` (`[verify.sh:usage]`).

## Side Effects

- Changes process working directory to repository root `$ROOT` (`[verify.sh:ROOT]`) and spawns subshells entering `specs/tla`, `specs/tla/execution`, and `specs/tla/signals` (`[verify.sh:cmd_tla]`, `[verify.sh:cmd_heavy_tlc]`).
- Downloads `tla2tools.jar` over HTTPS from GitHub Releases (`curl -fsSL -o "$TLC_JAR" -L "$TLC_URL"`), creates `specs/tla` if missing (`mkdir -p`), removes mismatched jars (`rm -f`), and validates SHA-256 via `sha256sum` or `shasum -a 256` (`[verify.sh:TLC_URL]`, `[verify.sh:cmd_fetch_tlc]`, `[verify.sh:verify_sha256]`).
- Allocates a temporary build output directory via `mktemp -d` for `go build -o "$tmp_dir/" ./cmd/...` and removes it on function return via `trap 'rm -rf "$tmp_dir"' RETURN` (`[verify.sh:cmd_go]`).
- Invokes `gofmt`, `go vet`, `go build`, `go test`, and `java -XX:+UseParallelGC` (`-Xmx512m` or `-Xmx2g`) `tlc2.TLC -workers 1 -cleanup` (`[verify.sh:cmd_fmt]`, `[verify.sh:cmd_go]`, `[verify.sh:cmd_heavy_fuzz]`, `[verify.sh:cmd_tla]`, `[verify.sh:cmd_heavy_tlc]`).

## Verification

- Run: `./scripts/verify.sh`
