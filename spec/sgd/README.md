# Fact write pilot

This pilot compiles the v6 `partition.json` composition into the collector closed partition data fold. The referenced v5 `fact-write.json` binds `FactWriteEnvelope.tla` to Rust `Fact` equality and preserves excluded metadata and normalized raw fields in provenance. `PartitionMergeControl.tla` governs each `Insert`, `Same`, and `Clash` observation, close choice, and single-use consumption. `PartitionFamilies.tla` supplies literal key, symbol, timestamp, calendar, and dataset metadata. `ManifestWrite.tla` remains the abstract payload contract.

The generated fold owns row comparison, key grouping, observation counts, complete conflicts, and whole-trial refusal. Its `Write`, `Noop`, and `Refused` reports are unbound data. The application chooses physical paths, loads Parquet files, writes accepted rows, and appends conflict logs. This stage does not establish loaded-resource or writer authority.

## Install and verify

Install Node.js 22 or later, Cargo with `rustfmt`, and Java. CI runs Java 21 and Node.js 24. The pinned source SDK prepares its JavaScript files during installation and builds its locked Rust source analyzer on the first whole-row check. Keep npm lifecycle scripts enabled. Installation changes no agent setup or global configuration.

Run these commands from the repository root:

```sh
npm --prefix spec/sgd ci
npm --prefix spec/sgd run fetch-tlc
npm --prefix spec/sgd run verify
# Resolve a relative explicit JAR path from the repository root.
npm --prefix spec/sgd run verify -- --jar specs/tla/tla2tools.jar
```

`spec/sgd/package.json` pins `specification-guided-development` to a full Git commit SHA. `spec/sgd/package-lock.json` pins the resolved dependency tree. Installation uses that Git commit and its `prepare` script. The TLC downloader accepts only official release 1.7.4 and verifies the SDK JAR checksum before publishing `specs/tla/tla2tools.jar`. An existing JAR with a different checksum fails the command instead of being overwritten.

The `verify` script in `spec/sgd/verify.mjs` runs controlled TLC builds, the finite input oracle, supported symbolic orbit checks, native source analysis, row-copy binding, literal family metadata admission, complete row and control composition checks, and code generation checks. It verifies `partition.json`, `manifest-write.json`, `crates/risk/spec/c1/project.json`, and `spec/sgd/report-custody/project.json` with `build --check`. It runs `crates/risk/spec/c1-adapter/verify.py` and `crates/risk/spec/evidence-lifecycle/verify.py` into a temporary directory under `.runtime/`. It checks the abstract-to-concrete erasure with `refine --check` against `spec/sgd/fact-erasure.json`. It then type-checks both generated TypeScript targets with `--noEmit` using the SDK's exact TypeScript 7.0.2 compiler.

Verification does not rewrite tracked generated files. It creates disposable analyzer and TLC work plus a fresh Pele view at `.runtime/sgd-view/index.html`. That view contains the finite witnesses and supported symbolic relations for the abstract payload, complete-row, and finite partition-control models. Yellow dashed cards list numbered self-transition observations as annotations, not extra model states. The checked erasure lives separately in `spec/sgd/generated/fact-erasure/refinement.json`. A visual link alone is not a refinement proof.

## Change a contract

After changing a supported model or source contract, regenerate outputs explicitly from the repository root:

```sh
npm --prefix spec/sgd run update
npm --prefix spec/sgd run verify
cargo fmt --all -- --check
cargo clippy --workspace --all-targets -- -D warnings
cargo test --workspace
```

Review source, model, binding, generated native code, and receipt changes together. Each generated directory contains a `.sgd-generated.json` ownership inventory:

