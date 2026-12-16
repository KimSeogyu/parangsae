# Architecture policy xtask

`xtask spec` reads `spec/arch/ArchitecturePolicy.tla`, checks that the committed `spec/arch/generated/policy.json` is fresh, enforces module dependencies, state writers, capabilities, effects, and float bans across the workspace, and verifies single-owner path mapping on a git diff.

## Sub-features

- `xtask-generate-check` confirms `spec/arch/generated/policy.json` matches `spec/arch/ArchitecturePolicy.tla`.
- `xtask-enforce` enforces workspace dependency, mutation, capability, effect, float, and generated-code policies.
- `xtask-enforce-diff` verifies every changed file in a git diff maps to a single owner in `PathOwners`.
- `xtask-inspect` prints the owned paths and policy constraints for a given role.

## How to get to it (user POV)

- Run `xtask spec generate --check` (or `cargo xtask spec generate --check`) in a terminal.
- Run `xtask spec enforce [--diff <rev-range>]` in a terminal.
- Run `xtask spec inspect --as "<Owner>"` in a terminal.
- Run `xtask spec validate --jar specs/tla/tla2tools.jar` when Java and `tla2tools.jar` are present.

## Driving it with verify-parangsae.sh

Preconditions:

- `verify-parangsae.sh doctor` printed `DOCTOR_OK`.

- **Generated policy freshness (`xtask-generate-check`).** Run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive xtask-gen-check -- xtask spec generate --check`. Exit code is `0` with no drift error.
- **Full workspace enforcement (`xtask-enforce`).** Run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive xtask-enforce -- xtask spec enforce`. Exit code is `0` and stdout prints `spec enforce: no violations`.
- **Diff ownership check (`xtask-enforce-diff`).** Run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive xtask-enforce-diff -- xtask spec enforce --diff HEAD`. Exit code is `0` and stdout prints `spec enforce: no violations`.
- **Role inspection (`xtask-inspect`).** Run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive xtask-inspect -- xtask spec inspect --as "Ops/Release"`. Exit code is `0` and stdout lists the `Ops/Release` owned path globs including `.cursor/**` and `AGENTS.md`.

## Gotchas

- `xtask spec enforce` runs `cargo metadata` internally; on shared hosts run it with care or after `launch` has built dependencies.
- `xtask spec enforce --diff <base>..HEAD` without `--as` is what CI runs. A new top-level file outside `PathOwners` fails the diff check until `spec/arch/ArchitecturePolicy.tla` assigns it an owner.
- `xtask spec validate` requires Java (`java`) and `specs/tla/tla2tools.jar`; if either is missing, report the unmet precondition instead of skipping silently.
