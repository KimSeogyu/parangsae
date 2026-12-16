# parangsae verification map

This directory is the maintained source for verifying the user-facing CLI behavior of `parangsae`. Read this index before driving the binaries, then follow the matching feature file.

## Baseline preconditions

- Export a unique `PARANGSAE_VERIFY_RUN_ID` so concurrent runs never share scratch or evidence paths.
- Run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh launch` from the repository root and confirm `READY`.
- Run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh doctor` and confirm `DOCTOR_OK`.
- Point all mutable outputs (journals, trial logs, report directories, disposable collector data dirs) inside `/tmp/parangsae-verify-${PARANGSAE_VERIFY_RUN_ID}/scratch`.
- Never write to `research/trials.jsonl` or delete files under `./data`.

## Driving conventions

- Treat every command as literal and keep quoted flags and paths unchanged.
- Run every command through `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive <label> -- <command...>` so stdout, stderr, exit code, and `HEAD` are preserved under `evidence/<label>/`.
- Pair every write action with a second read-only check of the persisted artifact.
- Always run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh cleanup` after driving, and confirm the evidence directory survived cleanup.

## Proof and skip reporting

- CLI proof includes the exact command, stdout, stderr, and exit code saved in `evidence/<label>/`.
- Mutation proof includes a read-only second view of the persisted journal, JSON report, or Parquet verification summary.
- Record the feature ID and entry point used with every artifact.
- Report an unreachable path (for example `local_data_dir=absent` or offline network) with the attempted command and the unmet precondition. Do not claim a skipped path passed.

## Feature entry contract

Each feature file starts with an H1 title and one paragraph describing user-visible behavior, followed by exactly four H2 sections in order:

1. `Sub-features` lists short IDs with one line for each behavior.
2. `How to get to it (user POV)` lists every user entry point.
3. `Driving it with verify-parangsae.sh` starts with `Preconditions:` and pairs each user action with an exact command and observable result.
4. `Gotchas` lists traps that can waste or invalidate a verification run.

## Features

- [Offline paper replay](./paper-replay.md) covers scripted paper execution, `--stop-after`, crash-restart `resume`, and CLI refusal paths.
- [Binance Vision collector and verify](./collector-vision-verify.md) covers multi-symbol Vision ingestion (`--symbol`, `--monthly-only`) and local filtered `verify`.
- [PM1 multi-symbol carry batch](./pm-carry-batch.md) covers `pm_carry_batch` holdout lock refusal, isolated Dev evaluation, JSON report output, and `PmGateVerdict`.
- [Architecture policy xtask](./arch-policy-spec.md) covers `xtask spec enforce`, `spec generate --check`, `spec enforce --diff`, and `spec inspect`.