| Output | Contract |
| --- | --- |
| `spec/sgd/generated/fact-write` | Closed unbound partition fold, Rust `Fact` binding, and complete row and control evidence |
| `spec/sgd/generated/fact-write/models/row` and `models/control` | Controlled model evidence compiled inside the owned v6 output |
| `spec/sgd/generated/manifest-write` | Original per-key payload model |
| `spec/sgd/generated/fact-erasure` | Enabled-input, action, and complete projected successor erasure |
| `spec/sgd/generated/c1-control` | Generated C1 opportunity control crate checked by `verify` |
| `spec/sgd/generated/c1-report-custody` | Generated C1 report custody crate checked by `verify` |
| `.runtime/sgd-view` | Disposable offline Pele rendering at the repository root |

To upgrade the SDK, update the Git commit in `spec/sgd/package.json`, refresh `spec/sgd/package-lock.json`, install into a clean `node_modules` directory, and run `verify` first. A viewer-only upgrade preserves every tracked generated file. When an intentional compiler change requires regeneration, run `update` separately, review every generated diff, and run `verify` again. To roll back, restore the prior SDK commit, lockfile, and generated files together, then run `npm --prefix spec/sgd ci` and `npm --prefix spec/sgd run verify`.

## Required CI verification

The required `spec-arch` job in `.github/workflows/ci.yml` runs pilot verification after downloading the checksum-pinned TLC 1.7.4 JAR. It uses Node.js 24, Java 21, and stable Rust with `rustfmt`:

```yaml
- uses: actions/setup-node@v4
  with:
    node-version: '24'
    cache: npm
    cache-dependency-path: spec/sgd/package-lock.json
- name: Install pinned specification compiler
  run: npm --prefix spec/sgd ci
- name: Verify generated Fact sources, models, and erasure
  run: npm --prefix spec/sgd run verify -- --jar specs/tla/tla2tools.jar
```

The user approved this required check on 2026-10-24 under root `AGENTS.md`. The workflow keeps the `spec-arch` and `gate` job names and dependencies without changing branch protection. The read-only verification command rejects source drift, model drift, and stale generated files without running `update`. Changes to `spec/arch/*.tla` and `xtask/**` still require Ops and Release review.

## Local verification record

### Earlier v5 trials

Workspace tests passed after direct source-action integration. Collector temporary-Parquet and Gherkin tests preserved first rows, raw schema, receipt time, all conflict observations, unchanged counts, and whole-partition rollback. `cargo fmt --all -- --check`, `cargo clippy --workspace --all-targets -- -D warnings`, and `ArchitecturePolicy` checks passed. Existing `parangsae-core` Kani proof checks passed, though they do not prove generated row ownership.

Independent review found no behavior regression. The architecture change added the pure generated crate and its collector dependency without adding effects, capabilities, or writer grants. Integration preserved archive identity, coverage-before-write, legacy scope, and empty funding-date contracts from prior Kline and coverage PRs.

On 2026-10-24, the pinned Git dependency installed with its `prepare` script, and a second `npm ci` passed with an empty local npm cache and SSH disabled. The installed SDK completed `update` and `verify`. Verification rejected a modified generated abstract owner with `TLC104`, then passed after restoration and preserved every managed file. Pele rendered all four model views. That earlier trial used macOS arm64, Node.js 26.0.0, npm 11.12.1, and Java 17.0.9 before CI activation on Node.js 24 and Java 21.

