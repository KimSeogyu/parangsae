# Verification feature map

This directory documents how to verify the user-facing CLI binaries of `parangsae`. Read this index first, then follow the recipe for your target feature.

## Baseline preconditions

Complete these checks before driving any recipe:

- Export a unique `PARANGSAE_VERIFY_RUN_ID` so concurrent runs never share scratch or evidence directories.
- Run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh launch` from the repository root and confirm `READY`.
- Run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh doctor` and confirm `DOCTOR_OK`.
- Direct all mutable outputs (journals, trial logs, report directories, and disposable collector directories) inside `/tmp/parangsae-verify-${PARANGSAE_VERIFY_RUN_ID}/scratch`.
- Never write to `research/trials.jsonl` or modify files under `./data`.

## Driving rules

- Keep quoted flags and paths exact when running commands.
- Run every command through `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive <label> -- <command...>` to save stdout, stderr, exit code, and `HEAD` under `evidence/<label>/`.
- Pair every write command with a second read-only check of the persisted file.
- Run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh cleanup` after driving and confirm `evidence/` remains intact.

## Proof and skip reporting

- Include the command, stdout, stderr, and exit code captured in `evidence/<label>/`.
- Include the read-only second view for every persisted journal, JSON report, or Parquet summary.
- Record the feature ID and CLI entry point alongside each evidence path.
- If a path is blocked (such as `local_data_dir=absent` or offline network), report the attempted command and the unmet precondition. Never report a skipped path as passed.

## Feature file structure

Each feature guide starts with one H1 title and one summary paragraph, followed by four H2 sections in this order:

1. `Sub-features` lists short IDs with one line per behavior.
2. `User entry points` lists each CLI command invocation.
3. `Driving with verify-parangsae.sh` lists preconditions, then pairs each action with its exact command and expected result.
4. `Gotchas` lists pitfalls that invalidate a verification run.

## Feature recipes

- [Offline paper replay](./paper-replay.md) covers scripted paper execution, `--stop-after`, crash-restart `resume`, and CLI refusal paths.
- [Binance Vision collector and verify](./collector-vision-verify.md) covers multi-symbol Vision downloads (`--symbol`, `--monthly-only`) and local filtered `verify`.
- [PM1 multi-symbol carry batch](./pm-carry-batch.md) covers `pm_carry_batch` holdout lock refusal, isolated Dev evaluation, JSON report output, and `PmGateVerdict`.
- [Architecture policy xtask](./arch-policy-spec.md) covers `xtask spec enforce`, `spec generate --check`, `spec enforce --diff`, and `spec inspect`.
