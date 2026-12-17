# Architecture policy xtask

`xtask spec` reads `spec/arch/ArchitecturePolicy.tla`, checks that `spec/arch/generated/policy.json` is up to date, enforces module dependencies, state writers, capabilities, effects, and float bans across the workspace, and verifies single-owner path mapping on a git diff.

## Sub-features

- `xtask-generate-check` confirms `spec/arch/generated/policy.json` matches `spec/arch/ArchitecturePolicy.tla`.
- `xtask-enforce` enforces workspace dependency, mutation, capability, effect, float, and generated-code policies.
- `xtask-enforce-diff` verifies every changed file in a git diff maps to one owner in `PathOwners`.
- `xtask-inspect` prints the owned paths and policy constraints for one role.

## User entry points

- Run `xtask spec generate --check` (or `cargo xtask spec generate --check`).
- Run `xtask spec enforce [--diff <rev-range>]`.
- Run `xtask spec inspect --as "<Owner>"`.
- When Java and `specs/tla/tla2tools.jar` are available, run `xtask spec validate --jar specs/tla/tla2tools.jar`.

## Driving with verify-parangsae.sh

Confirm `verify-parangsae.sh doctor` printed `DOCTOR_OK` before running these commands:

- **Generated policy freshness (`xtask-generate-check`).** Run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive xtask-gen-check -- xtask spec generate --check`. Expect exit code `0` with no drift error.
- **Full workspace enforcement (`xtask-enforce`).** Run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive xtask-enforce -- xtask spec enforce`. Expect exit code `0` and stdout `spec enforce: no violations`.
- **Diff ownership check (`xtask-enforce-diff`).** Run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive xtask-enforce-diff -- xtask spec enforce --diff HEAD`. Expect exit code `0` and stdout `spec enforce: no violations`.
- **Role inspection (`xtask-inspect`).** Run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive xtask-inspect -- xtask spec inspect --as "Ops/Release"`. Expect exit code `0` and stdout listing `Ops/Release` path globs including `.cursor/**` and `AGENTS.md`.

## Gotchas

- `xtask spec enforce` invokes `cargo metadata` internally. Run it after `launch` builds workspace dependencies.
- CI runs `xtask spec enforce --diff <base>..HEAD` without `--as`. A new top-level file outside `PathOwners` fails this check until `spec/arch/ArchitecturePolicy.tla` assigns an owner.
- `xtask spec validate` requires Java (`java`) and `specs/tla/tla2tools.jar`. If either is missing, report the unmet precondition instead of skipping silently.