A later maintenance trial upgraded the SDK to a viewer-fix revision and ran default `verify` without `update`. Every tracked generated file kept its exact bytes, including native code, source-binding plans, build receipts, and erasure evidence. The freshly rendered viewer kept all four input models, placed `Same` and repeated `Clash` observations in measured annotation cards, and kept intrinsic SVG dimensions without width clamping. The pinned SDK revision passed [its Linux SDK workflow](https://github.com/KimSeogyu/specification-guided-development/actions/runs/40022244563).

The initial verification entry point needed one TypeScript 7 fix because package exports do not expose `typescript/bin/tsc`. `spec/sgd/verify.mjs` now resolves `typescript/package.json` and runs its declared `bin.tsc` path. A diagnostic check confirmed that child failures written only to stdout are retained in error output.

### Closed-fold migration

The pinned v6 SDK completed `update` and read-only `verify` against this repository. The check covered the complete row source binding, finite controller, literal family metadata, composition, payload erasure, generated TypeScript 7.0.2, and fresh Pele output.

`cargo clippy --workspace --all-targets -- -D warnings`, `cargo fmt --all -- --check`, and `cargo test --workspace` passed after the migration and count-preflight fix. That run included collector Parquet integration tests, the baseline-group Gherkin scenario, complete-row property checks, repeated conflict observations, schema equivalence, first receipt preservation, and conflict-log error behavior. `cargo xtask spec validate --jar specs/tla/tla2tools.jar`, `cargo xtask spec generate --check`, and `cargo xtask spec enforce` also passed.

The symbol and UTC-day baseline regression tests also ran against the prior collector, core types, and generated row code in an isolated three-package workspace with a fresh Cargo target directory. Both tests failed on the old key-only fold because it accepted a mismatched row and returned one insertion. Both tests pass with the generated closed fold, which refuses mismatched groups and leaves target Parquet bytes unchanged with zero conflict-log writes.

Independent source review confirmed that `ObjectManifest`, `ManifestLog`, Parquet codecs, and conflict-log formatting remained unchanged. Count conversion and checked cross-day addition finish before any writer or log effect. After merging collector fixes, SDK regeneration refreshed source inventories and receipts without changing generated Rust or TypeScript code.

## Guarantee boundary

The v5 source binding covers inventoried production Rust libraries and audited local type dependencies. It checks native equality, complete owned row identities, permitted transition entry, and paired payload and provenance copying. Unsupported source or model constructs fail the check. Generated rows are prepared before committing their symbolic transition.

The erasure check covers the supported equality and copy programs built in that invocation. Build receipts record source and tool provenance separately. This check does not prove arbitrary TLA+, all Cargo targets or feature flags, every writer path, partition commit effects, persistent identity, storage atomicity, or crash recovery.

The v6 generator checks complete row roles and finite control laws. It emits the signed key fold, grouping checks, checked counts, retained conflict pairs, close step, and consuming report. Native collection behavior still requires native tests because the finite controller alone does not prove arbitrary maps, batch lengths, counters, or ordering. Parquet paths, loaded baselines, writes, and conflict-log effects remain ordinary application code tested by workspace, Cucumber, architecture, TLC, and Kani checks.

## Closed-fold behavior changes

All four production `Fact` families use generated sealed projections. The storage wrapper no longer supplies day or lookup-key callbacks, and it no longer reimplements row-action classification or partition folding. Its remaining key-text and payload callbacks format conflict logs only. Cross-partition count addition and conflict-count conversion fail on `u64` overflow before that partition runs writer or conflict-log effects.

The fold refuses supplied baseline and incoming rows that disagree on exact symbol or nonnegative UTC-microsecond day index before returning a report. This adds refusal for a malformed loaded baseline that the prior key-only fold merged. The check compares supplied rows with each other. It does not authenticate a file path, dataset selection, baseline source, or writer. Dataset names in literal metadata describe the admitted family vocabulary without changing the public storage API dataset argument.

A `Noop` report retains the exact original baseline order and duplicate rows. The prior private helper returned a normalized last-wins `Vec` even without an insertion, though physical `Noop` already left Parquet unchanged. A `Write` report materializes the last complete baseline row for each key in signed key order. A `Refused` trial retains the original baseline, every complete conflict pair including repeated state stutters, the complete `Same` count, and zero insertions.

Only `Write` reports reach the Parquet writer. `Noop` returns counts without writing. `Refused` appends conflicts in encounter order without rewriting the partition. A conflict-log write failure returns an error immediately. Earlier log lines may already exist on disk because logging is not atomic, and no cross-day or multi-file atomicity guarantee exists.
