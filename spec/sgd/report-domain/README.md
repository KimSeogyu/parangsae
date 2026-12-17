# C1 report domain verification

`spec/sgd/report-domain/` uses a separate SGD SDK installation. It does not replace the SDK pin under `spec/sgd/`, which still verifies the collector and other generated contracts. `spec/sgd/report-domain/project.json` references `../report-custody/ReportCustody.tla` and `../report-custody/ReportCustody.cfg`, binds the `report` operation (`StartReport`, `ReportSucceeded`, `ReportFailed`) on the `writer` port, and retains `BatchEvidence` (`resident`) in the generated Rust owner under `spec/sgd/generated/c1-report-domain/`.

`spec/sgd/report-domain/package.json` pins the SDK tarball to release `v0.3.0-alpha.2`, and `spec/sgd/report-domain/package-lock.json` records its integrity hash. Install dependencies with `npm --prefix spec/sgd/report-domain ci`. The Rust backend requires Rust 1.92.0 and its matching `rustfmt`. Install and select that toolchain before running verification:

```sh
rustup toolchain install 1.92.0 --profile minimal --component rustfmt
export RUSTUP_TOOLCHAIN=1.92.0
```

Set `SGD_LEAN_BINARY` to an absolute path to Lean 4.35.0. Place the pinned TLC 1.7.4 JAR at `specs/tla/tla2tools.jar`, or pass its path relative to the repository root with `--jar`:

```sh
npm --prefix spec/sgd/report-domain run verify -- --jar specs/tla/tla2tools.jar
```

The `verify` script runs controlled TLC and Lean checks and compares all managed outputs with the tracked files in `spec/sgd/generated/c1-report-domain/`. It does not modify tracked files. `.github/workflows/report-domain.yml` runs this check in CI on push and pull request events. To regenerate after reviewing a model change, run `npm --prefix spec/sgd/report-domain run update` and then run `verify`.

The Lean and TLC proof covers the finite `ReportCustody` model and an abstract payload token. The Rust output check compares specific emitted source structures against that model. It does not prove native Rust execution, filesystem effects, crash durability, or unchanged payload contents under interior mutation. `crates/backtest/tests/c1_cli_custody.rs` checks batch and report failure behavior separately.
